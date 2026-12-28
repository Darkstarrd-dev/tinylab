# Log Reader 入口迁移、Trace 全链路修复与下拉菜单样式统一实施方案

> **状态**：已完成（2026-12-28 全量落地 LR-01..LR-16，并完成两轮独立审核 P0-1 + 3 项 P1 + 5 项 P2 整改闭环，前后端回归测试与双构建验证全部通过）
> **实测验证摘要**：
> - `go test ./...` 全量通过（含新增及审核闭环强化：`TestTraceReq_Over1MiBLineSucceeds`、`TestTraceDates_EmptyArrayAndCacheInvalidation`、`TestTraceIndex_RedactSearchSideChannelBlocked`、`TestSweepTracesOnce_DeletesEmptyIndexFile`、`TestSweepTracesOnce_MissingReqDirStillEnforcesDiskCapAndReconcile`、`TestSweepTracesOnce_ConcurrentFlushSafe`、`TestSetTraceRetention_DynamicUpdate`、`TestUTF8SafeTruncation_MediaAndCapture`、`TestRecordNoKeyFailure_PreservesOriginalModelAndReqBody`、`TestTraceSettingsValidationAndRetentionSync` [含 `ph.TraceRetention()` 闭环断言]、`TestTraceCache_GetFromDisk_RestoresKeyAndUpstreamURL`）；
> - `go build ./... && go build -tags playground ./...` 默认（nopg）与 Playground 双构建标签均编译通过；
> - `node web/monitor-trace-audit.test.js`（13 项全绿，含入口迁移守卫、Log Reader 状态机、收紧后的 `.js`+`.html` 原生 `<select>` 静态守卫、P0-1 自定义下拉全局符号唯一定义守卫、P1-1 双引号选项点击安全、P1-2 Clear Trace 内存重置与同日刷新、P1-3 裁剪祖先边界向上展开守卫、P2-1 异步竞态防线）、`node web/jethub.test.js`、`node web/gallery-image.test.js`、`node web/editor-v2-diff.test.js`、`node web/pg-image-inspire.test.js`、`node web/local-engine.test.js`、`node web/ui-bridge.test.js` 全部通过。
> **目标**：
> 1. 将 **Log Reader** 的入口从 **Utility** 菜单彻底移除，移至 **Settings 页面左侧 Request Tracing 弹窗中 `Reset to Defaults` 按钮左侧**，保持其余交互/生命周期行为与之前一致，并解除其对 Playground 构建的样式与路由依赖（`index.html` 与 `index-nopg.html` 双构建均可用）。
> 2. 彻底修复 **Log Reader** 与 **Trace 全链路**（写入、缓冲、媒体/凭据脱敏、截断信封、后台清理、读取 API、设置热更新、Harness 磁盘兜底）中的功能 Bug、并发竞态与性能瓶颈，并补齐 Log Reader 关键体验优化。
> 3. 统一修复 **Requests 列表下拉菜单** 及 **全站其余 15 处** 未使用项目自定义下拉组件（`renderCustomSelectHtml`）的原生 `<select>` 样式不一致问题。
>
> **关联约束**：遵守根目录 `AGENTS.md` 与 `PROJECT_MAP.md` 同步规则——零新增外部依赖、无前端框架、不新增独立前端 JS 文件（免改 `internal/feature/feature.go` 脚本清单）；保持既有测试合法契约；完成后必须同步更新 `PROJECT_MAP.md` 及受影响的架构文档与 changelog，并跑通全部 Go / JS 回归测试。

---

## 1. 硬约束与协同边界（执行前必读）

1. **入口与行为边界（用户硬要求）**：
   - Utility 菜单（`index.html`、`index-nopg.html`、`app-router.js`）中**不再出现** `Log Reader` 入口，不再计入 `UTILITY_TOOLS`。
   - Settings → 左侧 **Request Tracing** 弹窗（`openTraceModal()`）底部按钮行顺序必须为：
     `[Log Reader]  [Reset to Defaults]  [Clear Trace Data]`（即 `Log Reader` 位于 `Reset to Defaults` 按钮左侧）。
   - 点击 `Log Reader` 按钮后：关闭弹窗并导航进入 Log Reader 视图（`navigateTo('logReader')`），三栏满高布局、切页挂起恢复（`suspendEditorLogs`）、切回保留/刷新体验与之前一致，且不再要求 `window.__hasPlayground === true`。
2. **双 HTML 同步**：
   - 修改 `web/static/index.html` 时必须同步修改 `web/static/index-nopg.html`（移除 `#utility-menu` 内的 `logReader` 按钮；保证 Log Reader CSS 不依赖 `playground.css`）。
3. **Harness / UI Bridge 一致性**：
   - `internal/harness/ui_control.go` 的 `uiPageSpecs` 与 `web/static/app-ui-bridge.js` 必须同步调整 `logReader` 归属（从 `utility` 的 subPages 移除，归入 `endpoint` 的 `logReader` subPage，并在 `app-ui-bridge.js` 支持 `endpoint/logReader` 跳转至 `navigateTo('logReader')`）。
   - Harness 安全红线（无论本地 `trace.redactSensitive` 开关状态，Harness 侧始终强制脱敏）不得削弱。
4. **Windows 文件锁安全**：
   - Trace 后台清扫（`SweepTracesOnce`）的 `purgeIndexLines` 重写 `index-*.jsonl` 时，必须与 `bufferedTraceWriter` 写盘互斥，避免 Windows 上 `os.Rename` 覆盖打开中的句柄触发 `Access is denied`。
5. **自定义下拉组件兼容性**：
   - 替换原生 `<select>` 为 `renderCustomSelectHtml` 后，**底层隐藏 `<select id="...">` 的 ID、value 读取、`change` 事件契约必须完全保留**，不得破坏现有通过 `document.getElementById(...).value` 或 `addEventListener('change', ...)` 读取/监听的代码与测试。

---

## 2. 问题与需求追踪矩阵（全量 21 项）

| ID | 优先级 | 类别 | 模块 / 关键位置 | 问题或需求描述 |
|---|---|---|---|---|
| **LR-01** | **P0** | 入口迁移 & 样式归属 | `settings_trace.js:51-89`、`app-router.js:12,39,173,264,324,367,381`、`index.html:77`、`index-nopg.html:77`、`playground.css:2108-2163`、`style-editor.css`、`app-ui-bridge.js:83`、`ui_control.go:73`、`shortcut-hints.js:425` | 将 Log Reader 入口从 Utility 移至 Settings → Request Tracing 弹窗 `Reset to Defaults` 左侧；将 Log Reader CSS 从 `playground.css` 迁至 `web/static/style-editor.css`，移除 `requiresPlayground: true` 限制使无 Playground 构建也完整可用 |
| **LR-02** | **P0** | Log Reader 前端 | `editor-logs.js:102-119,224-252,374-426,516-526` | 无限滚动缺少 loading 锁导致重复递增 `logsOffset` 跳页；分页加载时清空 `listEl.innerHTML` 销毁已渲染行并跳回顶部；dates/index/detail 共用单个 `logsAbort` 互相打断且 `logsOffset` 不回滚；`searchDebounce` 未在 suspend/cleanup 时清除 |
| **LR-03** | **P0** | Trace 后端读盘 | `internal/api/trace/register.go:49-50,226-229,297`、`internal/proxy/media_redact.go:29` | `api/trace` 的 `maxTraceLineBytes = 1 MiB` 与写入侧单 body 上限 `1 MiB` 冲突：JSON 转义膨胀+头部字段导致单行超 1 MiB，触发 `bufio.ErrTooLong` 返回 HTTP 500；`getDates` 循环未检查 `scanner.Err()`；空目录有文件数为 0 时返回 `dates: null` 而非 `[]` |
| **LR-04** | **P0** | Trace 后台清理热更新 | `internal/app/app.go:461`、`internal/proxy/request_log.go:491-510`、`internal/api/settings/register.go:370-386,786-795` | `SweepTraces` 启动时按值固化 `RetainDays`/`MaxDiskMB`，运行时修改设置或 `/api/reload` 不生效；启动时 `TracesDir==""` 直接退出导致后续热配 `LogDir` 永不清理；`PATCH /api/settings` 缺下界校验（传 `retainDays<=0` 会全量误删） |
| **LR-05** | **P0** | Trace 清理并发与幽灵文件 | `internal/proxy/request_log.go:564-568,634-650`、`internal/proxy/trace_writer.go:79-83` | `SweepTracesOnce` 的 `purgeIndexLines` 未与 `bufferedTraceWriter.ioMu` 互斥且未先 `FlushTraces()`（Windows rename 竞态丢写/静默失败）；`index-*.jsonl` 过滤成 0 字节后未删除，残留 `0` 条空日期项；`req/` 不存在时直接 `return` 跳过 `MaxDiskMB` 与 reconcile |
| **LR-06** | **P1** | 截断信封语义 | `internal/proxy/recorder.go:363-370`、`web/static/info_common.js:68-80`、`editor-logs.js:53-68`、`web/monitor-trace-audit.test.js` | 后端 `truncatedBytes = total - len(head)` 为丢弃字节数，前端误当成已显示字节数展示 `showing <dropped> / <total>`；应按 `shown = total - truncatedBytes`（或显式 `keptBytes`）修正并同步更新回归测试 |
| **LR-07** | **P1** | Harness 磁盘兜底 | `internal/harness/trace_store.go:876-893` | `GetFromDisk` 用 `json:"keyID"` 反序列化磁盘 attempt 行，但 `request_log.go` 写入字段为 `json:"key"`，导致磁盘兜底永远丢 `KeyID`；同时漏读 `upstreamURLBase` |
| **LR-08** | **P1** | Trace 脱敏与安全 | `internal/api/trace/register.go:456-485`、`internal/proxy/media_redact.go:433-441`、`internal/proxy/recorder.go:19-57,266-268,339` | `api/trace` 在脱敏前执行 `q` 过滤存在历史未脱敏日志搜索侧信道；`media_redact.go`/`recorder.go` 按字节截断可能腰斩 UTF-8 多字节字符；手写 `bytesContains`/`bytesIndex` 与冗余 `maskBase64Images` 清理；`recordNoKeyFailure` 透传 `reqBody` 与 `originalModel` |
| **LR-09** | **P1** | Trace 状态与性能 | `internal/proxy/request_log.go:317-332`、`internal/api/trace/register.go:264-296,820-870` | `attemptCounter` 为包级 `sync.Map` 且非原子自增、高 retainDays 下长期不回收；`getDates` 每次全量扫描反序列化所有天 JSONL 缺按文件元信息缓存；`ClearTraces` 需与 writer 互斥并记录移除失败告警 |
| **LR-10** | **P1** | Log Reader 前端 Bug | `editor-logs.js:24-30,271-339,646-688`、`web/static/i18n.js:3188-3189` | `attempt.respStatus === 0 && !attempt.error && attempt.status === 'error'` 误判为成功且状态徽标为空；`logsFormatTs` 未防 `Invalid Date`；清空 Trace 或日期被清理后 `logsRestoreView` 状态残留且切回不刷新；中文 `logProvenance` 与 `logSource` 同译 `'来源'`；`keyInfo` 改纯 DOM API 构造 |
| **LR-11** | **P2** | Log Reader 交互体验优化 | `editor-logs.js`、`style-editor.css`、`i18n.js` | 首次进入自动选中最新日期；日期/请求栏增加 Refresh 刷新按钮；详情区 Request 区块可折叠 + Request/Response 增加 Copy 按钮；展示 `reasoningTokens`/`contentTokens`、日期文件大小（启用 `logsFormatBytes`）、索引行 HTTP 状态码、`data.truncated` 截断提示、键盘 `↑`/`↓` 切换请求 |
| **LR-12** | **P0** | 自定义下拉基础设施 | `web/static/app.js:407-545`、`web/static/style-download.css`、`web/static/style.css` | 新增 `syncCustomSelect(selectOrId)` 供外部改 `.value` 时同步自定义下拉显示文案与 `.selected` 状态；新增 `.custom-select-compact` 紧凑样式变体（26–28px 高度）及防裁切菜单定位规则 |
| **LR-13** | **P0** | Requests 列表下拉（重点） | `editor-logs.js:163-177` (`#log-filter-status`)、`monitor_recent.js:114` (`#recent-page-size`) | 将 Log Reader 请求状态筛选下拉与 Monitor Recent Requests 每页条数下拉迁移至 `renderCustomSelectHtml` 紧凑变体，确保展开菜单不被 `.log-reader-middle` / `.recent-requests-card` 的 `overflow:hidden` 裁切 |
| **LR-14** | **P1** | Settings 原生下拉（3 处） | `settings_modal.js:213` (`#settings-assistant-adv-shell`)、`jethub.js:1325` (`#free-hub-apikey-region`)、`local-engine.js:231` (`#le-hc-type`) | 统一迁移至 `renderCustomSelectHtml` |
| **LR-15** | **P1** | Utility 原生下拉（7 处） | `editor_textreview_step1.js:116` (`#tr-s1-encoding`)、`editor-v2-diff.js:486,496` (`#ed2-diff-select-left`/`right`)、`editor-v2-extras.js:384` (`#ed2-ai-tpl-select`)、`story-m2.js:594,798` (`#sm-card-type`/`#sm-batch-type`)、`story-rolechat.js:520` (`#sm-part-select-card`) | 统一迁移至 `renderCustomSelectHtml`（含 `story-rolechat.js` 动态填充选项后的同步构建） |
| **LR-16** | **P1** | Gallery & Playground 原生下拉（5 处） | `gallery-review.js:99,150` (`#gallery-review-preset-select`/`#gallery-review-strategy`)、`pg-image-inspire.js:108,110` (`#pg-inspire-model`/`#pg-inspire-format`)、`pg-setup.js:634` (`#pg-setup-mode`) | 统一迁移至 `renderCustomSelectHtml` / `pgRenderCustomSelect` |

> **说明**：矩阵中 `LR-12`–`LR-16` 覆盖全站全部 **17 处真实渲染的原生 `<select>`**。已优先调用 `renderCustomSelectHtml`/`pgRenderCustomSelect`、仅保留原生 `<select>` 作为降级 fallback 的文件（`assistant-demo.js`、`music.js`、`settings_assistant.js`、`editor_textreview_step2.js`、`gallery-edit.js`、`gallery-edit-batch.js`、`pg-comfyui.js`、`pg-image-batch.js`）无需改动。

---

## 3. 分阶段详细实施方案

### Phase 1：Trace 后端全链路修复与稳态强化（`LR-03`, `LR-04`, `LR-05`, `LR-07`, `LR-08`, `LR-09`）

#### 1.1 `internal/proxy/trace_writer.go` & `internal/proxy/request_log.go`
1. **Writer 级写盘串行钩子（解决 LR-05、LR-09 并发竞态）**：
   - 在 `bufferedTraceWriter` 新增 `WithExclusiveIO(fn func())`：先停止定时器并把 `pending` 全部落盘（同 `Flush()`），再在**持续持有 `ioMu`** 期间执行 `fn()`。
   - `SweepTracesOnce` 在删除与 `purgeIndexLines` 阶段（或 `purgeIndexLines` 重写 `index-*.jsonl` 前后）经 `h.traceBuf().WithExclusiveIO(...)` 串行化，确保不会与后台 `flush()` 同时写/rename 同一个 `index-*.jsonl` 文件；重写失败时打 `h.logger.Warn(...)` 而非静默丢弃。
   - `ClearTraces`（`internal/api/trace/register.go`）同样通过 `ProxyHandler.WithExclusiveTraceIO(fn)` 在持 `ioMu` + 已 Flush 状态下删除 `index-*.jsonl` 和 `req/*` 并清理计数器，对非 `os.ErrNotExist` 的 `os.Remove` 错误记录 `Warn`。
2. **修复 `SweepTracesOnce` 逻辑缺陷（LR-05）**：
   - `req/` 目录不存在（`os.IsNotExist(err)`）时**不要 `return`**，继续执行 `MaxDiskMB` 检查（覆盖顶层 `index-*.jsonl`）与 `purgeIndexLines`。
   - `purgeIndexLines` 中：如果过滤后 `len(bytes.TrimSpace(kept)) == 0`，直接 `os.Remove(path)` 删除空的 `index-*.jsonl`，不再写回 0 字节文件留下空日期项。
   - 修正 `totalSize` 统计：年龄删除已成功移除的 `index` 文件不计入待清理的 `totalSize`。
3. **动态保留策略（LR-04）**：
   - 在 `proxy.Handler` 上新增线程安全的 `traceRetentionProvider func() (retainDays, maxDiskMB int)`（或 `SetTraceRetention(retainDays, maxDiskMB int)` 配合原子/互斥字段）。
   - `SweepTraces(ctx, ...)`：
     - 启动时不因 `h.TracesDir() == ""` 直接退出，而是在每次 tick（含首次）检查 `h.TracesDir() != ""` 后才调用 `SweepTracesOnce`。
     - 每次调用动态读取最新的 `(retainDays, maxDiskMB)`（`retainDays <= 0` 兜底默认 `2`，防止误删）。
   - `internal/app/app.go` 装配时通过 `SetTraceRetention(cfg.Trace.RetainDays, cfg.Trace.MaxDiskMB)` 注入初值；`internal/api/settings/register.go::convergeRuntime` 同步推送最新 `cfg.Trace.RetainDays` 与 `cfg.Trace.MaxDiskMB`（同时覆盖 `PATCH /api/settings` 与 `POST /api/reload`）。
4. **`attemptCounter` 实例级与原子化（LR-09）**：
   - 将包级 `var attemptCounter sync.Map` 改为 `Handler` 实例字段（`attemptCounters sync.Map` 或 `attemptMu sync.Mutex` + `map[string]*atomic.Int64`），使用 `atomic.Int64.Add(1)` 消除 Load-Modify-Store 竞态。
   - 增加简单容量护栏（例如超过 10000 个 key 时按时间或 FIFO 清理陈旧计数，避免高 `retainDays` 或关闭 trace 后内存泄漏）。

#### 1.2 `internal/proxy/media_redact.go` & `internal/proxy/recorder.go`（LR-06, LR-08）
1. **UTF-8 安全截断**：
   - 新增辅助函数 `truncateUTF8Prefix(b []byte, max int) []byte`：若 `len(b) <= max` 原样返回；否则从 `max` 向前最多回退 3 字节，确保不切断 UTF-8 多字节字符（`!utf8.RuneStart(b[cut])` 时递减）。
   - 在 `media_redact.go::truncateTracePayload` 与 `recorder.go::captureBody` 均调用 `truncateUTF8Prefix`。
2. **清理 `recorder.go` 冗余逻辑**：
   - 用标准库 `bytes.Contains`/`bytes.Index` 替换手写 `bytesContains`/`bytesIndex`。
   - `recordUsage` 已先调用 `RedactBodyForTrace`，`captureBody` 中不再对已被净化体做无谓的正则重复扫描（保留对直接调用 `captureBody` 的兼容测试）。
3. **`marshalTruncatedBody` 信封字段明确化（LR-06）**：
   - 保持现有字段 `raw`、`truncated: true`、`truncatedBytes: total - int64(len(head))`、`totalBytes: total` 向后兼容，同时可新增 `keptBytes: int64(len(head))` 便于消费方零歧义展示。
4. **`recordNoKeyFailure` 信息补全（LR-08）**：
   - 给 `recordNoKeyFailure` 增加可选/显式参数传入 `originalModel` 与净化后的 `reqBody`（检查全部调用点 `forward_retry.go` 等），落盘到 `writeRequestLogNoKey` 时不再丢弃原始请求体和模型别名。

#### 1.3 `internal/api/settings/register.go`（LR-04）
- 在 `PATCH /api/settings` 解析 `updates.Trace` 时增加服务端校验：
  - `RetainDays != nil`：若 `< 1 || > 365`，返回 `400 Bad Request`（清晰错误信息）。
  - `MaxDiskMB != nil`：若 `< 0` 或 `(> 0 && < 50)`，返回 `400 Bad Request`（允许 `0` 或 `>= 50`，或与弹窗对齐要求 `>= 50`；以现有单元测试兼容为准，确认 `config_test.go`/`register_test.go` 是否允许 `0`）。
- 在 `convergeRuntime(cfg)` 中同步调用 `h.d.ProxyHandler.SetTraceRetention(cfg.Trace.RetainDays, cfg.Trace.MaxDiskMB)`。

#### 1.4 `internal/api/trace/register.go`（LR-03, LR-08, LR-09）
1. **放宽行扫描上限（LR-03）**：
   - 将 `maxTraceLineBytes` 从 `1 << 20` 提升为 `8 << 20`（8 MiB，与 `request_log.go` 和 `harness/trace_store.go` 对齐）。
   - `getDates` 读每个 `index-*.jsonl` 时检查 `scanner.Err()`，出错记录 `Warn`（不静默吞错）；`dates` 初始化为 `make([]dateInfo, 0)` 确保空结果序列化为 `{"dates":[]}` 而非 `null`。
2. **`getDates` 文件元信息缓存（LR-09）**：
   - 在 `trace.Handler` 上增加受 `sync.Mutex` 保护的轻量缓存 `dateStatCache map[string]cachedDateInfo`（key 为 `filepath`，记录 `size`、`modTimeUnixNano`、`count`、`lineCount`）。命中且文件 `size` 与 `modTime` 未变化时直接复用计数，避免每次打开 Log Reader 全量反序列化多日大文件。`ClearTraces()` 时顺带清空该缓存。
3. **修复脱敏前 `q` 搜索侧信道（LR-08）**：
   - 在 `collectDedupIndexLineNos`、`countIndexMatches`、`collectIndexPage` 中，若 `redact == true`，在对 `record` 执行 `matchIndexFilters` 之前先对参与匹配的文本字段（`error`、`provenance`、`model`、`provider`）做 `maskTraceValue`（或 `normalizeTraceRecord`），确保用户无法用 `q` 搜索命中已被脱敏的敏感凭据。
   - 对 `status` 参数做轻量校验（非空且非 `success`/`error` 时返回 `400` 或按现有单测兼容处理，**先核对 `internal/api/trace/register_test.go` 确认是否测试了任意 status 返回空列表**）。

#### 1.5 `internal/harness/trace_store.go`（LR-07）
- 在 `GetFromDisk` 的 `probe` 结构体中：
  - 新增 `Key string json:"key"` 与 `UpstreamURLBase string json:"upstreamURLBase"`，保留 `KeyID string json:"keyID"` 兼容；
  - 赋值时 `keyID := probe.Key; if keyID == "" { keyID = probe.KeyID }`，`upstreamURL := probe.UpstreamURL; if upstreamURL == "" { upstreamURL = probe.UpstreamURLBase }`。
  - 在 `internal/harness/observability_test.go`（或新建对应单测）补一条真实 `writeRequestLog` 落盘 → `GetFromDisk` 还原断言 `KeyID != ""` 与 `UpstreamURL != ""` 的回归测试。

---

### Phase 2：Log Reader 入口迁移与样式独立（`LR-01`）

#### 2.1 移除 Utility 中的 Log Reader 入口
1. **`web/static/index.html` & `web/static/index-nopg.html`**：
   - 从 `#utility-menu` 删除 `<button type="button" role="menuitem" data-utility-tool="logReader">Log Reader</button>`。
2. **`web/static/app-router.js`**：
   - 从 `UTILITY_TOOLS` 移除 `{ id: 'logReader', labelKey: 'logReader', requiresPlayground: true }`。
   - 从 `utilityHasTool`、`utilityToolLifecycle`、`renderUtility` 移除 `logReader` 分支。
   - 在 `navigateTo(page)` 中保留独立直达路由 `logReader`：
     - 离开 `logReader` 时（`previousPage === 'logReader' && page !== 'logReader'`）：调用 `if (typeof window.suspendEditorLogs === 'function') window.suspendEditorLogs();`。
     - 顶部导航高亮：`el.dataset.page === 'endpoint'` 在 `page === 'logReader'` 时高亮（因为 Log Reader 从 Settings → Request Tracing 进入），且不改动 `utilityActiveTool` 和 Utility 导航文案。
     - `switch (page)`：`case 'logReader': return typeof renderLogReader === 'function' ? renderLogReader(container) : (container.innerHTML = emptyState('Log Reader unavailable'));`。
     - `isFullHeight` 保持包含 `page === 'logReader'`，且为 `page === 'logReader'` 明确设置 `container.style.height = '100%'`。
     - 清理逻辑：`if (page !== 'editor' && page !== 'review' && typeof cleanupEditor === 'function')` 正常清理 Editor（不再把 `logReader` 绑定在 `cleanupEditor` 豁免里）。
3. **Settings → Request Tracing 弹窗新增入口（`web/static/settings/settings_trace.js`）**：
   - 在 `openTraceModal()` 的底部操作按钮容器内、`Reset to Defaults` 按钮左侧添加：
     ```html
     <button type="button" class="btn btn-ghost btn-sm" id="trace-open-log-reader" onclick="openLogReaderFromTraceModal()">
       ' + escapeHtml(t('logReader')) + '
     </button>
     ```
   - 按钮顺序确认为：`Log Reader` → `Reset to Defaults` → `Clear Trace Data`。
   - 实现 `openLogReaderFromTraceModal()`：
     ```js
     function openLogReaderFromTraceModal() {
       closeModalOverlay();
       if (typeof navigateTo === 'function') {
         navigateTo('logReader');
       }
     }
     ```
4. **UI Bridge / Harness / Shortcut Hints 对齐**：
   - `internal/harness/ui_control.go`：`uiPageSpecs` 中将 `"logReader"` 从 `utility.SubPages` 移至 `endpoint.SubPages`（`[]string{"overview", "freehub", "logReader"}`）。
   - `web/static/app-ui-bridge.js`：从 `UTILITY_SUBPAGES` 移除 `'logReader'`；在 `executeNavigate` 的 `case 'endpoint':` 中增加 `if (subPage === 'logReader') { win.navigateTo('logReader'); break; }`；在状态上报中识别 `currentPage === 'logReader'` 上报为 `{ page: 'endpoint', subPage: 'logReader' }`。
   - `web/static/shortcut-hints.js`：第 425 行 `logReader` 上下文从 `'shCtxUtility'` 调整为 `'shCtxSettings'`（或对应 Settings 上下文 key，实施时先核对 `shortcut-hints.js` 内已有 key）。
   - 检查并更新 `internal/harness/` 下与 `uiPageSpecs` 相关的测试。

#### 2.2 迁移 Log Reader CSS，解除 Playground 依赖
- 将 `web/playground/static-pg/playground.css` 第 `2108-2163` 行全部 Log Reader 样式（`.log-reader-*`、`.log-filter-*`、`.log-date-*`、`.log-index-*`、`.log-detail-*`、`.attempt-*`）完整迁出到 `web/static/style-editor.css`（该文件已被 `web/static/style-utility.css` 导入，并由 `style.css` 全量引入，保证 `index.html` 与 `index-nopg.html` 双构建均生效）。
- 删除 `playground.css` 中对应的重复样式段（清理未使用的 `.log-mode-switch`/`.log-mode-btn` 前先全局 `rg` 确认零引用）。

---

### Phase 3：Log Reader 前端缺陷修复与交互体验升级（`LR-02`, `LR-06`, `LR-10`, `LR-11`）

#### 3.1 修复核心 Bug（`web/static/utility/editor/editor-logs.js`）
1. **三路独立 `AbortController` + 分页并发锁（LR-02）**：
   - 将单一 `logsAbort` 拆为 `logsDatesAbort`、`logsIndexAbort`、`logsReqAbort`，提供 `logsAbortAll()` 在 `suspendEditorLogs`/`cleanupEditorLogs` 时统一中止。
   - 新增模块级 `logsSearchTimer` 与 `logsLoadingIndex` 布尔锁：
     - `suspendEditorLogs()` 与 `cleanupEditorLogs()` 必须 `clearTimeout(logsSearchTimer)` 并重置 `logsLoadingIndex = false`。
     - 滚动到底部监听与 `Load more` 点击均先判 `if (logsLoadingIndex || logsAllLines.length >= logsTotal) return;`。
     - 请求期间将 `loadMoreBtn.disabled = true` 并显示加载文案；只有请求成功落库后再推进 `logsOffset`（或记录 `nextOffset`，失败/中止时不污染已成功加载的偏移量）。
     - **分页增量追加**：`offset === 0` 时清空重建 `midList`；`offset > 0` 时仅 `append` 新拉回的 `lines` 行，**禁止重写 `midList.innerHTML`**，保持滚动条位置稳定。
2. **截断信封文案修正（LR-06）**：
   - 在 [info_common.js](file:///C:/myrepo/tinylab/web/static/info_common.js#L68-L80) 和 [editor-logs.js](file:///C:/myrepo/tinylab/web/static/utility/editor/editor-logs.js#L53-L68) 中统一计算已展示字节数：
     ```js
     var total = Number(body.totalBytes) || 0;
     var kept = typeof body.keptBytes === 'number'
       ? body.keptBytes
       : (total > 0 && typeof body.truncatedBytes === 'number' && body.truncatedBytes <= total
           ? (total - body.truncatedBytes)
           : body.raw.length);
     if (!total) total = kept;
     ```
   - 同步更新 `web/monitor-trace-audit.test.js` 中对截断信封的断言（用正确语义验证 `totalBytes: 2048, truncatedBytes: 1984 → showing 64 / 2048`）。
3. **状态恢复与清空一致性（LR-10）**：
   - `logsLoadDates` 拿到空 `dates` 时，重置 `logsDate = null; logsAllLines = []; logsTotal = 0; logsOffset = 0; logsSelectedReq = null;` 并清空中间与右侧面板。
   - 拿到非空 `dates` 后：若原 `logsDate` 不在新列表中，自动回退选中 `dates[0].date` 并清旧详情；若原 `logsDate` 仍在列表中且切页返回，触发刷新当前索引（或提供显式刷新按钮同时保持已选中请求高亮）。
   - 首次进入且 `logsDate === null` 时，自动选中最新日期 `dates[0].date` 并加载列表。
4. **Attempt 卡片与时间格式化修复（LR-10）**：
   - `logsFormatTs` 增加 `if (isNaN(d.getTime())) return String(ts);`。
   - Attempt 错误态统一判定：`var isErr = attempt.status === 'error' || !!attempt.error || !attempt.respStatus || attempt.respStatus >= 400;`；当 `respStatus === 0` 且无 `error` 时显示 `attempt.status || t('logError')`，不渲染空徽标。
   - `attempt-meta` 改用纯 DOM 节点构造，避免 `innerHTML +=` 拼接。
5. **中文 i18n 重名修正（`web/static/i18n.js`）**：
   - 区分中文 `logProvenance`（如 `'追踪来源'`）与 `logSource`（如 `'调用方'`），并补充本阶段新增 UI 所需的双语 key（如 `logRefresh`、`logCopy`、`logCopied`、`logReasoningTokens`、`logContentTokens`、`logTruncatedWarning`）。

#### 3.2 交互体验优化（LR-11）
1. **日期栏与请求栏标题右侧增加 Refresh 刷新按钮**：
   - 左侧 Dates 标题栏右侧放刷新按钮，点击重新拉取 `/traces/dates` 及当前选中日期索引。
   - 日期项右侧除条数外，通过已有的 `logsFormatBytes(d.sizeBytes)` 展示文件大小（或作为 `title`/副标签）。
2. **请求列表行增强**：
   - 在行内展示 HTTP 状态码（如 `200`/`429`/`502`）；支持点击行后按键盘 `ArrowUp`/`ArrowDown` 切换上一条/下一条请求（焦点不在输入框时生效，需在 `suspendEditorLogs`/`cleanupEditorLogs` 移除监听防泄漏）。
3. **详情区增强**：
   - 元数据网格补充 `reasoningTokens`（`-1` 显示 `'enc'`）与 `contentTokens`。
   - 消费后端返回的 `data.truncated === true`（详情行/字节超限），在详情顶部渲染醒目提示条。
   - Request 区块支持 `<details open>` 折叠（含 Copy 按钮），Attempt 卡片的 Response 区域也增加 Copy 按钮（调用 `navigator.clipboard.writeText` + 成功反馈）。

---

### Phase 4：全站下拉菜单样式统一整改（`LR-12` – `LR-16`）

#### 4.1 自定义下拉基础设施升级（`LR-12`）
1. **`web/static/app.js`**：
   - 新增全局助手 `window.syncCustomSelect = function(selectOrId)`：根据隐藏 `<select>` 当前的 `value` 和 `<option>` 文本，同步更新其所在 `.custom-select-wrapper` 内的 `.custom-select-label` 与 `.custom-select-option.selected` 类，并在选项集合变化时支持可选 `rebuildCustomSelectOptions(wrapperId, selectId, options, selectedValue, onChangeHandler)`。
   - 优化 `toggleCustomSelect`：支持按视口空间自动向上展开（防止页面底部下拉被裁切），且按 `Escape` 可关闭已打开的自定义下拉菜单。
2. **CSS 紧凑变体与防裁切规则（`web/static/style.css` / `style-editor.css` / `style-monitor.css`）**：
   - 定义 `.custom-select-wrapper.custom-select-compact`：触发器高度 `26px`–`28px`、字号 `var(--font-badge)`、紧凑左右内边距、`menu` `left: 0; right: auto; min-width: 100%; z-index: 1200;`。
   - 解决父容器裁切问题：
     - `.log-reader-middle` / `.log-reader-filter`：为 `.log-reader-filter` 设 `position: relative; z-index: 20; overflow: visible;`，确保筛选下拉菜单展开浮于 `.log-reader-list` 之上不被裁剪。
     - `.recent-requests-card`：确认卡片头 `.card-title` 与 `.recent-pager` 区域 `overflow: visible`，菜单 `right: 0; left: auto;` 防右侧超出视口。

#### 4.2 逐项替换 17 处原生 `<select>`（`LR-13` – `LR-16`）

| 批次 | 文件 | 控件 ID | 改造要点 |
|---|---|---|---|
| **LR-13** | `web/static/utility/editor/editor-logs.js` | `#log-filter-status` | 用 `renderCustomSelectHtml('log-filter-status-wrap', 'log-filter-status', statusOpts, logsFilterStatus, ...)` + `custom-select-compact`；`logsSelectDate` 和 `logsRestoreView` 重置/回填值后调 `syncCustomSelect('log-filter-status')` |
| **LR-13** | `web/static/monitor/monitor_recent.js` | `#recent-page-size` | 用 `renderCustomSelectHtml('recent-page-size-wrap', 'recent-page-size', opts, String(recentPageSize), 'recentSetPageSize(this)', 'width:68px')` + `custom-select-compact`；`updateRecentPagerState` 改值后调 `syncCustomSelect('recent-page-size')` |
| **LR-14** | `web/static/settings/settings_modal.js` | `#settings-assistant-adv-shell` | 在 `.form-group` 中改用 `renderCustomSelectHtml('settings-assistant-adv-shell-wrap', 'settings-assistant-adv-shell', ...)` |
| **LR-14** | `web/static/jethub.js` | `#free-hub-apikey-region` | 改用 `renderCustomSelectHtml('free-hub-apikey-region-wrap', 'free-hub-apikey-region', ...)`，与同文件其余弹窗一致 |
| **LR-14** | `web/static/local-engine.js` | `#le-hc-type` | 在 `.form-group` 中改用 `renderCustomSelectHtml('le-hc-type-wrap', 'le-hc-type', ...)` |
| **LR-15** | `web/static/utility/editor/editor_textreview_step1.js` | `#tr-s1-encoding` | 改用 `renderCustomSelectHtml('tr-s1-encoding-wrap', 'tr-s1-encoding', ...)` + 紧凑样式，与 Step 2 保持一致 |
| **LR-15** | `web/static/utility/editor-v2/editor-v2-diff.js` | `#ed2-diff-select-left`、`#ed2-diff-select-right` | 弹窗内两处均改用 `renderCustomSelectHtml`，确保隐藏 `<select>` 的 `change` 监听正常触发自定义文本框显示/隐藏 |
| **LR-15** | `web/static/utility/editor-v2/editor-v2-extras.js` | `#ed2-ai-tpl-select` | 改用 `renderCustomSelectHtml`（`flex:1;min-width:0`） |
| **LR-15** | `web/static/utility/story/story-m2.js` | `#sm-card-type`、`#sm-batch-type` | 均改用 `renderCustomSelectHtml`，匹配 `storymaker.css` 中已有的 `.modal .sm-field .custom-select-wrapper` 规则 |
| **LR-15** | `web/static/utility/story/story-rolechat.js` | `#sm-part-select-card` | 动态加载候选卡片数组后直接调用 `renderCustomSelectHtml` 渲染，保留 `#sm-part-select-card` 取值 |
| **LR-16** | `web/playground/static-pg/gallery/gallery-review.js` | `#gallery-review-preset-select`、`#gallery-review-strategy` | 改用 `renderCustomSelectHtml` + 紧凑变体；动态增删预设后重渲染并同步策略面板显示逻辑（`head-tail` 展开/收起） |
| **LR-16** | `web/playground/static-pg/playground/pg-image-inspire.js` | `#pg-inspire-model`、`#pg-inspire-format` | 改用 `renderCustomSelectHtml` / `pgRenderCustomSelect`，菜单需支持滚动（模型多时 `max-height: 260px; overflow-y: auto`） |
| **LR-16** | `web/playground/static-pg/playground/pg-setup.js` | `#pg-setup-mode` | 改用 `renderCustomSelectHtml` / `pgRenderCustomSelect` |

---

### Phase 5：回归测试、反向验证与文档同步

#### 5.1 后端 Go 测试（新增 + 回归）
1. `internal/api/trace/register_test.go` & `redact_dedup_test.go`：
   - 新增：单行超过 1 MiB（例如 1.5 MiB）的 `req/<id>.jsonl` 可被 `GET /api/traces/req/{reqID}` 正常 200 读取（修复前必 500）。
   - 新增：`getDates` 在空 traces 目录返回 `[]` 而非 `null`；文件变更后缓存失效返回新计数。
   - 新增：`redactSensitive=true` 时，用原敏感 key 子串做 `q` 搜索无法命中历史未脱敏记录（侧信道回归）。
2. `internal/proxy/request_log_sweep_test.go` & `request_log_test.go`：
   - 新增：`SweepTracesOnce` 过滤清零 `index-*.jsonl` 后删除空文件；`req/` 目录缺失时仍执行 `MaxDiskMB`；与并发 `enqueue`/`flush` 交替执行不丢行不出错。
   - 新增：`SetTraceRetention` 动态变更后 `SweepTraces` 按新参数生效。
   - 新增：多字节中文 UTF-8 字符串经 `truncateTracePayload` 和 `captureBody` 截断后 `utf8.Valid(...) == true`。
   - 新增：`recordNoKeyFailure` 写入 trace 保留 `originalModel` 与净化后的 `reqBody`。
3. `internal/api/settings/register_test.go`：
   - 新增：`PATCH /api/settings` 传 `retainDays: 0` / `-1` 返回 `400`；合法修改同步更新 `ProxyHandler` 保留策略。
4. `internal/harness/observability_test.go`（或对应测试）：
   - 新增：真实 `writeRequestLog` 落盘 → `TraceCache.GetFromDisk` 还原出非空 `KeyID` 与 `UpstreamURL`。
5. 执行全量 Go 测试：`go test ./...`。

#### 5.2 前端 JS 测试（新增 + 回归）
1. 更新 `web/monitor-trace-audit.test.js`：
   - 修正截断信封断言（`showing 64 / 2048` 对应 `totalBytes: 2048, truncatedBytes: 1984`）。
   - 新增 Log Reader 入口迁移守卫：
     - `index.html` 与 `index-nopg.html` 的 `#utility-menu` 不含 `data-utility-tool="logReader"`；
     - `app-router.js` 的 `UTILITY_TOOLS` 不含 `logReader`，但 `navigateTo('logReader')` 正常调用 `renderLogReader` 且离开时调用 `suspendEditorLogs`；
     - `settings_trace.js::openTraceModal()` 渲染的 HTML 中 `#trace-open-log-reader` 出现在 `traceResetDefaults()` 按钮**之前**，点击关闭弹窗并调用 `navigateTo('logReader')`；
     - Log Reader CSS 已存在于 `web/static/style-editor.css` 且 `playground.css` 不再承载该段样式。
   - 新增 Log Reader 状态机测试：
     - 连续滚动触发不会重复递增 `logsOffset`；
     - 分页追加不清空已有行；
     - 切页/详情点击不会 cancel 索引分页请求；
     - `respStatus=0, status='error'` 正确渲染为 error 卡片；
     - 清空 trace 后返回空日期列表清除残留状态。
   - 新增全站原生 `<select>` 静态守卫测试：
     - 扫描 `web/static/` 与 `web/playground/static-pg/`（排除 `vendor/`、`*.test.js`、`app.js` 内部隐藏 carrier、`download.js` 隐藏 carrier 及明确位于 `else` 分支的 `renderCustomSelectHtml` 降级回退），断言不再遗留裸原生 `<select>`。
2. 运行所有受影响前端单测（`bun test` / `node web/monitor-trace-audit.test.js` 及其他 `web/*.test.js`）与双构建验证：
   - `go build ./...`
   - 验证 default（nopg）与 playground 两种构建标签均无编译错误：`go build .` 与 `go build -tags playground .`。

#### 5.3 文档同步清单（强制，遵循 `AGENTS.md`）
完成代码改动后，必须在同一轮提交中同步更新：
1. `PROJECT_MAP.md`：替换顶部“最后核对”单行摘要；更新 `editor-logs.js`、`settings_trace.js`、`app-router.js`、`style-editor.css`、`internal/api/trace/`、`internal/proxy/request_log.go`、`internal/harness/trace_store.go` 条目；过程记录追加到 `docs/changelog/PROJECT_MAP.md` 顶部。
2. `docs/playground-architecture.md`：替换顶部“最后核对”单行；更新 Utility 菜单清单（移除 `logReader`，注明已迁移至 Settings → Request Tracing 弹窗）；过程记录追加到 `docs/changelog/playground-architecture.md` 顶部。
3. `docs/proxy-architecture.md`：更新 `SweepTraces` 动态保留策略、写盘互斥、UTF-8 截断与 `attemptCounter` 实例级说明；追加 changelog。
4. `docs/harness-architecture.md`：更新 `uiPageSpecs`（`logReader` 移至 `endpoint` subPages）与 `GetFromDisk` 字段还原说明；追加 changelog。
5. 将本计划文档顶部状态更新为 `已完成` 并补充实测验证摘要。
