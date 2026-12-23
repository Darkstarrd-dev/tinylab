## 2026-12-23 — 统一 `localengine` 网关闭环、单引擎开关与即时模型刷新

- 取消每个本地引擎绑定独立 `prov1`/`prov2` Provider 的设计，统一通过虚拟 Provider `localengine` 暴露为 `localengine/<engineId>`；`syncLocalEngineProvider` 在启动与每次 `Registry.Reload` 时自动同步，`/api/models` 与 `/v1/models` 过滤历史非 `localengine` 的 local-engine 占位 Provider。
- `localengine.Manager` 实现 `proxy.LocalEngineTargetResolver`，网关收到 `localengine/<engineId>` 请求时自动启动对应引擎并按该引擎配置的 `host:port`（及可选 `upstreamModel`）转发。
- `EngineSpec` 新增 `enabled`（默认 true）与 `upstreamModel` 字段；新增 Web UI 单引擎 Toggle 开关与 `PUT /api/local-engines/{id}/enabled`，关闭后从模型列表隐藏并拒绝访问/启动；Playground `pgOpenModelPicker` 每次打开实时拉取 `/api/models`。

## 2026-12-23 — Settings 独立 Local Engine 开关与管理弹窗 + 热更新

- Settings 左侧边栏 `QuickSlot Only` 下方新增 `Local Engine`（文字点击打开独立管理弹窗，Toggle 开关热控 `localEngines.enabled`）；移除 Providers 卡片与 Add Provider 弹窗中的 LocalEngine 耦合。
- `localengine.Manager.ReloadEngines` + `App.applyLocalEnginesConfig` 支持运行期热启用/热重载配置，新增 `/api/local-engines*` 与 Harness `engine_config`/`engine_upsert`/`engine_delete` 实现 API 与 UI 全字段双向同步。

## 2026-12-23 — Local Engine UI 缺陷修复 + Harness AI 使用指南

- 修复 `createProvider` 携带 `engineId` 时 `spec.ProviderID` 被覆盖丢失的绑定 Bug；前端 `local-engine.js` 补齐启停/API 调用错误处理与 alias 去重；`providers-detail.js` 补齐头部 `Local Engine | Base URL` 分隔符与绑定后摘要刷新；`providers.js` 勾选 Local Engine 时同步禁用 Check 按钮。
- Harness 新增 `GET /api/harness/engines/guide`（MCP `engine_guide` / 资源 `tinylab://engines/guide`）、`EngineList` 使用提示及错误 `details.hint`，帮助无文档 AI 智能体自助了解本地引擎用法。

## 2026-12-23 — Local Engine Provider UI 与模型发现

- Provider Detail 复用 Harness engine 控制面，增加绑定、可编辑 API 调用和模型记录；proxy 2xx 回调由 app 持久化，不改变 Manager 启动/停止语义。

## 2026-12-23 — local engine 阶段 7：真实原始 deadline 修复

- 非流式冷启动不再尝试恢复合成 deadline，而是完全保留 http.Server 原 WriteTimeout；EnsureReady 仅受 context budget 限制，流式保留明确清零豁免。

## 2026-12-23 — local engine 阶段 6：deadline 边界修复

- 非流式冷启动不再把原始服务器 WriteTimeout 永久清零；失败、已 ready 非流式和流式成功路径分别恢复原 deadline 或保留流式豁免。

## 2026-12-22 — local engine 阶段 5：复查修复

- 补齐非流式冷启动 deadline 清理、透传 copy 错误记录和 provider_update reload 后的运行时私网权限重算。

## 2026-12-22 — local engine 阶段 4：独立审查修复

- 修复 profile env nil map、singleflight panic 清理、启动进程退出后的 ready 误判、健康后 port probe/所有权检查、同 exclusiveGroup 同端口 forceSwitch、相对 workingDir/requiredPaths 解析和 override/modelId 控制字符校验。
- readOnly 不再阻止已 ready 推理；MCP/REST/STOP 生命周期统一传播 context 与有限预算。测试文档仅保留用户独立 harness 步骤和回填字段。

## 2026-12-22 — local engine 阶段 3：Harness 控制面

- 新增 `internal/harness/engines.go` 的窄接口 `LocalEngineView` 和 6 个共享 Service 方法，REST 与 MCP 共用同一实现；app 在 Manager 实现该接口时注入，未启用控制时保持 nil。
- 新增 `/api/harness/engines*`、MCP `engine_list/engine_status/engine_start/engine_stop/engine_stop_all/engine_logs`、只读资源 `tinylab://engines` 和 `availability_overview.engineState`。
- 启停复用 Manager 的 preflight、exclusiveGroup、singleflight、Job Object 和外部进程保护；readOnly/控制关闭守卫、严格白名单参数、幂等 Stop 和错误语义均有 fake/httptest/TestHelperProcess 测试。
- 同步 `PROJECT_MAP.md`、`docs/harness-architecture.md`、`docs/ai-harness-guide.md` 和 `docs/localengine-test-plan.md`。不触碰 infernix、basalt、8080 或 `C:/Tools/TinyLab`。
