## 2026-12-28 — Log Reader 归属对齐与 Trace 磁盘兜底字段还原（LR-01 / LR-07）

- `ui_control.go::uiPageSpecs` 与 `web/static/app-ui-bridge.js` 将 `logReader` 从 `utility` 子页移除，归入 `endpoint.SubPages`（`["overview", "freehub", "logReader"]`），支持 `endpoint/logReader` 导航与当前态上报对齐。
- `trace_store.go::GetFromDisk` 的 `probe` 新增 `key`（兼容 `keyID`）与 `upstreamURLBase`（兼容 `upstreamURL`），修复磁盘兜底还原 `TraceRecord` / `TraceAttempt` 丢失 `KeyID` 与 `UpstreamURL` 的缺陷；补充 `observability_test.go::TestTraceCache_GetFromDisk_RestoresKeyAndUpstreamURL`。

## 2026-12-26 — Wave 1：Desktop Pet 模型选择 + Harness UI 控制能力增强（77→81 工具 / 16→17 资源 / 28→32 错误码）

- 新增 `internal/uibridge/bridge.go`（并发安全客户端注册表、`webview` > `browser` 优先级单播、窗口唤醒宽限期、Ack 超时与断线清理）与 `internal/api/uibridge/handler.go`（`/api/ui/events`、`/api/ui/ack`、`/api/ui/state`，拒绝 `Authorization` 头、强校验回环同源与活跃 `clientId`）；桌面端 `host_webview_tray_i18n.go` 将 `uiBridge.SetWakeUI` 接线至 `wakeConsoleWindow`。
- 新增 `internal/harness/ui_control.go` 与 4 个工具（`ui_catalog`/`ui_state`/`ui_navigate`/`ui_modal`）、1 个资源（`tinylab://ui/catalog`）、4 个错误码（`UI_NO_CLIENT`/`UI_TARGET_UNAVAILABLE`/`UI_FORBIDDEN_TARGET`/`UI_COMMAND_TIMEOUT`）；硬编码白名单与安全黑名单双防线，`harness.readOnly=true` 下放行 `ui_navigate` 与 `monitor.requestInfo`，拦截其余编辑/新建弹窗；`settings_update` 中仅改 `pet.model` 归入 `L1_LOW`。
- 新增前端执行器 `web/static/app-ui-bridge.js`（静态分发表、安全遮罩护栏、跨页串联、节流状态上报）与公共模型选择器 `web/static/pet/pet-model-picker.js`（`z-index: 9500`，三级回退解析）。

## 2026-12-26 — Harness Batch 4 盲审 1 P0 / 2 P1 / 4 P2 全量修复

- **P0-1 (`console_logs` 脱敏管线 4 类漏洞加固)**：`consoleRedactionCredentials()` 纳入 `ApprovalBroker.WindowToken()` 与 `Security.EncryptionKey`；调整 `redactConsoleLogLine` 执行顺序将 `redactURLPassword` 提前至 `logredact.MaskURL` 之前，确保含未编码 `@` 密码先脱敏再解析 `?key=`/`?sig=`/`?signature=`/`?auth=`，并修复 IPv6 无端口 URL 尾括号 `[::1]` 误剥离；补强 JSON 引号键名（`Cookie`/`Set-Cookie` 不误吞同行无害字段）、全方案 `Authorization`/`Proxy-Authorization`（`Bearer`/`Basic`/`Token`/`ApiKey`/`Digest`/裸值及含特殊字符 Bearer）及审批/会话凭据正则（`uiConfirmNonce`/`X-UI-Approval-Token`/`windowToken`/`tinylab_ui_session`/`tinylab_session`/`petToken`），并补充 REST/MCP tool/MCP Resource 三入口攻防回归测试。
- **P1-1 (审批测试桩 `startAutoResolver` 实参修复)**：修正 `broker.Resolve(id, approve, nonce, reason, true)` 实参顺序并启用 `checkNonce=true` 与 `err == nil` 校验，确认 `DecisionReason` 绝不含 nonce。
- **P1-2 (`trace_clear` 写盘竞态与 `clearedBytes` 误计数)**：`internal/proxy/trace_writer.go::bufferedTraceWriter` 新增 `ioMu sync.Mutex` 串行化磁盘落盘周期（不阻塞 `enqueue` 热路径），确保 `FlushTraces()` 返回时无在途写盘；`ClearTraces()` 与 `clearTracesFallback()` 仅在 `os.Remove == nil` 后累加 `clearedBytes`，并补充并发高频写 + `trace_list` + `trace_clear` 的 `-race` 回归测试。
- **P2-1 ~ P2-4**：`ConsoleLogsListRequest.Limit` 改为 `*int` 对齐 REST/MCP `limit=0` 统一 422；`RingBuffer`/`Logger` 新增单锁原子 `ClearAndCount() int` 消除双锁与全量拷贝；`monitor.Handler.ResetQuota` 补齐 `h.d == nil || h.d.Reg == nil` 判空；`batch3_system.go::bareProxyCredRe` 增强支持裸代理含未编码 `@` 密码（不误伤普通邮箱）。

## 2026-12-26 — Harness Batch 4 可观测性与运维清理补齐（72→77 工具 / 15→16 资源）

- 新增 `internal/harness/batch4_observability.go` 与 `batch4_observability_test.go`，补齐 Monitor/Traces/Console Logs 剩余 5 个工具与第 16 个只读 MCP Resource：`monitor_clear_usage`（`DELETE /api/harness/monitor/usage`，`L2_HIGH`）、`monitor_reset_quota`（`POST /api/harness/monitor/reset-quota`，`L2_HIGH`，支持全量/按 `provider`/按 `model` 重置与审批前存在性预检）、`trace_clear`（`POST /api/harness/traces/clear`，`L2_HIGH`，同时清理磁盘与内存 `TraceCache` 且响应零泄露宿主机 `logDir` 绝对路径）、`console_logs_list`（`GET /api/harness/console-logs`，`L0_READ`，支持 `level`/`q`/`limit`/`offset` 分页与多层强制敏感信息脱敏）+ `tinylab://console/logs`、`console_logs_clear`（`DELETE /api/harness/console-logs`，`L2_HIGH`）。
- 抽离复用底层共享清理方法：`internal/registry/state.go::ResetCooldowns`（支持全量/provider/model 细粒度重置）、`internal/api/monitor/register.go::{ClearUsage,ResetQuota}`、`internal/api/trace/register.go::ClearTraces`、`internal/api/console_logs/register.go::{GetLines,ClearLogs}` 与 `internal/harness/trace_store.go::TraceCache.Clear`；在 `internal/api/router.go` 通过 `SetObservabilityCallbacks` 完成全部生产接线（零 nil 回调，位于 `harness.port > 0` 启动之前）。
- 补齐 `internal/assistant/harness_provider.go` 的 `console` 域映射与单测，同步四处自发现（77 工具 / 16 资源 / 28 错误码）与高危审批总数（27 项）。

## 2026-12-26 — Harness Batch 3 盲审 1 P0 / 3 P1 / 4 P2 全量修复

- **P0-1 (`settings_update` JSON 大小写降级绕过)**：新增递归 `validateStrictJSONKeys`，拒绝所有与结构体 JSON tag 大小写不精确匹配的键名（如 `Harness`/`Security`/`Proxy`/`Port`/`Server`/`LocalEngines`）及大小写重复键（返回 `422 VALIDATION_ERROR`）；`classifySettingsUpdateRisk` 改为直接以已解码 `settings.SettingsPatch` 非 nil 指针作为唯一风险分级真相源并输出规范 `updatedFields`。
- **P1-1 (`trace.redactSensitive` 架构红线)**：在 `validateStrictJSONKeys`（含 `null` 值）与 `precheckSettingsPatch`（审批弹窗前）直接 `422` 拒绝修改 `trace.redactSensitive`；清理 `types.go` 及文档中关于 L3 可修改该开关的文案。
- **P1-2 (外部二进制路径与 `approvalPolicy=auto`)**：`download.{ytDlpPath,ffmpegPath,browserCookies,cookiesPath}`、`archive.{sevenZipPath,rarPath}` 与 `assistant.approvalPolicy="auto"` 升级为 `L3_CRITICAL`，其余子字段维持 `L2_HIGH`。
- **P1-3 (跨层脱敏统一)**：将 `isSafeMetadataField` 下沉共享给 `approval_gate.go::isSensitiveFieldName`，保留 L3 弹窗预览中 `security.passwordEnabled` 的真实布尔值，并修正 `download.browserCookies`/`cookiesPath` 空串或路径被误脱敏为 `"***"` 的问题。
- **P2-1 ~ P2-4**：修复 `redactURLPassword` 含未编码 `@` 密码、IPv6 裸代理与邮箱防误伤边界；`system_shutdown` 增加 `sync.Once` 防并发重入；`settings` 导出并接线 `PrecheckSettingsPatch`（端口可用性/`musicDir`/`storyDir`/`ytDlpPath`/`ffmpegPath` 前置预检），`settings_update` 开启密码且空 token 时补充 `fail-closed` 警告，优化 `mapHTTPStatusToAPIError` 对 403/503 的语义映射；同步 `docs/harness-architecture.md` §9 与 `PROJECT_MAP.md` §13s 的完整 15 资源枚举。

## 2026-12-25 — Harness Batch 3 系统配置、鉴权管理与进程生命周期控制（66→72 工具 / 14→15 资源）

- 新增 `internal/harness/batch3_system.go` 与 `batch3_system_test.go`，补齐 6 个工具与 1 个只读资源：`settings_get`（`GET /api/harness/settings` + `tinylab://settings`）、`settings_update`（`PATCH /api/harness/settings`，动态 L1/L2/L3 + 严格拒绝未知字段 + 防只读自解锁）、`auth_status`（`GET /api/harness/auth/status`）、`auth_password_configure`（`POST /api/harness/auth/password`，`L3_CRITICAL`）、`system_reload`（`POST /api/harness/system/reload`，`L2_HIGH`）、`system_shutdown`（`POST /api/harness/system/shutdown`，`L3_CRITICAL` 先返成功再延迟异步退出）。
- 严格脱敏与防旁路：`settings_get`/`tinylab://settings` 与 `ArgsPreview` 绝不回显密码、密文/哈希、`encryptionKey`、`harness.token`（仅返回 `hasToken`/`tokenMasked`/`tokenFingerprint`）、代理 URL 密码或嵌套敏感键，并保持 `trace.redactSensitive` 对 Harness 读面与 `/api/harness/schema` 不可见；`approval_gate.go::SanitizeArgsPreview` 同步集成 URL 密码脱敏；所有 4 个写/控制操作在进入审批弹窗前均经 `checkWrite()` 拦截返回 `403 READ_ONLY_MODE`。
- 抽离复用 `internal/api/settings`（`BuildSettingsMap`/`ApplySettingsPatch`/`ReloadConfig` 并补全 `consoleLogMaxLines`/`usageRingSize` 赋值与 `reload` 收敛 `HarnessFn`/`LocalEnginesFn`）与 `internal/api/auth`（`ConfigurePassword`）；在 `internal/app/app.go` 与 `internal/api/router.go` 完成全部生产依赖注入并将次级 harness 监听延后至 `Routes()` 完成之后。
- 更新 `internal/assistant/harness_provider.go` 域映射（`settings`/`auth`/`system`）与 `harness_provider_test.go` 风险分类守卫；修正上轮 §5 J 高危审批总数文案偏差（Batch 2 实际 19 项 → Batch 3 精确 **23 项**）。

## 2026-12-25 — Harness Batch 2 盲审 P0/P1/P2 全量修复

- **P0-1 (`provider_validate`)**：`toolRiskTable` 调整为 `L1_LOW` + `DynamicRisk: true`（同步从 `internal/assistant` 脱离 `RiskRead`）；新增 `ProviderValidateApproved` 统一包裹 REST 与 MCP 双入口，`allowPrivate: true` 或 `useProxy: true` 时先走 `checkWritable()` 拦截 `readOnly` 再升为 `L2_HIGH` 审批确认，并在 `ArgsPreview` 显式写入 `apiKey: "***"`；直连路径强制改用 `outbound.Policy.Client()`（IP 钉选 + 逐跳 `CheckRedirect` 封堵 302/DNS Rebinding）；`useProxy: true && !allowPrivate` 仍执行 `CheckHost` 并挂载 `CheckRedirect`；入口接入 `acquireSlot()` 并发限流。
- **P1-1 (`provider_reorder`)**：补充 `checkFreeHubWrite(*p)` 拦截 FreeHub Provider（REST/MCP 均返回 `403 FREEHUB_READ_ONLY`）。
- **P1-2 (`combo_speed_test`/`combo_speed_results`)**：`internal/api/combos/register.go` 非 2xx 读取改为 `io.LimitReader(resp.Body, 4096)` 并在截断前统一脱敏 `input.key.Key`（覆盖 `client.Do`/非 2xx/缓存/日志/Trace）；Harness 侧出口再叠加 `redactComboSpeedResults` 防御性兜底。
- **P1-3 (`RunComboSpeedTest`)**：信号量等待监听 `probeCtx.Done()`，单模型增加 30s `modelCtx` 预算；调用方 `ctx.Err() != nil` 时中止写回且不污染缓存；写回前重新 `GetComboByID` 防 TOCTOU 删除/覆盖并保留并发新增模型；Harness 侧传入无 15s 短截断的 `speedTestHTTPClient`。
- **P2-1 ~ P2-5**：`ProviderBindLocalEngine` 校验 `SaveConfig != nil` 并在深拷贝副本内原子合并后 `SaveConfig`→`Reload`、`restartRequired` 按 `LocalEnginesApplyFn == nil` 计算；`KeyActivate` 拒绝禁用 Key 并在清除状态时触发 `Deps.SaveState`；`KeyState` 对 `ModelLocks` 排序保证 `lastError` 确定性；同步修正 `service.go` 顶部过时工具数注释（39→66）、`docs/harness-architecture.md` J 高危审批行及双协议回归单测。

## 2026-12-25 — Harness Batch 2 核心网关路由与资源管理补齐（52→66 工具）

- 新增 `internal/harness/batch2_core.go` 与 `batch2_core_test.go`，补齐 4 大模块 14 个工具：Providers（`provider_reorder`/`provider_validate`/`provider_bind_local_engine`）、API Keys（`key_state`/`key_activate`）、Combos（`combo_cleanup`/`combo_speed_test`/`combo_speed_results`）、QuickSlots（`quickslot_select`/`quickslot_cleanup`/`quickslot_preset_list`/`quickslot_preset_save`/`quickslot_preset_apply`/`quickslot_preset_delete`）。
- 5 个新增 L2 高危工具（`provider_bind_local_engine`/`combo_cleanup`/`quickslot_cleanup`/`quickslot_preset_apply`/`quickslot_preset_delete`）在 `approval_wrappers.go` 中提供统一 `*Approved` 包装，REST 与 MCP 双入口共用且均完成审批前存在性/FreeHub 预检。
- 复用 `internal/api/combos` 导出 `RunComboSpeedTest`/`GetComboSpeedResults` 测速引擎与结果缓存，顺带修复原 `probeComboModel` 成功路径上误调 `err.Error()` 的空指针 panic 缺陷；`provider_validate`/`key_state`/`provider_reorder` 全链路严守明文零泄露脱敏红线。
- 核查确认 Local Engine（含 `engine_set_enabled`）与 `internal/assistant/harness_provider.go` 风险/域映射均已 100% 自动对齐。

## 2026-12-25 — Harness Batch 1 高危操作 UI 审批底座与盲审 P0/P1/P2 全量修复

- 新增跨模块共享审批内核 `internal/approval/`（L0~L3 风险分级、128-bit `uiConfirmNonce`、256-bit 原生 `WindowToken`、内存 `uiSessions`、`SetWakeUI` 唤起回调、异步受控 goroutine 执行与 `doneCh`+锁同步彻底消除竞态与提前返回空结果、防 `uiWaiters` 泄露与 `crypto/rand` 错误显式处理）。
- 新增 Web UI 专用端点 `internal/api/approvals/`（SSE + pending + resolve）：拒绝任意多值 `Authorization` 头、强制同源回环与端口匹配 `Origin`、校验 `tinylab_ui_session` HttpOnly Cookie 或 WebView2 原生 `X-UI-Approval-Token`、SSE 调用 `SetWriteDeadline(0)` 防 300s 断连。
- Harness 扩展至 52 工具 / 28 错误码：新增 4 审批工具（`approval_list`/`approval_status`/`approval_wait`/`approval_cancel`）与 5 审批错误码，封堵 `provider_create` 私网与 `engine_upsert` `Enabled`/`Host`/`Port`/`AllowedOverrides`/`RequiredPaths`/`HealthCheck` 审批旁路，升级 `SanitizeArgsPreview` 为 JSON 往返深度脱敏，补齐前置存在性/FreeHub 预检、`toolRiskTable` 52 工具精确一致与 `ErrorCodeDocs` 28 错误码精确一致单测守卫，MCP `tools/list` 输出 `riskLevel`/`dynamicRisk`/`annotations`，`GET /api/harness` 与 `/.well-known/ai.json` 暴露审批入口。
- 生产接线：`approvalBroker` 上移至 `app.buildComponents()`（先于 `startHarnessServer` 消除启动竞态），`host_webview_window.go` 通过 `w.Init` 注入 `window.__tinylabApprovalToken`，`host_webview_tray_i18n.go`/`host_tray_windows.go`/`host_console.go` 接通防抖 `SetWakeUI`，`internal/assistant` 审批通过后注入 `approval.WithBypassApproval(ctx)` 并对齐风险分类与 `approvals` 域。
- 前端新增 `web/static/app-approval.js`（并在 `auth.js:initApp()` 登录后初始化）：全字段 `escapeHtml` 根除 XSS、对齐 `__getCsrfToken()`/`__tinylabApprovalToken` 与 `credentials: 'same-origin'`、倒计时原地更新不重写 `innerHTML`，扩充 `web/harness-approval.test.js` 全覆盖。

## 2026-12-25 — Harness 可观测性扩展（44→48 工具 / 10→14 资源）与强制脱敏红线

- 新增 `internal/harness/observability.go`：`monitor_snapshot`（`GET /api/harness/monitor/snapshot`）、`trace_dates`（`GET /api/harness/traces/dates`）、`trace_diagnose`（`GET /api/harness/traces/diagnose`）、`trace_session`（`GET /api/harness/traces/sessions/{sessionKey}`），并新增 `tinylab://monitor/snapshot|inflight` 与 `tinylab://traces/dates|errors` 4 个 MCP 资源。
- 升级 `trace_list`（支持 `source=memory|disk|all`、多维过滤与在途合并）和 `trace_get`（`attempts[]` 多尝试时间线、`bodyView=preview` SSE 折叠摘要、8KiB/64KiB 上限、磁盘完整字段还原）。
- 强制隔离本地 `trace.redactSensitive` 开关（对 Harness 不可见不可改）且所有 Harness 返回均强制执行 API Key/Cookie/Set-Cookie/CSRF/URL/媒体脱敏（见 `observability_test.go`）。

## 2026-12-25 — Combo/QuickSlot 修改等价触发在途即时切换

- 确认 Harness REST/MCP 的 `combo_*`/`quickslot_*` 写操作全部通过 `Registry` 变更，共享 `route_watch.go` 版本广播与 `combo.Resolver` 游标重置；新增 `internal/harness/combos_quickslots_reroute_test.go` 端到端验证 `PATCH /api/harness/quickslots/{id}` 与 MCP `combo_update` 即时打断在途 429 退避并切换新目标。

## 2026-12-23 — Local Engine 统一 `localengine/<id>`、单引擎开关与命名规范

- 新增 `engine_set_enabled` 工具与 `PUT /api/harness/engines/{id}/enabled`（工具总数 43→44）及 `ENGINE_DISABLED`（403）错误码，支持开关单个已注册本地引擎并立即同步网关模型列表。
- 更新 `engine_guide`/`engine_upsert`/`engine_list` 说明：明确统一调用方式 `localengine/<engineId>`（支持按需自启）与引擎命名规范 `enginename-modelname-ctx`（如 `llama-qwen35-256`）。

## 2026-12-23 — Local Engine 配置 CRUD（热更新）与 Web UI 独立弹窗

- 新增 `engine_config`（`GET /api/harness/engines/config`）、`engine_upsert`（`PUT /api/harness/engines/{id}`）、`engine_delete`（`DELETE /api/harness/engines/{id}`），工具总数 40→43；通过 `LocalEnginesApplyFn` 和 `Service.SetLocalEngine` 支持运行期热开启/关闭与引擎配置热重载。
- 新增 `internal/api/localengines` Web UI 薄壳路由（`/api/local-engines*`），与 Harness 共用同一套校验与生命周期实现。

## 2026-12-23 — Local Engine 使用指南端点与 AI 反馈增强

- 新增 `engine_guide` 工具、`GET /api/harness/engines/guide`（支持 `?engineId=`）与只读资源 `tinylab://engines/guide`（工具总数 39→40，资源总数 9→10），为无文档 AI 智能体提供工作流、规则约束、实时引擎绑定/profile/allowedOverrides 与启动/调用示例。
- `GET /.well-known/ai.json` 与 `GET /api/harness` 暴露 `enginesGuide` 入口；`EngineListResponse` 补充 `guideEndpoint`/`usageHint`；引擎守卫与生命周期错误在 `details.hint`/`details.guideEndpoint` 中提供可执行恢复建议。

## 2026-12-22 — local engine 阶段 5：provider_update reload

- provider_update 保存并 reload 同一配置快照，触发 app reload hook；新增 BaseURL 与运行时私网权限重算回归测试。

## 2026-12-22 — local engine 阶段 4：MCP 控制预算

- MCP `tools/call` 通过 `CallToolContext` 传播请求 context；engine Start/Stop/StopAll 在共享实现中统一施加有限控制预算。

## 2026-12-22 — local engine Harness 控制面（阶段 3）

- 新增 6 个 engine 工具及 REST/MCP 端点，经窄接口 `LocalEngineView` 复用 `localengine.Manager`；工具总数 33→39、资源总数 8→9、错误码 14→22。
- 增加只读 `tinylab://engines` 和 `availability_overview.engineState`；readOnly/控制关闭时仅允许列表/状态/日志，启停返回 403。
- 新增 `engines.go`/`engines_test.go`：REST/MCP 契约、鉴权、白名单参数、错误语义、幂等停止、自发现和 fake Manager 外部进程保护测试。

## 2026-12-21 — Harness Combo & QuickSlot 管理（读取、增删、开关、排序）

- 新增 12 个工具与对应 REST 端点（工具总数 21→33，资源总数 6→8）：
  - **Combo（6）**：`combo_list`（`GET /api/harness/combos`）、`combo_get`（`GET /api/harness/combos/{id}`）、`combo_create`（`POST /api/harness/combos`）、`combo_update`（`PATCH /api/harness/combos/{id}`，支持改名/策略/组内模型增删与重排 `models`/组合开关 `disabled`/单模型开关 `disabledModels`）、`combo_delete`（`DELETE /api/harness/combos/{id}`，同步清理 QuickSlot 陈旧引用）、`combo_reorder`（`POST /api/harness/combos/reorder`）。
  - **QuickSlot（6）**：`quickslot_list`（`GET /api/harness/quickslots`，按 `order` 升序）、`quickslot_get`（`GET /api/harness/quickslots/{id}`）、`quickslot_create`（`POST /api/harness/quickslots`）、`quickslot_update`（`PATCH /api/harness/quickslots/{id}`，支持改名/槽内模型增删与重排 `models` [自动跟随原选中模型]/槽位开关 `disabled`/单模型开关 `disabledModels`/`order`/活跃模型 `selectedIndex` 与 `selectedModel` 切换）、`quickslot_delete`（`DELETE /api/harness/quickslots/{id}`）、`quickslot_reorder`（`POST /api/harness/quickslots/reorder`，批量重排并重赋连续 1..N `order`）。
  - **MCP Resources（+2）**：`tinylab://combos`、`tinylab://quickslots`。
- 所有写操作统一走 `checkWrite()`（受 `harness.readOnly` 守卫）并经 `saveConfig()` 持久化；测试见 `internal/harness/combos_quickslots_test.go`。

## 2026-12-21 — coversToday 裁决续作：lastClaim 视图层 nil→true 归一

- 管理员裁决 a：`lastClaim` 视图把 `coversToday` nil→true 显式化（`effectiveCoversToday`，nil=yes）——面向 AI 消费显式值比「字段缺失+约定」更不易误读，与 unit ""→"credit" 视图归一同一模式。**存储层（jethub）保持如实**：nil 原样落盘、显式 false 保留。
- 测试：`TestFreeHubBalanceLastClaimUnitNormalized` 改钉视图层 nil→true；新增 `TestFreeHubBalanceLastClaimCoversTodayExplicitFalsePreserved`（显式 false 原样保留）。
- 代码面：`internal/harness/freehub_credit.go` 新增 `effectiveCoversToday` + lastClaim 映射一处。无新文件。

## 2026-12-21 — feat/harness-claim-credit P2 修复轮：providerId 口径对齐 + 摘桥 503 + lastClaim unit 归一

- **P2-1 禁用+摘桥 → 503（非 404）**：禁用 provider 被摘桥（移出注册表），`freeHubResolveForClaim` 注册表查无此前返回 404 NOT_FOUND。现 `!found` 分支经 `FreeHubView.ProviderClaimMeta`（manager 真相，摘桥态仍可用）区分：已知产品且禁用 → `503 FREEHUB_NOT_READY` reason=disabled（设计 §2.3，与 invoke 口径一致，AI 客户端不会把「被禁用」误读为「不存在」）；真不存在 → 404。balance/claim 共用此解析。`TestFreeHubClaimDisabledDetached503`（前缀/裸形均 503 + 对照未知产品 404）。
- **P2-3 三工具 providerId 口径对齐**：`jethub-` 前缀与裸渠道 id（minimax）两形态都接受，`freeHubCanonicalProviderID` 内部归一（注册表命中或 FreeHubView 认得该产品，含摘桥/禁用态）；types.go schema 描述与行为同步。**选择：宽容**——设计 §2.2/§2.3 响应示例用裸 `minimax`、桥接层 `jethubProductOf` 本就容忍裸形，严格前缀-only 反而与桥接层/设计示例不一致。`TestFreeHubProviderIDFormsConsistent`（balance/claim 两形态解析到同一渠道 + dryRun 零调用）。
- **P2-2 lastClaim unit 归一**：`effectiveClaimUnit` 把空快照 unit 归一为 `"credit"`（与同一响应 `balance.groups[].unit` 口径对齐、与设计 lastClaim 示例一致）；`coversToday` 如实映射（nil=属今日，不谎造 true）。`TestFreeHubBalanceLastClaimUnitNormalized` + `TestFreeHubClaimSnapshotCarriesUnitCoversToday`（非空 unit/coversToday 无损贯穿 claim→快照→lastClaim）。
- 测试：harness 新增 4 个。上轮 18 工具只读红线/枚举口径/claim 守卫/zcode skipped/claim_all 节奏均不变。

## 2026-12-21 — feat/harness-claim-credit：FreeHub claim/credit AI 控制面（本文档同轮）

- 新增 3 工具：`freehub_balance`（渠道级聚合 + lastClaim 快照 + claimable 能力位；**两维度分离**——响应无任何模型可用性字段，note 明示口径；providerId 省略 = 全部已启用且有余额数据面渠道）/`freehub_claim`（单渠道；accountId 省略 = 全部启用+凭据账号串行 ≥500ms；dryRun 零上游；includeOnboardingTasks opt-in 默认关；zcode 结构化 skipped requiresBrowserCarrier）/`freehub_claim_all`（全部已启用可领渠道；≥500ms 串行 + 120s 预算超预算 skipped budget-exhausted；单账号失败不阻断；already-claimed 幂等；禁用渠道不可见、无能力渠道/zcode 进 skipped）。
- REST 镜像：`GET /api/harness/freehub/balance?providerId=`、`POST /api/harness/freehub/claim`、`POST /api/harness/freehub/claim-all`（空 body 合法——decodeHarnessJSONOptional）；MCP tools/list 18→21（auth_mcp_test.go 计数与 initialize instructions 文案同步）。
- FreeHubView 扩展 6 方法 + 本地类型（ClaimMeta/AccountView/ClaimOutcomeView/ClaimSnapshotView/BalanceSummaryView/BalanceView/OnboardingView）；app 层 freeHubView 桥接——harness 不 import jethub，AccountView 绝不含凭据材料。
- claim 守卫语义（§6 新 bullet）：不过 checkFreeHubWrite（防配置写；过了恒 403 误杀）、不受 readOnly 拦（决策 a，invoke/probe 先例）、不以 JethubReady 前置（口径过严）；门控 = JethubEnabled + 账号级 enabled∧凭据；禁用 → balance 不可见/claim 503 reason=disabled（details 携带）。
- 领后余额与快照：仅 kind=claimed 才查（AccountBalance 活查询）并落快照；余额查询失败 → balanceAfter=null + snapshotRecorded=false + message 注明（不反噬领取）；快照落盘失败 → balanceAfter 仍有值 + snapshotRecorded=false + message 注明。
- 与设计方案的偏离：FreeHubView 增 ProviderBalanceSummary（设计清单缺聚合方法）；RecordClaimSnapshot 返回 error（诚实失败）；balanceError 字段增补；summary 增 planned/skippedAccounts。
- 测试：freehub_credit_test.go 17 个（含响应契约 grep 断言：无 key 材料字段、无模型可用性字段）。

## 2026-12-20 — feat/freehub-adjust 阶段 B+D+E：启用开关口径收敛（本文档同轮）

- `FreeHubView` 新增 `JethubEnabled`；`model_list`/`availability_overview`/`freehub_list` 仅列已启用 jethub provider（manager 真相复核，防 SyncKeys 异步窗口）；`JethubReady` 收紧为「已启用 + ≥1 可路由账号」；`provider_list`/`provider_get` 管理视图不过滤（决策 3）。18 工具 / REST 路径 / 只读红线不变。详见 docs/changelog/PROJECT_MAP.md 同轮条目与 docs/jethub-architecture.md §2.1。

## 2026-12-20 — feat/freehub-adjust 阶段 A：WebHub 移除（本文档同轮）

- FreeHubView 收缩为仅 JethubReady；IsFreeHubProvider/FreeHubKind jethub-only；FreeHubList 仅注册表视角（SiteDomain/Connected 字段删除、note 去 WebHub 描述）；18 工具/REST 路径/只读红线不变；freehub_test.go 重写为 jethub-only（只读断言原样）。 详见 docs/changelog/PROJECT_MAP.md 同轮条目。

# docs/changelog/harness-architecture.md — 变更日志

> 本文件存放 `docs/harness-architecture.md` 顶部「最后核对」行的历史流水与变更过程叙述（最新在上）。正文只保留当前态事实。

## 2026-12-20 · 最终审核返工轮（TinyLab审核员复核 be3596b：2 P1 + 3 P2，主人批准）

- **P1-1｜TraceCache.MarkError copy-on-write（internal/harness/trace_store.go）**：MarkError 由原地改写 *rec 改为 `cp := *rec; cp.Status="error"; …; c.records[id]=&cp` 替换指针——Get()/List() 在解锁后把记录指针交给调用方读取（List 的过滤循环在 mu.Unlock() 之后解引用 rec.Status/rec.Error 等），原地改写与这些读构成 Data Race。COW 后读侧已持有的旧指针永不再被写入。review_final_test.go `TestTraceCacheMarkErrorConcurrentGetList` 实证：回退为原地改写时 -race 报 5 处 DATA RACE，COW 后干净。
- **P1-2｜InvokeStreamHTTP 归一顺序（internal/harness/service.go）**：原代码先 `streamReq := *req` 值拷贝再 `normalizeInvokeRequest(req)`（只归一原件），副本仍带未合并的 max_tokens/top_p snake 别名 → 流式上游 body 丢参数。改为先归一再拷贝。`TestInvokeStreamHTTPAliasParams` 捕获上游 body 断言 max_tokens=128/top_p=0.9/temperature/seed/stream 全部在位。
- **P2-1｜信封探测加固（internal/harness/service.go）**：detectPayloadEnvelope 增 depth 参数与 maxEnvelopeDepth=8 上限（达限不再下钻内层 body，改对内层原文 sniffEnvelopeText 宽松嗅探兜底，防深层嵌套/恶意构造信封的无界递归）；applyLenientRetryHints 只扫描前 64 KiB（retry 提示恒在信封头部，超大响应体全文正则纯耗 CPU）；新增 mergeInnerRetryHints 把内层 resourceLimited 一并合并（原 mergeRetryHints 只带 sec/queued，嵌套信封的 subCode=RESOURCE_LIMIT 信号丢失）。
- **P2-2｜MCP GET 流写错误检查（internal/harness/mcp_handler.go）**：handleMCPGetStream 的初始 ready 帧与 20s 心跳帧均检查 fmt.Fprint 返回错误，写失败（客户端断开等）立即 return，不再空转占用 handler。
- **测试**：review_final_test.go 两函数（race 测试 + 流式别名测试）；全部既有用例（含四轮信封用例）回归通过。
- **验收**：go build ./... 通过；./internal/harness 与 ./internal/app -race -count=1 全绿；go.mod/go.sum 零变更。

## 2026-12-20 · 四轮黑盒微修轮（第四轮快回归仅剩 1 个映射缺口，主人批准）

- **微修｜Qoder 多层嵌套信封 retryAfterSec/waitTime 提取（internal/harness/service.go）**：四轮实测——Qoder 真实返回为多层嵌套信封（外层 SSE data.body 内嵌 403/10605/isQueued=true/subCode=RESOURCE_LIMIT/retryAfterSeconds=60/waitTime=60），已命中 UPSTREAM_ERROR 但 retryable=false 且 details 缺 retryAfterSec。根因：结构化提取只覆盖每层解析结果的**顶层键**与 message/msg/error.message 字符串，retry 提示嵌套在**非 message 对象**（如内层 `data:{...}`）或任意转义深度里时触达不到。修复：①`detectBridgeErrorEnvelope` 命中后对原始体全文跑 `applyLenientRetryHints`——剥离全部反斜杠（多层转义 `\"key\":value` 归一为 `key:value`）后正则提取：retryAfter 系（retryAfterSeconds/retryAfter(Sec)/retry_after，`(?:seconds?|sec)?` 后缀可选，裸 `retryAfter:60` 也中）优先、`waitTime` 兜底；`isQueued` 与 `subCode`（EqualFold RESOURCE_LIMIT）同样宽松提取；兼容转义引号 `\"retryAfterSeconds\":60`、非引号键值 `retryAfterSeconds=60`/`waitTime=60`/`isQueued=true`、Go map 渲染 `key:value` 三形态；只填不覆盖已提取正值。②`bridgeEnvelopeInfo` 增 `resourceLimited` 字段。③Invoke 200 分支 retryable 判定改为 `retryAfterSec>0 ∨ isQueued ∨ resourceLimited`，命中时 details 透出 `subCode:"RESOURCE_LIMIT"`（retryAfterSec/retryAfter 透出为既有行为）。
- **测试**：`refine_round4_test.go` `TestQoderNestedEnvelopeRetryHints` 三子例——三层嵌套转义真实形态（json.Marshal 逐层构造：信封 body=内层 JSON 字符串 → 内层 message+data 对象 → data 持全部 retry 键；断言 UPSTREAM_ERROR+retryable+retryAfterSec=60+retryAfter "60s"+subCode+traceId+Trace 改判 error）、优先级证明（retryAfterSeconds 75 > waitTime 30 → 取 75）、Go map 渲染+非引号键值+仅 waitTime 兜底（waitTime=60 → retryAfterSec=60）。
- **验收**：`go build ./...` 通过；`./internal/harness`（含三轮全部信封用例回归）与 `./internal/app` `-race -count=1` 全绿；go.mod/go.sum 零变更。

## 2026-12-20 · 三轮黑盒精修轮（@TinyLabAPI测试员 第三轮快回归，1 P1 + 2 P2 + 1 P3，主人批准）

- **P1 Qoder 桥接 200 包 403/10605 归一化彻底修复（根因）**：三轮实测仍复现外层 HTTP 200 + ok:true + data.body.raw（code=403/10605、isQueued、queueType:p4、retryAfterSeconds:60、Retry-After:60 头可见）。根因核查：Qoder 加密端点对**非流式客户端原样透传 SSE 信封流**（`qoder_adapter.go` `if !isStream { return nil, 0, nil }`），响应体是 `data:{"headers":…,"body":"<内层>","statusCodeValue":403,…}` 帧序列——永不以 `{` 开头，二轮"以 `{` 开头才 Unmarshal"的 JSON 嗅探整体绕过（测试员样本文件 /tmp/tl3_*.json 未找到，形态由源码+黑盒描述重建）。修复：`detectBridgeErrorEnvelope` 增 SSE 帧扫描分支（`detectSSEBridgeEnvelope`：全局成功内容否决优先，逐 `data:` 帧判定——错误帧恒在首帧、首个命中即返回，`[DONE]`/空帧跳过）；`detectPayloadEnvelope` 对 Qoder 信封帧先查信封 `statusCodeValue`≥400 再**递归**探测内层 body（字符串或对象，retry 提示 `mergeRetryHints` 逐层合并且不覆盖），非信封帧走常规 JSON/文本判定；`detectEnvelopeFromMap` 状态键增 `statusCodeValue`。Retry-After 响应头兜底：`parseRetryAfterHeader`（秒数/HTTP-date）在体无 retry 提示时补 `retryAfterSec` → retryable 判定自然覆盖。命中归一 UPSTREAM_ERROR + retryable + details(retryAfterSec/retryAfter/traceId/body) + `MarkError` Trace 改判 error（既有路径，本轮起真正可达）。
- **P2-1 所有错误路径的 Trace error 文案同步**：二轮仅 UPSTREAM_UNREACHABLE 同步；ZCode 超时与 OpenCodeGo 订阅终止（UPSTREAM_ERROR）的 trace error 仍停留泛化标记。修复：Invoke 失败路径 enrich 提取出非泛化 `lastError` 后统一 `s.traces.MarkError(out.TraceID, lastError)`（不再按错误码分支），Trace 与 Invoke 错误详情完全一致。
- **P2-2 ZCode 30s 超时路径补 lastError/timeout 分类**：实测 latencyMs:30001 + cooldownCount:1 + nextRetryAfterSec:29903 但 details 缺 lastError/lastErrorCategory（外层 502 非 504/408，超时错误未落入 ModelErrors 或 trace 非泛化错误）。核查：`handleNetworkError`→`OnKeyFailure`→`MarkUnavailable` 确写 ModelErrors（"0: <err>"），但 failover 策略走 `RotateToBack` 只置 RotatedAt 不写错误态（设计语义，proxy 侧不改）；桥接内部超时同样可能无记录。修复（harness 侧兜底）：`enrichExhaustionDetails` 增超时特征识别——①harness 请求 ctx 到期（`context.DeadlineExceeded`，确定性信号）②实际耗时达请求超时期限（±1s，超时发生在桥接/代理内部）且 status≥500 ③绝对耗时下限（≥20s 且 status≥500，无显式错误捕获时的保守兜底）；三路均输出含 timeout/deadline 文案 → `classifyErrorCategory` 稳定归 "timeout"；快速 502 与慢 429 不误报。
- **P3 buildCommit 构建标识**：`GET /.well-known/ai.json` 与 `GET /api/harness` 增 `buildCommit` 字段——`buildCommitID()` 经 `runtime/debug.ReadBuildInfo()` 读构建期嵌入 `vcs.revision` 前 7 位，无戳（go run/go test/非 VCS 构建）返回 "dev"。临时克隆构建的交付 exe 该字段 = 新 commit 短 sha。
- **测试**：新增 `refine_round3_test.go` 4 测试函数——`TestQoderSSEErrorEnvelopeNormalization`（5 子例：信封帧双层转义/普通错误帧/非法 JSON Go map 渲染/成功流否决/Retry-After 头兜底；断言 UPSTREAM_ERROR+retryable+retryAfterSec+body/traceId+Trace 改判 error+retryAfter "60s"）、`TestRealLastErrorSyncsToTrace`（订阅终止 → auth_invalid → MarkError 同步、trace status=error 且 error 与 details.lastError 全等）、`TestTimeoutFeatureFallback`（6 子例：ctx 到期/耗时达期限/绝对下限/快速 502 无误报/慢 429 无 timeout 下限/trace 超时文案优先）、`TestBuildCommitField`（两入口格式 `^([0-9a-f]{7,40}|dev)$`）。fixture：fakeProxy 增 `respHeaders` 字段；二轮 `TestEnrichTimeoutFallback` 3 处 enrich 调用同步新签名（补 `false, 0, 0`）。
- **验收**：`go build ./...` 通过；目标 7 包 `-race -count=1` 全绿；全仓 `go test -race ./...` 全绿；go.mod/go.sum 零变更。

## 2026-12-20 · 二轮黑盒精修轮（@TinyLabAPI测试员 第二轮实测，2 P1 + 2 P2 + 2 P3，主人批准）

- **P1-1 桥接信封归一化未生效（Qoder 实战形态漏检）**：实测外层 HTTP 200 + `code:"403"` + message 嵌套转义 JSON（isQueued/retryAfterSeconds:60）的响应体落入 `data.body.raw` 绕过检测（体为非法 JSON 时 `json.Valid` 早退）。修复：`detectBridgeErrorEnvelope` 改原始字节嗅探——TrimSpace+BOM 剥离后 `{` 开头即 `json.Unmarshal`；非法 JSON 走 `sniffEnvelopeText` 文本级宽松嗅探（成功内容否决优先，错误标记须明确：error 非 null / code 非 0/ok/success / status≥400）。retry 提示三层提取：`extractRetryHints`（顶层字段）→ `parseRetryFromText`（message/msg/error.message 嵌套转义 JSON 解析，失败再正则兜底 Go map 渲染形态 `isQueued:true`/`retryAfterSeconds:60`）→ `mergeRetryHints` 合并不覆盖。命中且 retryAfterSec>0 或 isQueued → `WithRetryable(true)` + details 透出 retryAfterSec/retryAfter/body/traceId；新增 `TraceCache.MarkError(id, errText)` 把内存记录 Status 改判 "error" + 写入归一化文案（修复 Trace 假 success）。
- **P1-2 Key 级冷却未回写 availability_overview（口径分裂）**：ZCode（jethub 家族）Invoke details 自报 cooldownCount:1/nextRetryAfterSec:31335，overview 同行却恒报 ready/0 且 46 行均无 nextCooldownResetSec——`providerHealth` 对 FreeHub Provider 就绪后无条件短路 "ready"，从不扫描 Key 状态。修复：抽出 `keyCooldownStats(p, modelID)`（活跃 Key 数 / ModelLocks 未过期锁计数 / 最短剩余秒 / ModelErrors 兜底 lastError），`providerHealth` 与 `enrichExhaustionDetails` 共用（两处数值完全一致）；FreeHub 就绪后按 Key 冷却规则判定（active>0 && cooldown≥active → exhausted；cooldown>0 → degraded；否则 ready），未就绪/未激活仍 unready。
- **P2-1 structured Trace 补 totalTokens + 错误文案同步**：`RenderStructured` 增 `totalTokens`（`structuredTotalTokens`/`extractUsageTotal`：优先 respPayload.usage.total_tokens/totalTokens/usageMetadata.totalTokenCount，含 response/result/body 一层嵌套；否则 inputTokens+outputTokens）。UPSTREAM_UNREACHABLE（connection_refused/dns_failure）归一时 `MarkError` 把真实现场 dial 错误回写内存 Trace 记录 error 字段（不再保留泛化终态标记 "no available keys (all keys exhausted)"）。
- **P2-2 超时路径诊断兜底 + 分类细化**：`classifyErrorCategory` 增 `quota_exceeded`（insufficient_quota/insufficient quota，置于 rate_limit 泛化 "quota" 匹配之前）与 auth_invalid 新形态（permission_error、suspended、subscription…ended）。`enrichExhaustionDetails`：trace 无非泛化错误且 Key 状态无 ModelErrors 时，以 HTTP 状态兜底（504/408 → "upstream timeout (HTTP %d)" → timeout 类）；非超时状态且无错误源不虚构 lastError。
- **P3 顺手打磨**：`InvokeRequest.TopPSnake`（`top_p` snake 别名，`normalizeInvokeRequest` 归一，topP 优先，与 max_tokens 风格一致）；schema `model_invoke` 声明 top_p 属性 + maxTokens 描述补「推理模型会将 reasoning tokens 计入该预算」。
- **测试**：新增 `internal/harness/refine_round2_test.go`（8 测试函数）：Qoder 双层转义/非法 JSON/Go map 渲染/BOM/非 JSON Content-Type 归一 + Trace 改判 error + retryable/retryAfterSec 断言（含正常响应零误伤）；overview↔Invoke details 冷却数值一致（degraded→exhausted 演进）；FreeHub Key 冷却健康态；totalTokens 四形态；unreachable Trace error 同步；分类新类别表驱动；超时兜底三分支（ModelErrors/状态兜底/不虚构）；top_p 别名归一 + REST 注入 + schema 声明。
- **文档**：本文最后核对行替换、工具表 A 行（FreeHub 冷却健康态同口径）与 E 行（top_p 别名 + reasoning 预算说明）同步更新。

## 2026-12-20 · 黑盒盲测补强轮（@TinyLabAPI测试员 零源码实测结论，主人批准，6 项）

- **第 1 项（自发现入口 + GET /mcp 优化）**：新增 `GET /.well-known/ai.json`（`handleWellKnownAI`：服务名/版本/mcpEndpoint/schemaEndpoint/authRequired/信任边界/`directConnectionNote` 直连提示；不泄露 token，仅布尔）与 `GET /api/harness`（含尾斜杠）根摘要路由（`handleHarnessRoot`）；`handleMCPGetStream` Accept 协商：非 SSE → 200 JSON 能力元信息，SSE → 立即 `: tinylab-mcp-ready` 首帧 + Flush + 20s 心跳（原 15s）。
- **第 2 项（Trace 字段映射）**：`service.go` 新增 `enrichTraceRecord`/`providerLookups`/`resolveProviderID`/`extractUsageTokens`/`jsonInt`——TraceGet（structured/raw-jsonl/otlp-lite 全格式）与 TraceList 摘要补齐 providerId（名称/前缀回查）与 token（respPayload usage：OpenAI/Anthropic/Google + 一层嵌套）；根因修复：`proxy/recorder.go` recordUsage 直落 `ProviderID: sel.Provider.ID`，recordNoKeyFailure 增 providerID 形参（调用方 forward_retry.go + identity_header_test.go 同步）。
- **第 3 项（生成控制参数）**：`InvokeRequest` 增 TopP/Stop(flexibleStrings，string|[]string)/Seed/MaxTokensSnake(max_tokens 别名)；`normalizeInvokeRequest`（Invoke/InvokeStreamHTTP 入口归一）；`injectGenParams` 按 `targetProtocolFor`（模型 TextProtocol → Protocols 首个文本协议 → openai-compat 缺省）注入四协议各自正确位置；buildInvokeBody 增 proto 形参（3 调用点同步）；model_invoke ToolMeta schema 声明全部新参数。
- **第 4 项（耗尽诊断 + 不可达区分）**：新错误码 `UPSTREAM_UNREACHABLE`(502)；`looksLikeExhaustion`/`enrichExhaustionDetails`/`classifyErrorCategory`/`isUnreachableCategory`/`isGenericExhaustionText`——details 增 keyCount/activeKeyCount/cooldownCount/nextRetryAfterSec（Registry KeyRuntimeState ModelLocks/ModelErrors）/lastError/lastErrorCategory；lastError 优先取本请求 trace 最近一条**非泛化**错误（跳过 recordNoKeyFailure 终态标记，现场 dial 错误不被掩盖）；connection_refused/dns_failure → UPSTREAM_UNREACHABLE。
- **第 5 项（可用性口径统一 + 健康态）**：`isModelAvailable` 单一判定入口（激活态 + FreeHub 就绪态 + Selector 键控），modelDTO/AvailabilityOverview/providerDTO 三处共用；`providerHealth` → ProviderAvailability 增 healthStatus/cooldownKeyCount/nextCooldownResetSec/lastError。
- **第 6 项（桥接 200 错误体归一）**：`detectBridgeErrorEnvelope` 保守两步判定（先错误标记：非空 error/非零 code/status>=400；再成功内容否决：choices/content/candidates/data/output 非空**数组**——Qoder 式 data 对象包装不构成成功内容）→ Invoke 非流式 200 响应归一为 UPSTREAM_ERROR（details 携原 body/traceId/retryAfter）。
- **测试**：新增 `internal/harness/blackbox_reinforce_test.go`（13 个测试函数覆盖 6 项：well-known/root/GET-mcp 协商、usage 形状表、结构化补齐+真实路径 ProviderID、四协议注入+别名集成、分类表+冷却诊断+死端口不可达、口径统一+健康态、10 组信封判定表）。
- **验收**：go build ./... 通过；目标 7 包 -race 全绿；全仓 -race 全绿（CC=C:/msys64/ucrt64/bin/gcc.exe）。

## 2026-12-20 · 审核返工轮（审核员结论：0 P0 / 6 P1 / 5 P2，全部修复）

- **P1-1**：`Service.sem` data race——`acquireSlot` 原无锁读 `s.sem` 且 `releaseSlot` 二次读取（与 `rebuildSemaphore` 竞争 + 跨旧/新 channel 错释放）。改为加锁取局部引用、返回捕获该通道的 `release` 闭包，6 处调用点 `defer release()`。
- **P1-2**：Invoke 4xx/5xx 分支在 `traces.Collect` 之前 return → waiters 永久泄漏 + 丢 traceId/body。Collect 前移到状态判定之前，details 补 `traceId`；`TraceCache` 新增 `Cancel`（幂等注销），三处 `Expect`（pinnedProbeOnce/Invoke/InvokeStreamHTTP）均配 `defer Cancel` 兜底一切早退；http_handler 对 details 合并而非覆盖（保留上游 body）。
- **P1-3**：FreeHub 守卫大小写/空白/精确名绕过——`IsFreeHubProvider`/`FreeHubKind`/`config.IsBridgedAPIType` 统一 ToLower+TrimSpace，且同时拦截 `id=="jethub"/"webhub"` 精确名与前缀变体。
- **P1-4**：Combo `availableModelCount` 传参错位——成员 "prefix/model" 拆出的前缀直接喂 `Selector.IsModelAvailable`（其以真实 provider ID 为键），id != prefix 时恒 0。新增 `resolveComboMemberProviderID`（前缀→ID，ID 兜底），AvailabilityOverview 与 ModelList 两处修复。
- **P1-5**：`modelMatchesProtocol` 空 TextProtocol 默认 openai-compat 误匹配图像/向量模型——增加 textLike 判定（Kind 空/text 且无 ImgProtocol 且 Protocols 无显式非 chat 协议归属）。
- **P1-6**：次级端口启动失败后 `harnessPortCur` 失同步——app.go 移除预赋值（只在监听成功后写入），`stopHarnessServerLocked` 归零，`applyHarnessConfig` 允许「port>0 且 harnessSrv==nil」热重试。
- **P2-1**：MCP——initialize 会话头按解析 method 签发；空批处理 -32600；单条/批成员严格 `jsonrpc=="2.0"`；未知方法通知不响应；resources/read 失败/未知资源 → JSON-RPC error -32002。
- **P2-2**：`X-TinyLab-Trace-Id` 响应头（setUpstreamIdentityHeaders + pinnedFinalize + CORS expose）；combo TraceID 取最后一跳成功者（pickTraceRecord）。
- **P2-3**：`buildMultipartEditBody` 按真实 data URL MIME 设置 part Content-Type/扩展名（decodeDataURLWithMime + mimeExt）；FreeHub 能力探测改走进程内 proxy（probeCapabilityFreeHub，与 model_invoke 同链路，不直连上游不弹窗）。
- **P2-4**：ProviderUpdate 校验 BaseURL http(s)://；ProviderDelete 同步清理 manualPins+QuotaTracker（与 key_delete 同口径）；processing 条目 ReqPayload 过 RedactBodyForTrace（红线 4 对齐）；非钉选 Invoke 从 trace 回填实际 KeyID；本文档指纹位数 8→12 对齐代码。
- **P2-5 测试**：新增 `internal/harness/rework_regression_test.go`（P1-1 race/P1-2 泄漏与 details/P1-3 变体/P1-5 过滤/MCP 细节）、`internal/app/harness_port_retry_test.go`（P1-6 热重试）、`model_modality_test.go` 增补 P1-4 combo 断言（审核意见指定文件）。
- **验收**：go build ./... 通过；目标包 -race 全绿；全仓 -race 全绿（race 需 CC=C:/msys64/ucrt64/bin/gcc.exe——默认 CC 指向含空格路径 cl.exe，cgo 无法执行）。

## 2026-12-20 · 首版落地

- Harness AI 友好可用性管理端口首版：internal/harness 六文件 + 5 验收测试套件 + proxy/app/config/api 接线（详见 docs/changelog/PROJECT_MAP.md 同日条目）。

