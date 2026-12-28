# Gallery Video Player 稳定性与交互体验完整修复实施方案

> **状态**：已完成（2026-12-28，Phase 1–5 全部落地且 Go `-race` / Node 契约测试 / 真实 HTTP 压测全绿）
> **目标**：彻底解决 Gallery 视频播放器的高频切条卡顿、拖动滑条回弹/请求风暴、HTTP/1.1 连接池耗尽导致的“页面可点击但实际无法响应”、Windows 文件句柄锁定、以及关联元数据侧栏新引入的缺陷。
> **关联约束**：遵守根目录 `AGENTS.md` 与 `PROJECT_MAP.md` 同步规则——零外部依赖、无前端框架、完成后必须同步更新 `PROJECT_MAP.md` 与相关文档，并执行全部 Go/Node 回归测试。

---

## 1. 当前工作区基线与架构约束（执行前必读）

### 1.1 工作区已有未提交变更（5 个文件）
在制定本方案时，`git status` 显示以下 5 个文件已存在针对初版审计的局部改动（尚未 commit）：

| 文件 | 已有改动 | 现状评估 |
|---|---|---|
| `internal/api/compress/compress.go` | `skipTypes` 增加 `video/`、`audio/`、`application/octet-stream` 等；`WriteHeader` 跳过 `206`；`Compress` 入口绕过 `/api/gallery/file` 与带 `Range` 头的请求 | 方向正确，需补单元测试验证透传与 `SetWriteDeadline` 穿透 |
| `internal/api/gallery/fs_handlers.go` | `assetId`/`sourceId` 改走 `http.ServeContent`；`grantId` 改为 `Cache-Control: private, max-age=300` + `SetWriteDeadline(time.Time{})` | **仍需强化**：① MIME 空时硬设 `application/octet-stream` 会屏蔽 `ServeFile` 嗅探；② `assetId` 传零值 `ModTime`；③ `sourceId+entryPath` 每次 Range 全量解压进内存；④ `serveBlob` 未豁免 `WriteDeadline` |
| `internal/pathgrant/pathgrant.go` | `validLocked()` 增加了非 `OneShot` grant 的 30 分钟滑动续期 | **仍需强化**：`Store.mu` 是全局 `sync.Mutex`，每次 Range 都抢写锁更新 `ExpiresAt`，且 `ResolveChild` 每次在 Windows 上重复做逐级 `filepath.EvalSymlinks` |
| `web/playground/static-pg/gallery/gallery-layout.js` | 切布局前暂停并释放旧 `vidEl`；拖放事件加 `_dndBound` 防重复绑定；保存 `_restoreVideoTime` / `_restoreVideoPaused` | **未闭环**：`_restoreVideoTime` / `_restoreVideoPaused` 在 `gallery-video.js` 中尚未读取恢复 |
| `web/playground/static-pg/gallery/gallery-meta.js` | 为后端视频增加头/尾 2 MiB Range 拉取与全局 `_metaAbortCtrl` | **引入 2 个新 Bug**：① 尾部 2 MiB 切片传给 `readMP4Metadata` 时因硬性校验 offset 4=`ftyp` 永远返回 `null`；② 全局单一 `_metaAbortCtrl` 导致分屏模式互相 `abort()`，且取消后的 `null` 被永久写入 `metaCache` |

### 1.2 核心未改动文件（核心 P0/P1 仍在）
- `web/playground/static-pg/gallery/gallery-video.js`（**完全未动**）
- `web/playground/static-pg/gallery/gallery-tree.js`（**完全未动**）
- `web/playground/static-pg/gallery/gallery-fullscreen.js`（**完全未动**）
- `web/playground/static-pg/gallery/gallery.js`（需联动清理入口）
- `web/static/style-gallery.css`（加载/错误状态提示样式）
- `cmd/gallery-video-bench/main.go`（静态字符串扫描器误导了此前预加载优化）

### 1.3 必须严守的系统硬约束
1. **HTTP/1.1 同源 6 连接池预算**：
   - `internal/app/server_manager.go` 启动的是明文 HTTP/1.1 服务，Chromium / WebView2 同源并发连接硬上限为 **6 条**。
   - 全局常驻 SSE 已占 **2 条**（`TinyLabSSEHub` + `web/static/app-ui-bridge.js` 的 `/api/ui/events`）。
   - Gallery + 其余 API 可用并发槽位仅剩 **4 条**，严禁再使用常驻隐藏 `<video preload="auto">` DOM 占用持久连接。
2. **Windows 文件句柄共享锁**：
   - 任何未及时关闭的 `http.ServeFile` 响应流都会让 Go 进程持有视频文件句柄，导致用户在 Windows 下无法删除/重命名/编辑覆盖视频。切条、切动图、清空列表、离页时必须立即释放旧连接。

---

## 2. 问题追踪矩阵（全量 18 项）

| ID | 优先级 | 模块 | 问题描述 | 当前状态 |
|---|---|---|---|---|
| GV-01 | P0 | `compress.go` | 全局 Brotli/Gzip 误压 `video/*` 与 `206`/Range 响应 | 已初改，待补单测 |
| GV-02 | P0 | `gallery-video.js` | 4 个隐藏 `<video preload="auto">` + 2 条常驻 SSE + 主 `<video>` 打爆 HTTP/1.1 6 连接池，导致“页面可点击但无响应”及 Windows 文件锁 | **未修复** |
| GV-03 | P0 | `gallery-video.js` | 切到 GIF/WebP 动图或空条目时仅 `display:none`，未暂停/卸载 `<video>`，后台继续出声拉流并触发 `onended` 误切条 | **未修复** |
| GV-04 | P0 | `gallery-video.js` | `seeker.oninput` 60–120Hz 直写 `currentTime` 引发 Range 请求风暴；缺 `isSeeking` 锁致 `ontimeupdate` 回拉滑块 | **未修复** |
| GV-05 | P0 | `gallery-video.js` | `vidEl.src !== syncURL`（绝对 URL vs 相对路径）永远为 `true`，重复点击当前条目或重绘必重载丢缓冲 | **未修复** |
| GV-06 | P0 | `fs_handlers.go` | `Cache-Control: no-store` 禁缓存 + 缺 `SetWriteDeadline` 豁免 | 已初改，待补单测 |
| GV-07 | P1 | `gallery-meta.js` | 后端视频全量 `blob()` 下载；工作区补丁新引入：**尾部 2 MiB 因 `ftyp` 校验 100% 失效** + **分屏单 `_metaAbortCtrl` 互相取消并永久缓存 `null`** | **工作区新 Bug，必须修复** |
| GV-08 | P1 | `pathgrant.go` | 30 分钟硬过期已改为滑动续期，但 `Store.mu` 全局互斥锁每次写续期 + Windows 每次 Range 重复 `filepath.EvalSymlinks` | **待优化** |
| GV-09 | P1 | `fs_handlers.go` | `sourceId+entryPath` 每次 Range 重解压整个归档进内存；MIME 空时硬设 `application/octet-stream` 屏蔽嗅探；`assetId` 传零值 `ModTime`；`serveBlob` 未豁免 `WriteDeadline` | **待修复** |
| GV-10 | P1 | `gallery-video.js` | 异步分支 `vidEl.onloadedmetadata = restoreVidState` 覆盖 `bindVideoControls` 绑定回调，且恢复状态前未二次核验 `videoIndex` | **未修复** |
| GV-11 | P1 | `gallery-tree.js` | 每次切视频全量重写 `panel.innerHTML` 重建节点、重置滚动条、不 `scrollIntoView`；分屏下焦点在图片侧点视频上下首会误刷图片树 | **未修复** |
| GV-12 | P1 | `gallery-layout.js` / `gallery-video.js` | `_restoreVideoTime` / `_restoreVideoPaused` 只写不读，切换单/双屏丢失播放进度与状态 | **未修复** |
| GV-13 | P1 | `gallery-tree.js` / `gallery.js` | `clearActiveSideTree(true)` 未清理预热任务/缓存；切条或离页未中止在途预热 | **未修复** |
| GV-14 | P2 | `gallery-video.js` / `gallery-layout.js` | 切条不重置旧进度条与时长；缺 `waiting`/`stalled`/`canplay`/`error` 加载与错误反馈；滑条 `0~100`/`step=0.1` 长视频步进过粗且未防 `Infinity` duration | **未修复** |
| GV-15 | P2 | `gallery-video.js` / `gallery-fullscreen.js` | 多处 `vidEl.play()` 未捕获 Promise 拒绝（快速切条抛 `AbortError`）；`bindVideoControls` 缺 `if (vidEl)` 空指针守卫；重复调用两次 `preloadAdjacentVideos` | **未修复** |
| GV-16 | P2 | `gallery-video.js` | `#gallery-vid-info` DOM 不存在（死代码） | **未修复** |
| GV-17 | P2 | `gallery-fullscreen.js` | 全屏与非全屏快捷键行为分裂（全屏视频模式 `↑/↓` 变调音量导致无法用方向键切条，动图模式又变回切条） | **待统一/补齐切条快捷键** |
| GV-18 | P2 | `cmd/gallery-video-bench/main.go` | 基准测试仅为静态字符串匹配打分，无法反映真实切换/Range/连接池性能 | **待重构为真实本地 HTTP 压测** |

---

## 3. 分阶段详细实施方案

### Phase 1：后端稳态与高并发 Range 强化

#### 1.1 `internal/api/compress/compress.go`（复核）
- 保持当前绕过策略：
  - `skipTypes` 包含 `video/`、`audio/`、`application/octet-stream`、`image/avif`、`image/bmp`。
  - `WriteHeader` 对 `code == http.StatusPartialContent` 强制 `bypass = true`。
  - `Compress` 入口对 `r.URL.Path == "/api/gallery/file" || r.Header.Get("Range") != ""` 直接 `next.ServeHTTP(w, r)`（不包 `compressWriter`，保持零拷贝路径和 `http.ResponseController` 直达）。
- 确认 `compressWriter.Unwrap()` 正常保留，防止其他路由经 `compressWriter` 包装后丢失 `SetWriteDeadline`/`Flush`。

#### 1.2 `internal/pathgrant/pathgrant.go`（解决锁争用与 Windows 高频 `EvalSymlinks`）
1. 将 `Store.mu` 从 `sync.Mutex` 改为 `sync.RWMutex`：
   - 新增辅助 `readGrantLocked` / `validForRead` 路径：先加 `RLock()` 查表，验证 `owner`、`op`、未过期。
   - **滑动续期阈值**：仅当 `!g.OneShot && s.ttl > 0 && time.Until(g.ExpiresAt) < s.ttl/2`（例如剩余不足 15 分钟）时，才释放读锁并升写锁 `Lock()` 更新 `g.ExpiresAt = now.Add(s.ttl)`（或使用 `atomic.Int64` 存储 UnixNano `expiresAtNano`，全程只用 `RLock()` 无锁升级，**推荐后者，代码更干净且零写锁争用**）。
   - `OneShot` grant 与过期清理仍走写锁 `Lock()`。
2. **只读子路径短 TTL 规范化缓存（针对 `OpRead` 的 `ResolveChild`）**：
   - 在 `Grant` 上（或 `Store` 上）维护一个受上限约束（如单 grant 最多 256 条、TTL 如 5 秒）的只读解析缓存 `rel -> resolvedPath`。
   - 仅当 `op == OpRead` 且命中未过期缓存时跳过重复的 `filepath.EvalSymlinks`（Windows 上单次 Seek 频繁 Range 同一文件可省去数十次逐级 Win32 syscall）。
   - `OpWrite` / `OpDelete` / `OpExport` 始终走完整 `filepath.EvalSymlinks` + `within()` 校验，安全边界绝不降级；`Revoke` / `Rebind` 同步清空缓存。

#### 1.3 `internal/api/gallery/fs_handlers.go`（流式细节与归档条目缓存）
1. **统一安全的 MIME 解析辅助函数 `galleryContentType(name, fallbackMIME string) string`**：
   - 先用内置显式映射覆盖核心媒体扩展名（防止 Windows 精简/被篡改注册表导致 `mime.TypeByExtension` 异常）：
     - `.mp4 -> video/mp4`, `.webm -> video/webm`, `.ogv -> video/ogg`, `.gif -> image/gif`, `.webp -> image/webp`, `.png -> image/png`, `.jpg/.jpeg -> image/jpeg`, `.avif -> image/avif`, `.bmp -> image/bmp`, `.tif/.tiff -> image/tiff`。
   - 其次用 `fallbackMIME` 或 `mime.TypeByExtension(ext)`。
   - **关键**：如果仍为空，**不要**预设 `Content-Type: application/octet-stream`，留空让 `http.ServeFile` / `http.ServeContent` 自动执行 `http.DetectContentType` 嗅探。
2. **`assetId` 分支**：
   - `TempStore.Open` 返回的是 `*os.File`（实现 `io.ReadSeeker` 与 `Stat() (os.FileInfo, error)`）。
   - 通过类型断言获取 `modTime`（`if sf, ok := rc.(interface{ Stat() (os.FileInfo, error) }); ok { if fi, err := sf.Stat(); err == nil { modTime = fi.ModTime() } }`），传给 `http.ServeContent(w, r, ref.Name, modTime, rs)`，使浏览器 `If-Range` / `If-Modified-Since` 生效。
   - `serveBlob` 回落路径同样调用 `_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})`。
3. **`sourceId + entryPath` 分支增加有界条目字节 LRU 缓存**：
   - 在 `gallery.Handler` 中增加一个小容量、严格有界的只读条目缓存（例如 `maxEntries = 4`，单条目 ≤ 32 MiB，总上限 ≤ 64 MiB，TTL 60s，key = `ownerID + "\x00" + sourceId + "\x00" + entryPath`）。
   - 命中缓存直接用 `bytes.NewReader(entry.data)` 交给 `http.ServeContent`，避免用户拖拽压缩包内视频/动图时每次 Range 请求重复解压整个条目；超单条目上限的条目不入缓存；`galleryClear` 时清空该 owner 的缓存条目。

---

### Phase 2：前端视频播放器核心重构

#### 2.1 `web/playground/static-pg/gallery/gallery-video.js`
按以下 6 个子模块重构，彻底消除连接池饥饿、竞态和滑条卡顿：

1. **废弃隐藏 `<video preload="auto">` DOM 池，改为可中止的轻量头部预热**：
   - 删除 `videoPreloadCache`、`VIDEO_PRELOAD_MAX`、`ensureVideoPreloadElement` 以及为静态 bench 保留的伪注释（`// bench marker literal: preloadVideo`、`void key;`）。
   - 新增单并发可控预热器：
     - 状态变量：`_videoWarmAbort`（`AbortController|null`）、`_videoWarmTimer`（timer id）、`_videoWarmedURLs`（有界 Set/LRU 最多记录 32 个已预热 URL，防止重复预热）。
     - 仅在主视频触发 `canplay` / `loadeddata` 后延迟 `250ms` 启动对下一条 `(curIdx + 1) % n` 的轻量预热；仅针对 `/api/gallery/file` URL 发起单次 `fetch(url, { headers: { Range: 'bytes=0-1048575' }, signal })`（最多读 1 MiB 头部即结束并释放连接，利用后端 `Cache-Control: private, max-age=300` 进浏览器 HTTP 缓存）。
     - 暴露 `cancelVideoPreload()`：立即 `clearTimeout(_videoWarmTimer)` 并 `_videoWarmAbort.abort()`，在每次切条、清空视频列表、离开 Gallery 页面时调用。
     - **连接池账本**：主视频 1 条 + 全局 SSE 2 条 + 最多 1 条瞬时（读完 1 MiB 即关闭的）预热请求 = 峰值 ≤ 4 条（远低于 6 上限），且不留任何后台挂起连接或 Windows 文件句柄。

2. **统一安全播放与旧流释放辅助函数**：
   - `safePlayVideo(vidEl)`：调用 `var p = vidEl.play(); if (p && typeof p.catch === 'function') p.catch(function() {});`，全文件及 `gallery-fullscreen.js` 全部统一使用（消除未捕获 `AbortError`）。
   - `resetVideoElement(vidEl)`：
     ```js
     if (!vidEl) return;
     try { vidEl.pause(); } catch (e) {}
     if (vidEl.getAttribute('src') !== null) {
       vidEl.removeAttribute('src');
       try { vidEl.load(); } catch (e) {}
     }
     ```
   - `applyVideoPaneMode(isAnim)`：当 `isAnim === true` 时，**必须先调用 `resetVideoElement(vidEl)`**（先保存需要的播放意图，再暂停并清空 `src`，防止切到 GIF/WebP 时背景视频继续出声和触发 `onended` 误切条！）。同理，切回真实视频时清空 `animEl.removeAttribute('src')`。

3. **切条状态机与防竞态（`setVideoActive` & `renderActiveVideo`）**：
   - 引入单调递增序号 `galleryState._videoLoadSeq = (galleryState._videoLoadSeq || 0) + 1`。
   - **消除重复调用**：仅由 `renderActiveVideo`（或主视频 `canplay` 钩子）触发预热，`setVideoActive` 不再重复调用。
   - **修正 URL 比较**：判断当前视频是否已加载同一地址时，使用 `vidEl.getAttribute('src') !== targetURL`（而非 `vidEl.src !== targetURL`）。仅当 URL 真正变化时才重置进度条/时间显示、设置加载态并赋新 `src`。
   - **修正 `videoPlayingState` 被重置污染**：在切换 `src` 引发浏览器隐式 `pause` 事件前，加一个 `galleryState._videoSwitching = true` 临时标记（在 `onpause` 中若 `_videoSwitching` 为真则不把 `videoPlayingState` 改写为 `false`！在本次切换完成/元数据就绪或异步返回后清除），确保“正在播放时切下一首能稳定续播，暂停时切下一首保持暂停”。
   - **恢复布局切换进度（修复 GV-12）**：
     - 读取并消费 `galleryState._restoreVideoTime`（`> 0`）与 `galleryState._restoreVideoPaused`：在 `loadedmetadata`（或 `readyState >= 1`）时按 `Math.min(restoreTime, duration)` 恢复 `vidEl.currentTime`，并根据 `_restoreVideoPaused` 决定播放或暂停，消费后将两个字段置 `null`。
   - **异步路径禁止覆盖 `vidEl.onloadedmetadata`（修复 GV-10）**：
     - 移除 `vidEl.onloadedmetadata = restoreVidState`；改为使用带 `seq` 校验的一次性 `addEventListener('loadedmetadata', onMeta, { once: true })`（或直接由统一监听器驱动，避免多个残留 once 监听器堆叠：推荐保存在 `vidEl._pendingMetaHandler` 上，切条时先 `removeEventListener` 再注册新的）。
     - 异步回调和 `onMeta` 内部双检 `galleryState._videoLoadSeq === seq && galleryState.videoIndex === index`。

4. **滑条拖动彻底重构（修复 GV-04、GV-14）**：
   - 在 `bindVideoControls()` 中增加 `if (vidEl)` 守卫包裹所有 `vidEl` 事件绑定，避免 `vidEl` 缺失抛错。
   - 状态变量：`var isSeeking = false; var seekThrottleTimer = null; var pendingSeekTime = null;`
   - 辅助函数 `isValidDuration(d)`：`return typeof d === 'number' && Number.isFinite(d) && d > 0;`
   - `loadedmetadata` 时：若 `isValidDuration(vidEl.duration)`，将 `seeker.min = '0'`、`seeker.max = String(vidEl.duration)`、`seeker.step = vidEl.duration > 600 ? '0.2' : '0.05'`（直接以秒为单位映射滑条，彻底消除 2 小时视频 7.2 秒步进粗糙问题！）。
   - `ontimeupdate`：仅当 `!isSeeking && isValidDuration(vidEl.duration)` 时更新 `seeker.value = String(vidEl.currentTime)` 与 `timeTxt`。
   - 拖拽开始（`pointerdown` / `mousedown` / `touchstart`）：置 `isSeeking = true`。
   - `seeker.oninput`：
     - 校验 `isValidDuration(vidEl.duration)`；
     - 读取 `targetSec = Math.max(0, Math.min(vidEl.duration, parseFloat(seeker.value) || 0))`；
     - **立刻**更新 `timeTxt.textContent = formatTime(targetSec) + ' / ' + formatTime(vidEl.duration)`（用户手指拖动 0ms 视觉反馈）；
     - 将 `pendingSeekTime = targetSec`，通过 **100ms 节流定时器**（若无 timer 则启动 100ms 后应用最新 `pendingSeekTime`）写入 `vidEl.currentTime`，避免 60–120Hz 触发 Range 风暴。
   - 拖拽结束（`seeker.onchange` + `pointerup` / `pointercancel` / `blur` 兜底）：
     - 清除 `seekThrottleTimer`；
     - 若有目标值且 `isValidDuration(vidEl.duration)`，立即精确写入 `vidEl.currentTime = targetSec`；
     - 置 `isSeeking = false`。

5. **缓冲与错误视觉反馈（修复 GV-14）**：
   - 在 `gallery-layout.js` 的视频主容器内增加轻量状态徽标 `<div class="gallery-video-status" id="gallery-video-status" style="display:none"></div>`（纯 CSS 居中半透明胶囊，`pointer-events: none` 不挡交互）。
   - 在 `bindVideoControls()` 监听：
     - `loadstart` / `waiting` / `stalled` / `seeking`：延迟 `180ms`（避免瞬间切换闪烁）显示“Loading / Buffering...”提示；
     - `canplay` / `playing` / `seeked`：立即隐藏状态提示，并触发下一条轻量预热；
     - `error`：立即隐藏加载态，解析 `vidEl.error`（结合 `fetch(..., { method: 'HEAD' })` 或错误码区分 403 授权过期 vs 404 文件丢失 vs 格式不支持），在 `#gallery-video-status` 与 `showMsg` 明确提示用户（如 `Video failed to load (re-open folder if grant expired)`），不再静默黑屏卡死。
   - 切条时若目标 URL 变化，立即重置 `seeker.value = '0'`、`timeTxt.textContent = '00:00 / 00:00'`。
   - 移除死选择器 `gallery-vid-info`（或在 `#gallery-video-info` 中追加分辨率信息，如 `1 / 12 | 1920x1080`）。

6. **离页清理联动（`gallery.js`）**：
   - `window.cleanupGallery()` 调用统一的 `cancelVideoPreload()` 并对 `#gallery-main-video` 执行 `resetVideoElement(vidEl)`，删去旧 `videoPreloadCache` / `videoPreloadSet` 残留清理代码。

#### 2.2 `web/playground/static-pg/gallery/gallery-fullscreen.js`
1. 所有 `vidEl.play()` 调用替换为 `safePlayVideo(vidEl)`（防止快速切换按空格抛 `AbortError`）。
2. 全屏视频快捷键补齐：
   - 保留现有习惯的同时解决“全屏下无法用键盘切上/下一条视频”的断层：例如在全屏视频模式下支持 `PageUp` / `PageDown`（以及 `Shift+ArrowUp` / `Shift+ArrowDown` 或 `[` / `]`）切上/下一个视频，并在 `GALLERY_LOCAL_SHORTCUTS` 注释中清晰说明，避免拦截后无切条手段。

---

### Phase 3：视频目录树局部更新与分屏隔离

#### 3.1 `web/playground/static-pg/gallery/gallery-tree.js`
1. **事件委托**：在 `gallery-layout.js` 的 `bindEventsForCurrentLayout()` 或 `renderTreePanel()` 初始化时，给 `#gallery-video-tree-panel` 绑定一次性点击事件委托（`e.target.closest('[data-vid-idx]')`），不再在渲染循环中 `querySelectorAll` 逐个绑 `onclick`。
2. **新增 `updateVideoTreeActive(index)` 局部更新函数**：
   - 仅定位 `#gallery-video-tree-panel`（**绝不依赖 `galleryState.focus` 判断**，彻底修复分屏模式下焦点在图片侧点击视频上下首误刷图片树的 Bug！）。
   - 如果视频树 DOM 尚未构建（没有 `[data-vid-idx]` 节点但 `videoItems.length > 0`），再回落调用 `renderVideoTreePanel()` 全量构建一次。
   - 否则仅移除旧 `.gallery-tree-node.active`，给 `[data-vid-idx="${index}"]` 加上 `.active`，并在面板可见时调用 `node.scrollIntoView({ block: 'nearest' })`。
   - `setVideoActive(index)` 改为直接调用 `updateVideoTreeActive(index)`（O(1) DOM 操作，不重写 `innerHTML`、不丢失滚动位置、无需整棵树重建）。
3. **仅在视频列表结构变化时重建视频树**：
   - 列表导入（`appendVideoItems` / `processCollectedEntries`）、清空（`clearActiveSideTree(true)`）、布局重建（`updateLayoutMode`）时才重绘视频树。
4. **`clearActiveSideTree(true)` 同步清理**：
   - 调用 `cancelVideoPreload()`，调用 `resetVideoElement(vidEl)`，清空 `#gallery-video-status`，重置 `seeker.value = '0'` 与 `timeTxt = '00:00 / 00:00'`。

---

### Phase 4：修复工作区 `gallery-meta.js` 引入的 2 个新 Bug

#### 4.1 `web/playground/static-pg/gallery/gallery-meta.js`
1. **按侧隔离 `AbortController`（消除分屏互相取消）**：
   - 将单全局变量 `var _metaAbortCtrl = null;` 替换为：
     ```js
     var _metaAbortCtrls = { image: null, video: null };
     ```
   - `readItemMetadata(item, side)` 接收 `side`（`'video'` 或 `'image'`，默认根据 `isVidPane` 传入），只中止并替换同侧 `_metaAbortCtrls[side]`。
2. **严禁将 `AbortError` 写入 `metaCache`**：
   - 当请求因 `signal && signal.aborted` 退出时，返回一个特殊哨兵值（或 reject `AbortError` 由 `renderMetaSidebar` 捕获后直接 `return`），**绝对不执行 `galleryState.metaCache[key] = null`**。
   - 仅在请求完整结束且未被 abort 时，才写入 `galleryState.metaCache[key]`。
3. **修复 `_readStreamedMP4Metadata` 尾部 2 MiB 永远返回 `null` 的死路径**：
   - 首先仅对扩展名为 `.mp4` / `.m4v` / `.mov` 的视频走 MP4 Range 元数据探测（`.webm` / `.ogv` / `.gif` / `.webp` 直接返回 `null`，避免白发 2 MiB + 2 MiB 请求！）。
   - 在 `headBuf` 读取后：先检查偏移 4–7 是否为 `ftyp`，不是则直接返回 `null`（避免非 MP4 文件继续发尾部 Range）。
   - `readMP4Metadata(arrayBuffer, opts)` 增加可选参数 `opts.scanBoxesWithoutFtyp`：
     - 当 `scanBoxesWithoutFtyp === true`（用于尾部 2 MiB 切片）时，不校验偏移 4=`ftyp`，改为在切片中扫描 4 字节 `'moov'`（`0x6D 0x6F 0x6F 0x76`）标记，回退 4 字节读取 box size 并验证 `size >= 8 && moovStart + size <= len`，校验通过后从 `moovStart` 开始调用现有 `walk(moovStart, moovStart + size)` 解析 `udta -> meta -> keys/ilst`！
     - 这样既保留了非 faststart MP4 末尾 `moov` 的真实解析能力，又零额外全文件下载。

---

### Phase 5：回归测试、真实基准压测与文档同步

#### 5.1 Go 后端回归测试（全部需通过 `go test -race ./...`）
1. **新增 `internal/api/compress/compress_test.go`**：
   - 验证 `Content-Type: video/mp4`、`audio/mpeg`、`application/octet-stream` 不被压缩（无 `Content-Encoding`）。
   - 验证 `/api/gallery/file` 与带 `Range` 头的请求直接透传原始 `ResponseWriter`（可穿透 `http.NewResponseController(w).SetWriteDeadline`）。
   - 验证 `206 Partial Content` 即使未匹配特殊路径也不被压缩且保留 `Content-Length`。
   - 验证 `application/json` 普通请求仍正常压缩。
2. **新增 `internal/api/gallery/fs_handlers_video_test.go`**：
   - 端到端起真实 `httptest.Server`（挂上 `compress.Compress` + `gallery.Handler`）：
     - `grantId+rel`：验证 `Accept-Ranges: bytes`、`Cache-Control: private, max-age=300`、`206 Partial Content` 字节区间内容完全精确、无 `Content-Encoding`。
     - `assetId`：验证走 `http.ServeContent` 支持 `206`、返回非零 `Last-Modified`。
     - `sourceId+entryPath`：验证支持 `206` 且二次 Range 命中缓存（用计数 mock `archiveBridge` 断言 `ReadEntry` 仅调用 1 次！）。
     - 未知扩展名文件：验证不会被强行锁死 `application/octet-stream` 而允许嗅探。
     - **高并发切条 + 快速拖拽取消压测**：并发启动 30 个 goroutine 模拟快速连续 Range 请求并在中途随机 `cancel()` context，结束后断言零 panic、零 race，并在 **Windows 上立刻 `os.Remove(tempVideoFile)` 成功**（验证无文件句柄泄漏！）。
3. **补充 `internal/pathgrant/pathgrant_test.go`**：
   - 滑动 TTL 续期测试（剩余 > TTL/2 不写续期；剩余 < TTL/2 自动续期；`OneShot` 仍用后即焚）。
   - 并发 `ResolveChild` 压测（`-race` 验证无数据竞争，且符号链接逃逸用例依然被拒）。

#### 5.2 前端 Node 契约测试（零依赖，仿 `web/gallery-edit-contract.test.js`）
- **新增 `web/gallery-video.test.js`**（`node web/gallery-video.test.js` 运行）：
  1. **无常驻隐藏 `<video>` 池**：连续切 20 次视频，`document.body` 中不新增隐藏 `<video>` 元素；上一条预热 `AbortController` 在切条时被立即 `abort()`。
  2. **相对/绝对 URL 比较**：重复调用 `setVideoActive(sameIndex)` 时不重新赋值 `src`、不重置播放位置。
  3. **切到动图（GIF/WebP）必停视频**：正在播放 MP4 时切到 GIF，`vidEl.pause()` 被调用、`src` 属性被移除、`vidEl.load()` 被调用。
  4. **滑条拖拽锁与节流**：`pointerdown` → 连续触发 20 次 `oninput` → 期间触发 `ontimeupdate` 不覆盖 `seeker.value`、`currentTime` 赋值次数被节流显著压缩 → `change`/`pointerup` 后精确写入最终值并解除锁。
  5. **异步路径不覆盖 `loadedmetadata` 监听器 & 竞态保护**：切条 A（异步）→ 立刻切条 B → A 的 Promise 晚到时不得篡改 B 的 `src` 或播放状态，且原有 `loadedmetadata` UI 逻辑保持工作。
  6. **布局切换恢复播放进度**：`updateLayoutMode` 写入 `_restoreVideoTime` / `_restoreVideoPaused` 后，新 `vidEl` 就绪时正确恢复进度与播放态。
  7. **目录树局部更新与分屏隔离**：切条不重写 `#gallery-video-tree-panel.innerHTML`，仅切换 `.active`；分屏下 `focus='image'` 时调 `setVideoActive` 不触碰 `#gallery-tree-panel`。
  8. **`clearActiveSideTree(true)` 与 `cleanupGallery()`**：中止预热、清空 `vidEl`、重置滑条与状态提示。
  9. **`gallery-meta.js` 回归**：分屏同时触发图片+视频侧元数据请求不会互相取消；人为 abort 后不把 `null` 写入 `metaCache`；构造含尾部 `moov -> udta -> meta -> keys/ilst` 的非 faststart MP4 字节切片，验证 `_readStreamedMP4Metadata` 能成功提取 `prompt`（不再返回 `null`）。

#### 5.3 改造 `cmd/gallery-video-bench/main.go`
- 废弃纯字符串关键词打分逻辑，改为启动真实 `httptest.Server`（挂载 `compress.Compress` + `gallery.Handler`），执行真实的：
  - 顺序切条首个 256 KiB Range 延迟（p50/p95）；
  - 单文件高频 50 次随机位置 Range Seek 延迟与吞吐；
  - 并发中断取消后的资源/句柄回收校验。

#### 5.4 文档同步（强制）
- 按 `AGENTS.md` 文档同步规范，更新：
  - `PROJECT_MAP.md`：替换顶部单行"最后核对"摘要，登记新增测试文件（`internal/api/compress/compress_test.go`、`internal/api/gallery/fs_handlers_video_test.go`、`web/gallery-video.test.js`）及对应模块说明；过程叙述追加至 `docs/changelog/PROJECT_MAP.md` 顶部。
  - 若 `docs/playground-architecture.md` 覆盖 Gallery 模块，同步更新其顶部"最后核对"行与相关锚点。

---

## 4. 最终验收标准（Definition of Done）

1. `go test -race ./internal/api/compress/... ./internal/pathgrant/... ./internal/api/gallery/...` 全部 PASS。
2. `go test ./...` 全部 PASS，`go build .` 编译通过。
3. `node web/gallery-video.test.js`、`node web/gallery-edit-contract.test.js`、`node web/gallery-exclude.test.js` 全部 PASS。
4. `go run ./cmd/gallery-video-bench` 实测真实 HTTP Range 切换与高频 Seek 通过，无失败与句柄残留。
5. 对照第 2 节 `GV-01` ~ `GV-18` 全部 18 项，逐项有对应代码实现与自动化测试覆盖。
