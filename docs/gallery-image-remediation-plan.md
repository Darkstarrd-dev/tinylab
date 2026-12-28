# Gallery Image Viewer 稳定性与交互体验完整修复实施方案

> **状态**：待执行（已整合前后端全链路审计结果、当前工作区基线与 `docs/gallery-video-remediation-plan.md` 协同边界）
> **目标**：彻底解决 Gallery 图片查看器在高频切图、快速切目录、多压缩包并发导入、大目录缩略图加载、AI 审核、节点删除与分屏协作下的交互卡顿、画面回跳错乱、HTTP/1.1 连接池耗尽（“页面可点击但实际无法响应”）、浏览器内存无限膨胀、切页后缩略图永久空白及后端 ZIP 重复解析问题。
> **关联约束**：遵守根目录 `AGENTS.md` 与 `PROJECT_MAP.md` 同步规则——零新增外部依赖（复用现有 `golang.org/x/image` 与 Go 标准库）、无前端框架、不新增前端 JS 脚本（免改 `internal/feature/feature.go` 清单），完成后必须同步更新 `PROJECT_MAP.md` 与相关文档，并执行全部 Go/Node 回归测试。

---

## 1. 当前基线、协同边界与系统硬约束（执行前必读）

### 1.1 与 `docs/gallery-video-remediation-plan.md` 的协同规则
本方案与 Video 方案共享以下文件：
- 后端：`internal/api/compress/compress.go`、`internal/api/gallery/fs_handlers.go`、`internal/api/gallery/register.go`
- 前端：`web/playground/static-pg/gallery/gallery-meta.js`、`gallery-layout.js`、`gallery-tree.js`、`gallery-fullscreen.js`、`gallery.js`、`web/static/style-gallery.css`

**执行协同硬规则**：
1. 无论 Video 方案已落地还是尚未落地，修改共享文件时**必须保留** Video 方案的既有改进（包括 `compress.go` 的 `video/`/`206`/Range 旁路、`fs_handlers.go` 的 `galleryContentType` + `entryCache` + `SetWriteDeadline(time.Time{})`、`pathgrant.go` 的 `RLock` + `childCache`、`gallery-layout.js` 的 `_dndBound` 与 `_restoreVideoTime`/`_restoreVideoPaused`）。
2. `gallery-meta.js` 的 `_metaAbortCtrls = { image: null, video: null }` 与“禁止将 `AbortError` 写入 `metaCache`”为音视频共用改造，如执行时已存在则直接复用并在其基础上补齐图片侧 Range 探测与有界 LRU。
3. 严禁修改 `internal/api/gallery/register_test.go`、`web/gallery-exclude.test.js`、`web/gallery-edit-contract.test.js` 中已锁定的合法契约（如 `gallerySessionStore` 的确定性 LRU 淘汰顺序、i18n 双向 key 对齐等）。

### 1.2 必须严守的系统硬约束
1. **HTTP/1.1 同源 6 连接池预算**：
   - 明文 HTTP/1.1 下 Chromium / WebView2 同源上限 **6 条并发连接**；全局常驻 SSE（`TinyLabSSEHub` + `/api/ui/events`）已占 **2 条**，Gallery 仅剩 **4 条**可用槽位。
   - **图片侧连接池配额硬指标**：主图请求（1 条，最高优先级）+ 缩略图调度器（并发上限 ≤ 2，且主图加载中让路）+ 邻近预加载（并发 = 1，仅在主图 `onload` 后延迟启动且切图即中止）+ 元数据/排除请求（受单侧 `AbortController` 管控），任何时刻稳态并发 ≤ 4 条，绝不饿死主图与控制面 API。
2. **浏览器与 Go 进程双端内存有界**：
   - 前端主图与缩略图 `blob:` URL 必须实行有界 LRU 淘汰（超上限自动 `FsApi.BlobTracker.revoke`），严禁无上限累积。
   - 后端缩略图缓存、ZIP 索引缓存、`gallerySessionStore` 均须受条目数 + 字节数 + TTL 三重上限约束，并提供可观测的清理钩子。
3. **路径能力契约（F-03/F-28/F-30）**：
   - 浏览器**绝不提交绝对文件路径**。一切后端删除、写回、读取、缩略图请求均只允许通过 `grantId + rel`、`sessionId + zipPath`、`sourceId + entryPath`、`assetId` 等服务端签发令牌，且全程校验 `owner.From(r.Context())`。
4. **Windows 文件句柄零泄漏**：
   - 后端任何打开磁盘文件的只读/索引/缩略图路径，必须在单次请求结束前确定性 `Close()`（或在受控池中于删除/Clear 时立即关闭），绝不可在删除或重命名本地图片/ZIP 时因进程持锁报 `sharing violation`。

---

## 2. 问题追踪矩阵（全量 16 项）

| ID | 优先级 | 模块 | 问题描述 | 涉及关键位置 |
|---|---|---|---|---|
| **GI-01** | **P0** | `gallery-tree.js` | `renderActive` / `updateInfo` 无切图序号守卫（慢图晚到覆盖新图）；单次切图触发 2~3 次完整原图下载（`ensureMainSrc` + `updateInfo` + `readItemMetadata`）与重复解码 | `gallery-tree.js:796-861` |
| **GI-02** | **P0** | `gallery-io.js` / `gallery-state.js` / `gallery.js` | 后端图片未直连 HTTP 缓存，全量走 `fetch→Blob→ObjectURL` 且无界滞留内存；**`clearObjectURLs()` 清 `thumbURL` 却未重置 `thumbReady = false`，导致切换标签页回到 Gallery 后缩略图永久空白** | `gallery-io.js:204-273`、`gallery-state.js:417-457`、`gallery.js:109` |
| **GI-03** | **P0** | `gallery-tree.js` / `gallery-io.js` | 缩略图 `IntersectionObserver` 无并发上限、无 in-flight 去重锁、无切目录中止机制，瞬间发 15~22 个全尺寸原图请求打爆 HTTP/1.1 连接池致“页面可点击但无响应”；TIFF 缩略图必裂 | `gallery-tree.js:752-793`、`gallery-io.js:246-273` |
| **GI-04** | **P0** | `gallery-fullscreen.js` / `gallery-tree.js` | `setActive` 无越界保护/回绕：首张按 `←` 或末张/Autoplay 播完按 `→` 直接将 `index` 置为 `-1` 或 `>= len`，清空主视图并持续越界 | `gallery-fullscreen.js:6-14`、`gallery-tree.js:863-896` |
| **GI-05** | **P0** | `gallery-fullscreen.js` / `zip_handlers.go` | 节点级删除（`Shift+Del`）遗留旧路径协议：`itemsInNode` 漏 `kind==='backend'`、`canNodeDiskDelete` 检查已不存在的 `rootDirPath`/`absPath`、`deleteNodeFromDisk` 发已废弃的 `path`/`zipAbsPath` 触发后端 `410 Gone`；`galleryZipWriteback` 缺 `rel` 支持 | `gallery-fullscreen.js:827-853, 1124-1168`、`zip_handlers.go:298-320` |
| **GI-06** | **P0** | `zip.go` / `zip_handlers.go` / `session_store.go` / `zip_adapter.go` / `archive/register.go` | 每次读 ZIP/归档单张图都重解整份 Central Directory + O(N) 编码扫描（归档还重做 `os.Open`/`Close`）；`galleryGetZipEntry` 硬设 `Cache-Control: no-store`；`archive/register.go` 无缓存头且 7z/RAR 无提取并发限流；`session_store.get` 每次读做 O(N) 切片搬移 | `zip.go:156-197`、`zip_handlers.go:113-143`、`session_store.go:194-211`、`zip_adapter.go:155-212` |
| **GI-07** | **P1** | `gallery-tree.js` / `gallery-layout.js` / `style-gallery.css` | 缺少可中止的邻近图片预加载（±1）与 `img.decode()` 预解码；主图切换无加载延迟提示与 `onerror` 错误态提示（慢图/403/404 静默停在旧图） | `gallery-tree.js:796-846`、`gallery-layout.js:225-234` |
| **GI-08** | **P1** | `gallery-tree.js` | 每次切图 O(N) 遍历全目录缩略图与目录树 DOM；单操作重复重建缩略图条/树 2~3 次；Autoplay+`playTime` 排序每 1 秒全量重排销毁 DOM 致滚动复位；节点未统一走事件委托 | `gallery-tree.js:154-579, 685-716, 804-891` |
| **GI-09** | **P1** | `gallery-meta.js` / `gallery-layout.js` / `gallery-tree.js` | 分屏模式左右 pane 重复 DOM ID；焦点在视频侧时图片侧触发 `renderTreePanel()` 错刷视频树；`gallery-meta.js` 图片仍全量下载整图、单 `_metaAbortCtrl` 分屏互杀且把 `null` 写死进无界 `metaCache` | `gallery-meta.js:29-115`、`gallery-layout.js:158-259`、`gallery-tree.js:154-157` |
| **GI-10** | **P1** | `gallery-io.js` / `fs_handlers.go` / `zip_handlers.go` | `BACKEND_ZIP_CONCURRENCY=12` 击穿连接池且每 120ms 反复重排/重建主图与缩略图；`rehydrateZipSession` 并发 6 撞后端 `uploadSem=2` 报 `429` 无重试；`listGalleryFiles` 同步全量扫盘无上限、不响应 `r.Context().Done()` | `gallery-io.js:430-515`、`fs_handlers.go:200-237`、`zip_handlers.go:41-52` |
| **GI-11** | **P1** | `gallery-exclude.js` / `exclude_handlers.go` | Exclude 关闭时每次切目录命中 `|| !ex.config.enabled` 白做全量 `applyExcludeProjection` 重排重绘；本地 SHA-256 不可取消导致旧目录晚到打断当前视图；后端检查不响应 `ctx.Done()` | `gallery-exclude.js:264-470`、`exclude_handlers.go:351-396` |
| **GI-12** | **P1** | `gallery-review.js` / `gallery-fullscreen.js` | **多 ZIP 包时 `entryIndexToArrayIndex` 不校对包 ID 会跨包误标删图**；非 ZIP 节点点 Start 漏 `return` 访问 `queue[0].dir` 崩溃并锁死界面；并发数输入框 `onchange` 未写回状态；轮询无 in-flight 守卫且每秒重绘面板；全屏未重定向 AI Review 方向键 | `gallery-review.js:10-16, 338-347, 633-646, 725-779`、`gallery-fullscreen.js:195-370` |
| **GI-13** | **P2** | `gallery-meta.js` / `gallery-io.js` / `gallery-fullscreen.js` / `gallery.js` | `onMetaOverlayKeyDown` 离页后仍吞全局 `Escape`；`onPaste` 未检查输入框焦点；全屏 `isInput` 放行了其他快捷键；`cleanupGallery` 漏清 `_markAdvanceTimer`/`_pgTimer`/`metaCache` | `gallery-meta.js:557-566`、`gallery-io.js:1163-1178`、`gallery-fullscreen.js:211-216`、`gallery.js:60-110` |
| **GI-14** | **P2** | `gallery-layout.js` / `gallery-tree.js` / `register.go` | 分屏单侧 Clear 调 `/api/gallery/clear` 误杀另一侧后端会话；图片侧 Clear 重复发两次 `/api/gallery/clear` 触发两次 `runtime.GC()` STW | `gallery-layout.js:397-413`、`gallery-tree.js:683`、`register.go:191-210` |
| **GI-15** | **P2** | `internal/gallery/gallery.go` / `zip.go` / `archive/register.go` | `.avif` 支持不一致：本地 ZIP 过滤掉 `.avif`，归档 MIME 映射缺 `.avif` 回落 `application/octet-stream` | `gallery.go:15-24`、`zip.go:202-219`、`archive/register.go:679-709` |
| **GI-16** | **P2** | `gallery-state.js` / `gallery-tree.js` | `showMsg._timer` 分屏共用单定时器导致一侧提示永久滞留；`deleteItemMark` 300ms 延迟锁在快速连标时静默吞键且未清理定时器 | `gallery-state.js:228-248`、`gallery-tree.js:910-928` |

---

## 3. 分阶段详细实施方案

### Phase 1：后端稳态、O(1) ZIP 索引、服务端缩略图与缓存强化

#### 1.1 `internal/gallery/` — 索引化 ZIP 读取与 `.avif` 对齐（修复 GI-06、GI-15）
1. **`internal/gallery/gallery.go` & `internal/gallery/zip.go`**：
   - `SupportedExts` 增加 `"avif": true`；`contentTypeForExt` 增加 `case ".avif": return "image/avif"`。
   - 新增可复用只读索引结构 `ZipIndex`（保存在 `internal/gallery/zip.go`）：
     ```go
     type ZipIndex struct {
         zr     *zip.Reader
         byPath map[string]*zip.File // CleanZipPath(decodeZipName(f.Name)) -> *zip.File
     }
     func NewZipIndex(reader io.ReaderAt, size int64) (*ZipIndex, error)
     func (idx *ZipIndex) GetEntry(identifier string) ([]byte, string, error)
     ```
   - `NewZipIndex` 仅解析一次 Central Directory 并一次性建立 `byPath` 哈希表；`GetEntry` 对数字索引与规范路径均实现 **O(1)** 查找（保留 `maxZipEntrySize = 100 MiB` 限制）。保留原包级 `GetZipEntry(reader, size, identifier)` 签名（内部可复用/兼容现有调用与测试）。

#### 1.2 `internal/api/gallery/session_store.go` — O(1) LRU 与 `ZipIndex` 随会话缓存（修复 GI-06）
1. 将 `order []string` 替换为 `container/list`（`ll *list.List` + `elem *list.Element` 字段挂在 `zipSession` 上），`bumpLocked` 与 `removeLocked` 从 O(N) 切片搬移降为 **O(1)**，**严格保持与既有 `TestSessionStore_LRUEviction` / `TestSessionStore_Touch` 100% 一致的确定性 LRU 顺序**。
2. 在 `zipSession` 上惰性缓存 `index *gallerylib.ZipIndex`（由 `sync.Once` 或受锁字段在首次 `getIndex()` 时构建，并在 `update()` 替换 `data` 时重置为 `nil`）。
3. 新增 `getIndex(owner, sessionID string) (*gallerylib.ZipIndex, []byte, bool)`：
   - 命中时 O(1) 返回已构建的 `*gallerylib.ZipIndex`；读 ZIP 条目时不再每次 `zip.NewReader` + 全目录扫描。

#### 1.3 `internal/api/gallery/thumb_handler.go`（新建）— 服务端轻量缩略图端点与有界缓存（修复 GI-03、GI-06）
1. 在 `Handler` 注册 `GET /api/gallery/thumb`（受 `owner.Middleware` 保护）：
   - 支持与图片查看一致的 4 种受控寻址参数：
     - `?grantId=...&rel=...`
     - `?sessionId=...&zipPath=...`
     - `?sourceId=...&entryPath=...`
     - `?assetId=...`
   - 可选尺寸参数 `?size=300`（默认 `300`，夹紧 `[64, 512]`）。
2. **安全与资源护栏**：
   - 并发信号量 `thumbSem chan struct{}`（容量 `max(2, min(4, runtime.NumCPU()/2))`）：`select { case h.thumbSem <- struct{}{}: defer ...; case <-r.Context().Done(): return }`，请求被浏览器 `abort()` 时立刻放弃排队，绝不积压 goroutine 与 CPU。
   - **解码前尺寸预检**：调用 `gallerylib.ImageDimensions(data)` 检查是否超过 `maxImageDim`（复用现有解压炸弹防线）。
   - **解码与缩放（零新增依赖）**：复用已引入的 `image/jpeg`、`image/png`、`image/gif`、`golang.org/x/image/webp`、`golang.org/x/image/bmp`、`golang.org/x/image/tiff` 与 `golang.org/x/image/draw`（`draw.ApproxBiLinear` 保持长宽比缩放至最长边 `<= size`；若原图已小于等于 `size` 且为 JPEG/PNG/WebP 可直接输出或轻压 JPEG quality 80）。
   - 对纯 Go 暂不支持解码的格式（如 `.avif`），返回 `415 Unsupported Media Type`（带 JSON `{"code":"thumb.unsupported-format"}`），前端平滑降级到原生 `createImageBitmap`。
   - **有界缩略图内存 LRU 缓存 `thumbCache`**：上限 `256` 条、总字节 `<= 24 MiB`、TTL `10 分钟`；key 包含 `ownerID + sourceKey + version(mtime/size或sessionVersion) + size`；在 `galleryClear`（`scope="image"`/`"all"`）及对应条目删除/编辑覆盖时可按 owner 清理。
   - **响应头**：`Content-Type: image/jpeg`、`Cache-Control: private, max-age=300`、`ETag`（命中 `If-None-Match` 直接 `304 Not Modified`）。

#### 1.4 `internal/api/gallery/zip_handlers.go` & `fs_handlers.go` & `register.go` & `exclude_handlers.go`（修复 GI-05、GI-06、GI-10、GI-11、GI-14）
1. **`zip_handlers.go`**：
   - `galleryGetZipEntry` 改用 `h.sessions.getIndex(...)` 实现 O(1) 提取；增加 `ETag`（基于 `sessionID + entryPath + len(entry)` 或条目索引+大小）与 `Cache-Control: private, max-age=300`（删除硬编码 `no-store`，改由 URL/sessionId 版本天然失效，删除条目更新 session 时递增 `session.version` 纳入 ETag 保证不会命中陈旧缓存！）。
   - `galleryZipWriteback` 增加可选 `Rel string \`json:"rel"\`` 字段：当 `req.Rel != ""` 时调用 `h.grants.ResolveChild(ownerID, req.GrantID, req.Rel, pathgrant.OpWrite)`，修复目录 grant 下子 ZIP 写回失败（GI-05）。
   - `galleryListZip`：保留 `uploadSem` 防内存尖峰，响应 `429` 时附加 `Retry-After: 1` 头方便前端退避重试。
2. **`fs_handlers.go`**：
   - `listGalleryFiles(ctx context.Context, dir string, maxFiles int) ([]galleryFsEntry, bool, error)`：
     - 接受 `r.Context()`，每遍历 256 个文件检查一次 `ctx.Err()`，客户端断开立刻中止扫盘；
     - 设置合理软上限（如 `maxGalleryScanFiles = 50000`），超限截断并在响应中返回 `truncated: true`，防止误选系统根目录拖死后端；
     - 遍历过程中对 `.avif` 在 `galleryImgExts` 正常归类为 `"image"`。
3. **`register.go`**：
   - `galleryClear` 兼容解析可选 JSON body `{"scope": "image" | "video" | "all"}`（空 body 或非法 body 默认 `"all"`）：
     - `"image"`：清 `sessions`（仅图片 ZIP）+ `thumbCache`，不误杀视频 `entryCache`；
     - `"video"`：清 `entryCache`，不误杀图片 `sessions`；
     - `"all"`：全部清理。
   - `runtime.GC()` + `debug.FreeOSMemory()` 增加去抖（如 2 秒内至多触发一次），防止重复调用造成 STW 停顿。
4. **`exclude_handlers.go`**：
   - `galleryCheckExcludeHashes` 的 `GrantID` 与 `SourceID` 循环内加入 `if r.Context().Err() != nil { return }`，客户端切走目录取消请求后后端立即停止磁盘/归档读取。

#### 1.5 `internal/api/archive/register.go` & `internal/archive/zip_adapter.go` & `internal/api/compress/compress.go`（修复 GI-06、GI-15）
1. **`internal/api/archive/register.go`**：
   - `mimeForName` 增加 `case ".avif": return "image/avif"`；`kindForName` 同步加入 `".avif"`。
   - `getSourceEntry` 增加 `Cache-Control: private, max-age=300` 与弱 `ETag`（基于 `sourceID + se.refID + entryPath`，`zipReplace` 会更换 `se.refID`，故缓存自动失效绝不陈旧）；对非 ZIP（7z/RAR 外部工具）增加有界并发信号量（如最多 2 路并发外部解压，尊重 `r.Context().Done()`），避免 20 个并发请求同时拉起 20 个 `7z.exe`/`unrar.exe`。
   - 对 ZIP 类型 `sourceEntry`：在 `sourceEntry` 中按需缓存路径到 entry 索引的只读映射（或复用 `archive.ZIP` 的 index-cached reader；注意 Windows 下读完立即关闭句柄或仅缓存 `path -> entryIndex` 轻量 map，不长期占用文件句柄，**既 O(1) 定位又零 Windows 文件锁**！）。
2. **`internal/api/compress/compress.go`**：
   - 入口旁路路径扩展覆盖二进制媒体端点：`/api/gallery/file`、`/api/gallery/thumb`、`/api/gallery/tiff`、`/api/gallery/zip/` 前缀、`/api/archive/sources/` 的 `/entries/`，免除无意义的 `compressWriter` 包装与头检查开销。

---

### Phase 2：前端图片主视图状态机、有界 LRU、缩略图调度器与邻近预加载

#### 2.1 `web/playground/static-pg/gallery/gallery-state.js` — 有界 Blob LRU 与状态复位（修复 GI-02、GI-16）
1. **新增有界 Blob LRU 管理器（分别管主图与缩略图）**：
   - `MAIN_BLOB_LRU_MAX = 24`、`THUMB_BLOB_LRU_MAX = 240`、`META_CACHE_MAX = 200`。
   - 维护有序数组/Map（`galleryState._mainBlobLRU`、`_thumbBlobLRU`）：
     - `touchMainBlobLRU(item)`：将该 item 移到队尾；超出 `MAIN_BLOB_LRU_MAX` 时，从队头淘汰**非当前展示项（`item !== galleryState.items[galleryState.index]`）**，调用 `FsApi.BlobTracker.revoke(evicted.mainURL)` 并置 `evicted.mainURL = null`。
     - `touchThumbBlobLRU(item)`：超出 `THUMB_BLOB_LRU_MAX` 时，优先淘汰不在当前文件夹 `currentFolderIndices` 内的旧缩略图，revoke 并置 `evicted.thumbURL = null; evicted.thumbReady = false`。
2. **修复 `clearObjectURLs()` 遗漏 `thumbReady = false`（必现 Bug GI-02）**：
   - 在 `clearObjectURLs()` 清空 `item.thumbURL = null` 时，**同步设置 `item.thumbReady = false; item._thumbLoading = false;`**，并清空 `_mainBlobLRU` / `_thumbBlobLRU`。确保切去其他标签页再回到 Gallery 时，所有缩略图正常重新加载。
3. **修复 `showMsg` 分屏单定时器串扰（修复 GI-16）**：
   - 将单一 `showMsg._timer` 改为挂在目标 DOM 元素上（`el._msgTimer`），左右两个 pane 的提示各自独立 3 秒后消失，互不覆盖取消。

#### 2.2 `web/playground/static-pg/gallery/gallery-io.js` — 主图直连加速、可中止缩略图队列、导入防抖与重试（修复 GI-01、GI-02、GI-03、GI-10、GI-13）
1. **新增 `getImageDirectURL(item)`（后端图片直连，不经 JS Blob 中转）**：
   - 对非 TIFF 的以下来源直接返回受控后端 URL（充分利用浏览器原生解码管道与 `Cache-Control: private, max-age=300`）：
     - `item.kind === 'backend' && item.grantId` → `/api/gallery/file?grantId=...&rel=...`（若有 `item._cacheBust` 覆盖版本号则拼 `&_v=...`，保证编辑覆盖后立即刷新不读旧缓存）；
     - `item.kind === 'zip' && !isTiff(item.name)`：仍需兼容 404 自动 `rehydrateZipSession`，可通过轻量 `fetch(..., { signal })` 或先直连并在 `onerror` 触发一次性 rehydrate 回落（**推荐方案**：对 `backend` 非 TIFF 走直接 URL；对 `zip` 走可中止 `fetch(url, { signal })` 命中浏览器 HTTP 缓存再进有界 `MAIN_BLOB_LRU_MAX=24`，兼顾自动 404 rehydrate 与有界内存；对 `plain` File 直接同步 `FsApi.BlobTracker.create(item.file)` 并纳入 LRU）。
2. **`getItemBlob(item, signal)` 支持透传 `AbortSignal`**：
   - 所有 `fetch(...)`（`backend`、`zip`、`archive`、`tiff`）全部接收可选 `signal` 参数，使主图、缩略图、预加载、元数据在切图或切目录时能立刻真正中断底层 HTTP 请求并释放 TCP 连接槽位！
3. **`ensureMainSrc(item, signal)` 去重与错误处理**：
   - 已有 `item.mainURL` 时直接 `touchMainBlobLRU(item)` 并返回；
   - `isTiff(item.name)` 透传 `signal` 到 `getItemBlob` 和 `fetch('/api/gallery/tiff', { method: 'POST', body: blob, signal })`；
   - 失败时不再吞掉异常返回 `undefined`，而是区分 `AbortError`（静默忽略）与真实错误（抛出供 `renderActive` 展示明确错误提示）。
4. **缩略图调度器重构（核心防卡死，修复 GI-03）**：
   - 引入有界并发队列（`THUMB_CONCURRENCY = 2`）、`_thumbQueue = []`、`_thumbActive = 0`、`_thumbAbortCtrl = null`、`_thumbPausedForMain = false`：
     - 主图加载期间设置 `_thumbPausedForMain = true`，主图 `onload`/`onerror` 或 600ms 超时兜底后恢复派发，确保主图永远独占优先槽位；
     - `cancelAllThumbs()`：切目录、清列表、离页时调用，立即清空 `_thumbQueue` 并 `abort()` 全部在途缩略图请求，同时把在途项的 `_thumbLoading = false` 复位；
     - `ensureThumb(item)`：
       - 若 `item.thumbReady || item._thumbLoading` 直接返回（消除重复并发下载）；
       - 标记 `item._thumbLoading = true` 并入队（支持后入优先或视口内优先）；
       - 优先走后端缩略图 `/api/gallery/thumb?...&size=300`（支持 `backend` / `zip` / `archive` / `assetId`，直接下发 ~15 KiB JPEG，**同时天然修复 TIFF 缩略图**！）；
       - 若后端返回 `415`（如 `.avif`）或来源为本地 `fs`/`plain` 文件，则走原有 `createImageBitmap` + `OffscreenCanvas` 生成 JPEG 缩略图；
       - 成功后写入 `setThumbURL(item, url)`、`touchThumbBlobLRU(item)`、`item.thumbReady = true`，且仅在 `item.thumbImgEl && item.thumbImgEl.isConnected` 时赋值 `src`；失败（非 `AbortError`）时给 `item.thumbDivEl` 加 `.error` 样式（复用 `style-gallery.css` 已有 `.gallery-thumb.error` 样式！），**不再静默留白或卡死**。
5. **批量渐进导入限流与 429 退避重试（修复 GI-10）**：
   - `BACKEND_ZIP_CONCURRENCY` 从 `12` 降为 **`3`**（严守 HTTP/1.1 4 空闲连接预算，防止导入期间界面假死与 Go 端 12×1 GiB 内存尖峰）。
   - `processZipFilesProgressive` 并发上限从 `6` 降为 **`2`**（匹配后端 `uploadSem=2`），且 `rehydrateZipSession` 遇到 `429` 时执行最多 2 次指数退避重试（500ms / 1200ms）。
   - `PROGRESSIVE_FLUSH_MS` 调为 `250ms`；`appendNewItems` 仅当 `newItems` 确实影响当前目录时才更新缩略图条，**不再每次 flush 都无条件重调 `renderActive(galleryState.index)` 导致正在看的主图反复闪烁重下！**
6. **`onPaste` 焦点保护（修复 GI-13）**：
   - `onPaste(e)` 开头检查 `document.activeElement` 是否为 `INPUT` / `TEXTAREA` / `SELECT` / `isContentEditable`——若是且剪贴板包含纯文本，则直接 `return`，不调 `/api/gallery/paste-paths` 也不拦截正常文本粘贴！

#### 2.3 `web/playground/static-pg/gallery/gallery-tree.js` — `renderActive` 状态机、消除重复下载与邻近预加载（修复 GI-01、GI-07）
1. **单调递增加载序号 + 主图取消控制**：
   - `galleryState._imgLoadSeq = (galleryState._imgLoadSeq || 0) + 1; var seq = galleryState._imgLoadSeq;`
   - 若存在上一次 `_mainAbortCtrl`，立即 `_mainAbortCtrl.abort()` 并新建本次 `AbortController`。
   - 切图时立即调用 `cancelImagePreload()` 中止在途邻近预加载。
2. **彻底砍掉 `updateInfo` 的二次原图下载（修复 GI-01）**：
   - 展示信息直接来自 `imgEl.onload`（`imgEl.naturalWidth + 'x' + imgEl.naturalHeight`）+ `item.size`（已在导入或首个 `ensureMainSrc` 的 `blob.size` 中记录；仅当 `item.size <= 0` 且为本地 `fs` handle 时轻量 `handle.getFile()` 取 `size`，绝不再为拿尺寸而二次 HTTP 下载并 `createImageBitmap` 解码！）。
   - `imgEl.onload` / `imgEl.onerror` 内部均先校验 `galleryState._imgLoadSeq === seq && galleryState.index === index` 后才更新 UI，彻底杜绝竞态覆盖。
3. **加载中与错误态视觉反馈（修复 GI-07）**：
   - 在 `gallery-layout.js` 图片主容器内增加轻量状态胶囊 `<div class="gallery-img-status" id="gallery-img-status" style="display:none"></div>`（样式与视频态对齐，纯 CSS 半透明胶囊，`pointer-events: none`）。
   - 切到尚未缓存的新图时启动 `180ms` 延迟定时器显示 `Loading...`；`onload` 立即清除定时器并隐藏胶囊；`ensureMainSrc` 抛错或 `imgEl.onerror` 时隐藏加载态，清晰显示错误原因（如 `403` 提示授权过期请重新打开目录，`404` 提示文件已移动或删除），绝不静默停留在上一张旧图上。
4. **邻近图片智能预加载（修复 GI-07）**：
   - 主图 `onload` 触发后，延迟 `150ms` 串行预加载 `next = (index + 1) % n`（可选再预热 `prev = (index - 1 + n) % n`，单并发、使用独立 `_imgPreloadAbortCtrl`）：
     - 对 `backend` 非 TIFF 图片：创建离屏 `new Image()` 设 `src = directURL` 并调 `img.decode().catch(()=>{})` 预热解码缓存；
     - 对 `zip` / `tiff` / `fs` 图片：调 `ensureMainSrc(target, preloadSignal)` 进入有界 `MAIN_BLOB_LRU_MAX`，随后同样做一次轻量预解码；
     - 切图、清列表、离页时立刻调用 `cancelImagePreload()`。

---

### Phase 3：导航边界、节点级删除、目录树局部刷新与分屏解耦

#### 3.1 `web/playground/static-pg/gallery/gallery-tree.js` — `setActive` 边界回绕、O(1) 局部刷新与事件委托（修复 GI-04、GI-08、GI-09、GI-14、GI-16）
1. **修复 `setActive(index)` 首尾越界（修复 GI-04）**：
   - 与 `setVideoActive` 对齐回绕语义：
     ```js
     var n = galleryState.items.length;
     if (!n) return;
     index = ((index % n) + n) % n;
     ```
   - 保证首张按 `←` 回到末张、末张按 `→` 与 Autoplay 播完末张自然循环回首张，永不越界清屏。
2. **O(1) 缩略图高亮与事件委托（修复 GI-08）**：
   - 在 `gallery-layout.js` 的 `bindEventsForCurrentLayout()` 为 `#gallery-thumbnails` 绑定一次性点击事件委托（`e.target.closest('.gallery-thumb')` 读取 `dataset.idx`），`renderThumbnails()` 中不再为数千个缩略图逐个 `addEventListener`。
   - 用 `galleryState._activeThumbEl` 记录当前高亮缩略图节点；`renderActive` 切换高亮从 O(N) 遍历降为 **O(1)**（旧节点 `remove('active')`，新节点 `add('active')`）。
   - 合并冗余的 `renderThumbnails()` / `renderTreePanel()` 调用：在 `removeItem`、`removeItemsByFilter`、`appendItems`、`appendNewItems`、`clearActiveSideTree` 中消除同一操作内连续 2~3 次重复重建缩略图条和目录树。
3. **修复 Autoplay + `playTime` 排序每秒销毁 DOM（修复 GI-08）**：
   - Autoplay 运行期间不再每次 `setActive` 全量 `sortItems` + 重建树和缩略图条；仅在 `stopAutoplay()` 或用户主动点击排序/展开目录树时（或节流 ≥ 10 秒且仅更新树文本数值而不重建缩略图条）刷新 `playTime` 排序。
4. **`renderTreePanel(targetSide)` 按侧显式渲染与局部激活（修复 GI-09）**：
   - 增加可选参数 `targetSide`（`'image' | 'video'`，省略时保持原焦点推断逻辑）：所有图片侧操作（`updateDirStructure`、`clearActiveSideTree(false)`、排除投影、AI Review）均显式传 `'image'`，视频侧传 `'video'`，彻底消除分屏下焦点在视频侧时图片更新错刷视频树的 Bug。
   - `updateCurrentFolderItems` 中节点 `scrollIntoView({ block: 'nearest', behavior: 'auto' })` 改为 `'auto'`（避免高频连按切目录时多个 smooth 滚动打架抖动），并用 `galleryState._activeImgTreeNode` 实现 O(1) 切换 `.active`。
   - 统一目录树点击处理，移除 `gallery-layout.js` 中与 `gallery-tree.js` 重叠的重复 `tp.onclick` 绑定。
5. **修复 `clearActiveSideTree` 双发 Clear 与分屏串扰（修复 GI-14）**：
   - `clearActiveSideTree(forceVid)` 内部根据 `isVidActive` 调用一次 `POST /api/gallery/clear` 并传 `{ scope: isVidActive ? 'video' : 'image' }`；同步调用 `cancelAllThumbs()`、`cancelImagePreload()`、清除 `_markAdvanceTimer` 与 `_pgTimer`、清空对应侧元数据缓存。
   - 移除 `gallery-layout.js` 中 `clearBtn.onclick` / `vidClearBtn.onclick` 里多余的 `fetch('/api/gallery/clear')`。
6. **修复 `deleteItemMark` 连标体验（修复 GI-16）**：
   - 若前一次 `_markAdvanceTimer` 仍在等待中，用户再次按 `Delete` 时不再静默丢弃，而是立刻 `clearTimeout` 推进到下一张并标记（或按清晰防误触逻辑即时生效），并在 `clearActiveSideTree` / `cleanupGallery` 中确保清理 `_markAdvanceTimer`。

#### 3.2 `web/playground/static-pg/gallery/gallery-fullscreen.js` — 修复节点级磁盘删除与全屏焦点保护（修复 GI-05、GI-12、GI-13）
1. **全面迁移节点删除至 Grant 能力协议（修复 GI-05）**：
   - `itemsInNode(curDir, item, nodeType, packId, rootHandle)`：
     - `disk-root`：同时匹配 `(it.kind === 'fs' && it.rootDirHandle === rootHandle)` 与 `(item.kind === 'backend' && item.grantId && it.kind === 'backend' && it.grantId === item.grantId)`；
     - `disk-subdir`：同样同时匹配 `fs` 与 `backend`（同 `grantId` 且 `getDirPath(it.path) === curDir || it.path.startsWith(curDir + '/')`）。
   - `canNodeDiskDelete(nodeType, item, rootHandle)`：
     - `disk-root` / `disk-subdir`：判断 `(rootHandle && typeof rootHandle.remove === 'function') || (item.kind === 'backend' && !!item.grantId)`（废弃死属性 `rootDirPath`/`absPath`）。
     - `deleteCurrentVideo()` 同样将 `canDiskDelete` 中的 `!!targetItem.absPath` 修正为 `!!targetItem.grantId`。
   - `deleteNodeFromDisk(...)`：
     - `zip-subdir`（legacy session）：写回改为 `{ sessionId: packId, grantId: item.grantId, rel: item.zipRel || '' }`（不再发已返回 `410` 的 `zipAbsPath`）；
     - `disk-root`（backend）：发 `DELETE /api/gallery/fs` body `{ grantId: item.grantId, rel: '', recursive: true }`；
     - `disk-subdir`（backend）：发 `DELETE /api/gallery/fs` body `{ grantId: item.grantId, rel: curDir, recursive: true }`；
     - `showTreeSelDeletePrompt` 中的 `anyDisk` 与循环体同步从 `rootDirPath` 迁移为 `kind === 'backend' && !!grantId`。
2. **修复全屏快捷键输入保护与 AI Review 对齐（修复 GI-12、GI-13）**：
   - `onFullscreenKey` 中当 `isInput` 为真时，除 `Escape` 外直接 `return`，防止输入框内打字误触发删除/翻页/切屏。
   - 在 `onFullscreenKey` 中补齐与 `onGalleryKeyDown` 一致的 `isReviewNav` 导航分支，并统一 `Delete` 键判断为 `galleryState.reviewState.active`。

#### 3.3 `web/playground/static-pg/gallery/gallery-layout.js` — 消除分屏重复 ID 隐患（修复 GI-09）
- 在 `buildPanelHTML` 中为图片/视频侧容器提供明确 `data-pane="image|video"` 属性，新增统一局部查询辅助 `_paneEl(isVid, selector)`，并将涉及 `meta-sidebar`/`toolbar-msg`/`img-status` 的查找收敛至对应 pane 内，避免 `document.getElementById` 在分屏下只命中左窗格。

---

### Phase 4：元数据侧栏、哈希排除与 AI Review 深度修复

#### 4.1 `web/playground/static-pg/gallery/gallery-meta.js`（修复 GI-01、GI-09、GI-13）
1. **分屏双侧 `AbortController` 隔离 & 禁缓存取消结果**：
   - `_metaAbortCtrls = { image: null, video: null }`，`readItemMetadata(item, side)` 仅取消同侧请求；被取消时返回哨兵（或 reject `AbortError`），**绝不写入 `galleryState.metaCache`**。
2. **后端 PNG 图片改为有界 Range 读取（消除 20 MiB 全图下载）**：
   - 对 `kind === 'backend'` 的 `.png` 图片，直接对 `/api/gallery/file?grantId=...&rel=...` 发起 `Range: bytes=0-262143`（256 KiB）；若在 256 KiB 内尚未碰到 `IDAT`/`IEND` 且无结果，再补发 `Range: bytes=0-2097151`（2 MiB）。非 PNG 图片（`.jpg`/`.webp`/`.bmp` 等当前不解析的格式）直接快速返回 `null`，**零网络请求**！
3. **`metaCache` 改为有界 LRU（上限 200 条）与稳定 Key**：
   - `_metaCacheKey(item)` 改用稳定标识：`item.grantId + ':' + item.rel` / `item.sourceId + ':' + item.zipPath` / `item.sessionId + ':' + item.zipPath` / `item.assetId` / `item.path + ':' + item.size`，**不再以易失效的 `blob:` `mainURL` 为主键**；在 `clearActiveSideTree` / `cleanupGallery` 中按需清理。
4. **修复 `onMetaOverlayKeyDown` 跨页拦截 `Escape`（修复 GI-13）**：
   - 在 `onMetaOverlayKeyDown` 开头增加页面存活检查：仅当 `document.getElementById('gallery-layout')` 存在且位于当前文档树内时才响应 `Escape`；在 `cleanupGallery()` 中同步中止 `_metaAbortCtrls.image` 与 `_metaAbortCtrls.video`。

#### 4.2 `web/playground/static-pg/gallery/gallery-exclude.js`（修复 GI-11）
1. **修复 Exclude 关闭时误触发全量重排重绘**：
   - [gallery-exclude.js:450](file:///C:/myrepo/tinylab/web/playground/static-pg/gallery/gallery-exclude.js#L450) 将 `if (anyMatched || !ex.config.enabled)` 改为 `if (anyMatched)`！当没有命中任何排除项（或排除关闭且未改变任何 `_excludedByHash` 标记）时，不触发 `applyExcludeProjection()`，消除切目录时的无谓闪烁与重排。
   - 若关闭模式下确实命中了新标记（需要给缩略图加 `EXC` 徽标），仅增量更新命中项的 `thumbDivEl` class/badge 与 `updateExcludeIndicator`，不再销毁重建整个缩略图条与目录树！
2. **为 `checkExcludeForDir` 增加可取消信号**：
   - 维护 `_excludeAbortCtrl`（按目录隔离，切目录或清列表时取消旧目录的在途 check 请求与本地 SHA-256 循环）；异步回调完成前检查 `signal.aborted`，防止旧目录结果晚到时意外打断当前目录浏览。

#### 4.3 `web/playground/static-pg/gallery/gallery-review.js`（修复 GI-12）
1. **修复多 ZIP 包跨包误标删图（高危数据 Bug）**：
   - 重写 `entryIndexToArrayIndex(entryIdx, node)`，增加必填归属比对：
     ```js
     function entryIndexToArrayIndex(entryIdx, node) {
       if (entryIdx == null) return -1;
       var items = galleryState.items || [];
       var wantSrc = node && node.sourceId ? node.sourceId : '';
       var wantSess = node && node.sessionId ? node.sessionId : '';
       var wantDir = node && node.dir != null ? node.dir : null;
       for (var i = 0; i < items.length; i++) {
         var it = items[i];
         if (!it || it.index !== entryIdx) continue;
         if (wantSrc && it.sourceId !== wantSrc) continue;
         if (!wantSrc && wantSess && it.sessionId !== wantSess) continue;
         if (!wantSrc && !wantSess && wantDir !== null && getDirPath(it.path) !== wantDir) continue;
         return i;
       }
       return -1;
     }
     ```
   - 所有调用点（`applyReviewFilterIncremental`、`updateReviewMatchIndices`、`updateReviewThumbnailDisplay`）均传入对应 `node`（或在 `rs.nodeMeta[dir]` 中记录 `{ sourceId, sessionId, dir }`）。
2. **修复空队列崩溃（修复 GI-12）**：
   - `startReview()` 中 `if (!queue.length) { showMsg(T('galleryReviewNoEntries')); return; }` 补上 `return;`！
3. **修复并发数设置不生效**：
   - `concurrencyInput.onchange` 中将夹紧后的值（`Math.max(1, Math.min(50, val))`）写回 `galleryState.reviewState.concurrency = val;`。
4. **轮询防重叠与局部更新进度条**：
   - `startNodePolling` 增加 `pollInFlight` 锁防止慢响应时并发堆积，并在 `stopPolling()` 中用 `AbortController` 取消在途状态请求；进度刷新优先局部更新进度条宽度与计数文本，仅在状态机跃迁（`running → completed/error`）时重绘完整面板。

#### 4.4 `web/playground/static-pg/gallery/gallery.js` — 完整离页清理（修复 GI-02、GI-13）
- `window.cleanupGallery()` 统一补充调用：
  - `cancelAllThumbs()`、`cancelImagePreload()`、取消 `_mainAbortCtrl`、`_excludeAbortCtrl`、`_metaAbortCtrls.image`；
  - 清理 `_markAdvanceTimer`、`_pgTimer`（并丢弃未刷新的 `_pgBuffer` 或确保不再在离页后触发 DOM 操作）；
  - `clearObjectURLs()`（此时已含 `thumbReady = false` 与 LRU 重置）。

---

### Phase 5：回归测试、真实压测与文档同步

#### 5.1 Go 后端回归测试（全部需通过 `go test -race ./...`）
1. **新增 `internal/gallery/zip_index_test.go`**：
   - 验证 `ZipIndex` O(1) 按路径与按索引读取与 `GetZipEntry` 完全等价；验证 GBK/UTF-8 混合文件名、缺失条目、超 100 MiB 截断报错；验证 `.avif` 扩展名与 MIME 映射。
2. **新增 `internal/api/gallery/image_handlers_test.go`**：
   - **`GET /api/gallery/thumb` 全量测试**：
     - 覆盖 `grantId+rel`、`sessionId+zipPath`、`sourceId+entryPath`、`assetId` 四种来源；
     - 验证真实 PNG/JPEG/TIFF 输入产出有效 JPEG 且最长边 `<= size`；
     - 验证 `.avif` 返回 `415`；验证超大尺寸头（解压炸弹）被 `ImageDimensions` 拒绝；
     - 验证第二次请求命中 `thumbCache` 与 `304 Not Modified`；验证跨 owner 访问返回 403/404；
     - 并发 30 goroutine 随机 `cancel()` 请求压测（`-race` 零竞态，且 **Windows 上测试结束立即 `os.Remove` 临时图片文件成功，无句柄锁**）。
   - **ZIP 缓存与写回测试**：
     - 验证 `GET /api/gallery/zip/{sid}/*` 返回 `Cache-Control: private, max-age=300` + `ETag`，删除条目后 ETag 变化不会命中旧缓存；
     - 验证 `POST /api/gallery/zip-writeback` 支持目录 grant + `rel` 子路径写回且原子落盘；
     - 验证 `POST /api/gallery/clear` 的 `scope: "image"` 不误删视频 `entryCache`，`scope: "video"` 不误删图片 `sessions`。
   - **扫描取消测试**：验证 `listGalleryFiles` 在已取消 `ctx` 下立即中止。
3. **补充 `internal/api/archive/register_test.go`**：
   - 验证 `getSourceEntry` 返回 `Cache-Control` / `ETag`，`zipReplace` 后 `ETag` 变更；验证 `.avif` MIME 为 `image/avif`。

#### 5.2 前端 Node 契约测试（零依赖，仿 `web/gallery-exclude.test.js`）
- **新增 `web/gallery-image.test.js`**（`node web/gallery-image.test.js` 运行），逐项锁定全部回归点：
  1. **切图竞态保护（GI-01）**：连续触发 `setActive(0)`（慢 Promise 80ms）→ `setActive(1)`（快 Promise 10ms），断言旧图晚到不覆盖 `imgEl.src` 与 `#gallery-info`，且整个切图过程不再对同一张图发起第二次 `getItemBlob`（统计 mock `getItemBlob` 调用次数 == 1）。
  2. **离页切回缩略图恢复（GI-02）**：加载缩略图后调用 `clearObjectURLs()`，断言 `item.thumbURL === null && item.thumbReady === false`；验证主图与缩略图 Blob LRU 超上限时自动 `revoke` 最旧非活跃项。
  3. **缩略图并发上限与切目录取消（GI-03）**：20 张缩略图同时进入视口，断言峰值在途并发 `<= 2`；切目录调用 `cancelAllThumbs()`，断言在途 `AbortSignal.aborted === true` 且队列清空。
  4. **首尾边界回绕（GI-04）**：第 0 张调 `goPrev()` 回到 `n - 1`；第 `n - 1` 张调 `goNext()` 回到 `0`，绝不出现 `index < 0` 或 `index >= n`。
  5. **Backend 节点删除协议（GI-05）**：构造 `kind: 'backend'` 目录项与 `zip-subdir` 项，验证 `itemsInNode`、`canNodeDiskDelete`、`deleteNodeFromDisk` 全程使用 `grantId + rel` 而非已废弃的 `path`/`rootDirPath`/`zipAbsPath`。
  6. **元数据侧栏（GI-09 / GI-13）**：分屏同时触发图片+视频侧请求互不取消；`AbortError` 不写入 `metaCache`；非 PNG 图片不发 `fetch`；backend PNG 走 `Range` 请求；不在 Gallery 页面时按 `Escape` 不被 `onMetaOverlayKeyDown` 吞掉。
  7. **Exclude 关闭零重排（GI-11）**：`exclude.config.enabled = false` 且无新命中时切目录，断言不触发冗余 `applyExcludeProjection` 全量重绘。
  8. **AI Review 三项回归（GI-12）**：
     - 两个 ZIP 包均含 `index: 0..5`，审核第 2 个包命中 `index: 2` 时仅标记第 2 个包的项，第 1 个包的 `index: 2` 保持未标记；
     - 非 ZIP 目录点击 `startReview()` 不抛异常且不锁死 `rs.active`；
     - 更改并发输入框同步更新 `rs.concurrency`。
  9. **分屏 Clear 隔离 & `showMsg` 独立定时器（GI-14 / GI-16）**：清空图片侧仅发一次 `/api/gallery/clear`（`scope: 'image'`）；左右 pane 同时 `showMsg` 各自按时隐藏。
  10. **i18n 完整性**：若新增任何 `T(...)` 文案键，验证 `web/static/i18n.js` 中 `en` 与 `cn` 同步存在且非空。

#### 5.3 真实 HTTP 性能基线压测
- 新增 `cmd/gallery-image-bench/main.go`（或与 `gallery-video-bench` 并列）：启动真实 `httptest.Server`（挂载 `compress.Compress` + `gallery.Handler` + 临时 200 张真实 PNG/JPG/TIFF 图片与含 200 张图的 ZIP）：
  - 压测 1：连续 50 次快速切图（`GET /api/gallery/file` 与 `GET /api/gallery/zip/{sid}/*`）p50/p95 延迟与重复命中 `304`/缓存速度；
  - 压测 2：同时发起 20 路 `GET /api/gallery/thumb` + 1 路主图请求，验证有界并发下主图不被饿死、缩略图体积缩小 > 90%；
  - 压测 3：30 并发随机中断取消后立即删除本地测试文件与 ZIP，验证 Windows 零句柄锁。

#### 5.4 文档同步（强制）
- 按 `AGENTS.md` 强制要求：
  - 更新 `PROJECT_MAP.md`：替换顶部单行"最后核对"摘要，登记新增文件（`internal/api/gallery/thumb_handler.go`、`internal/gallery/zip_index_test.go`、`internal/api/gallery/image_handlers_test.go`、`web/gallery-image.test.js`、`cmd/gallery-image-bench/main.go`）及对应模块描述变更；过程叙述追加至 `docs/changelog/PROJECT_MAP.md` 顶部。
  - 若 `docs/playground-architecture.md` 涉及 Gallery 路由/架构锚点，同步替换其顶部"最后核对"行并更新对应锚点与 `docs/changelog/playground-architecture.md`。

---

## 4. 最终验收标准（Definition of Done）

1. `go test -race ./internal/gallery/... ./internal/api/gallery/... ./internal/archive/... ./internal/api/archive/... ./internal/api/compress/...` 全部 PASS。
2. `go test ./...` 全部 PASS，`go build .` 编译通过，零新增外部依赖（`go.mod` / `go.sum` 无非预期变动）。
3. `node web/gallery-image.test.js`、`node web/gallery-exclude.test.js`、`node web/gallery-edit-contract.test.js`（以及若已落地的 `node web/gallery-video.test.js`）全部 PASS。
4. `go run ./cmd/gallery-image-bench` 实测通过，无错误、无竞态、Windows 临时文件可立即删除无句柄残留。
5. 对照第 2 节 **GI-01 ~ GI-16** 全部 16 项，逐项有真实代码实现与自动化测试覆盖；共享文件未破坏 `docs/gallery-video-remediation-plan.md` 中的任何已落地修复。
6. `PROJECT_MAP.md` 与 `docs/changelog/PROJECT_MAP.md` 按规范同步完成。
