# TinyLab 智能助手系统基座架构（基于 Harness API）

> **最后核对（2026-12-25，智能助手基座重建 + Playground Normal Assistant 测试台 + 旧桌面小精灵移除）：** 重建 `internal/assistant/` 与 `internal/api/assistant/` 为基于 Harness API 的可扩展智能助手系统基座（动态覆盖全部 44 个 Harness 工具 + 10 资源、混合分层暴露、分级审批门控、进程内流式 Tool-Calling、可插拔 Hook/Context/Tool/Resource/Policy/Exposure/Session 接口），并在 Playground Normal 模式 `Window Setup` 行右对齐接入 Assistant 切换开关（强制单窗 + 仅保留 Select Model + 主界面工具时间线与交互审批卡片）；同步移除旧桌面小精灵窗口（`host_webview_pet.go`、`internal/petstate/`、`sprite-pet.*`）并保留 `/api/assistant/sheet-*` 与 `assistant.actions`/`presets` 供 Demo 测试台使用。

## 1. 定位与设计原则

`internal/assistant/` 是 TinyLab 进程内统一的**智能助手系统基座**，面向多端复用（Playground 测试台是首个消费者；未来重建版桌面小精灵、CLI、自动化编排等可直接复用同一核心引擎）：

- **零第三方依赖**：纯 Go 标准库 + TinyLab 内部包（无数据库、无外部 Agent SDK）。
- **零手工硬编码能力**：通过 `HarnessToolProvider` 动态读取 `harness.Service.Schema()`，自动映射全部 44 个 Harness 工具与 10 个 MCP 资源；未来 Harness 新增工具自动发现并按 REST 方法落入 fail-safe 风险级别。
- **继承全部 Harness 安全红线**：进程内直调 `harness.Service.CallToolContext`，无明文 API Key 泄露、FreeHub 写操作恒 403、并发限流、媒体净化与 `harness.readOnly` 守卫全部自动生效。
- **进程内直调 Proxy 推理**：`ProxyLLMClient` 经 `proxy.Handler.ChatCompletions` + 流式 `ResponseWriter` 进程内零跳调用 TinyLab 任意已配置模型（Provider / Combo / QuickSlot / FreeHub / LocalEngine），自动复用轮转、故障转移、用量统计与 Trace。

## 2. 7 大核心扩展接口（`internal/assistant/`）

| 接口 | 文件 | 职责与未来扩展示例 |
|---|---|---|
| `ToolProvider` | `types.go` / `registry.go` | 能力提供者插件（内置 `HarnessToolProvider`；未来可注册 Notes、Download、Gallery、外部 MCP 客户端、自定义工作流） |
| `ResourceProvider` | `types.go` / `registry.go` | URI 寻址只读资源提供者（内置 `HarnessToolProvider` 映射 `tinylab://*`） |
| `ContextProvider` | `types.go` / `exposure.go` | 按 Priority 组装系统提示词片段（内置 `CoreInstructionContextProvider` + `CatalogContextProvider`；未来可插拔长期记忆、技能 Playbook、工作区状态） |
| `ExposureStrategy` | `exposure.go` | 控制发送给模型的 `tools[]` 与能力目录提示词：内置 `hybrid`（默认）、`full`、`progressive` |
| `PolicyEngine` | `policy.go` | 按 `RiskLevel`（`read`/`action`/`write`/`destructive`）裁决 `allow` / `require_approval` / `deny`：内置 `tiered`（默认）、`auto`、`read-only` |
| `Hook` | `hooks.go` | 生命周期中间件（`BeforeTurn`/`BeforeToolCall`/`AfterToolCall`/`AfterTurn`）：内置 `AuditLogHook`、`ResultBudgetHook`；未来可挂桌面小精灵动画同步、Token 预算、自动记忆归纳 |
| `SessionStore` / `LLMClient` | `session.go` / `llm_proxy.go` | 会话存储（内置 LRU 64 内存存储）与推理客户端（内置 `ProxyLLMClient`） |

## 3. 混合分层暴露（`exposure.go`）

默认策略 `hybrid` 在节省上下文 Token 与一步直达之间取得平衡：

1. **8 个高频只读核心工具直出**：`availability_overview`、`model_list`、`provider_list`、`combo_list`、`quickslot_list`、`engine_list`、`freehub_balance`、`trace_list`。
2. **3 个基座元工具常驻**：
   - `assistant_discover_capabilities(domain?, query?)`：返回匹配能力的完整 JSON Schema，并在当前会话 `ActiveDomains` 中激活对应领域，使下一轮 LLM 可直接以原生函数名调用该领域全部工具；
   - `assistant_invoke_capability(name, arguments)`：万能直调桥，**严格经由同一套 `executeRegisteredTool` 管线**（绝不绕过 `PolicyEngine` / `ApprovalBroker` / `Hooks`）；
   - `assistant_read_resource(uri)`：读取已注册只读资源（经 `harness.Service.ReadResource` 共享实现）。
3. **动态领域展开**：`ActiveDomains` 中已激活领域的全部工具自动加入后续步骤的 `tools[]`。

## 4. 分级审批门控（`policy.go` + `approval.go`）

- `read`（所有 `GET` 工具与元工具）与 `action`（`model_probe`/`model_invoke`/`freehub_claim`/`freehub_claim_all`）：默认 `allow` 自动放行。
- `write`（创建/更新/重排/本地引擎启停）与 `destructive`（所有 `DELETE` 工具）：默认 `require_approval`。
- 运行中命中 `require_approval` 时，引擎通过 `ApprovalBroker.Wait` 挂起当前步骤并发出 `approval_required` SSE 事件；客户端提交 `POST /api/assistant/runs/{runId}/approvals/{approvalId}` 恢复执行或将拒绝结果回传模型。取消或超时均安全释放，不泄漏 goroutine。

## 5. HTTP / SSE 协议（`internal/api/assistant/`）

挂载于 `/api/assistant`（受管理面 `authMW` 与 `owner.Middleware` 保护）：

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/assistant/capabilities` | `GET` | 返回 `CatalogSnapshot`（domains/tools/resources/strategy/policy/harnessReadOnly） |
| `/api/assistant/sessions` | `GET` / `POST` | 列出 / 创建会话 |
| `/api/assistant/sessions/{id}` | `GET` / `DELETE` | 读取会话详情 / 重置删除会话 |
| `/api/assistant/runs` | `POST` | 启动多步运行并返回 `text/event-stream` SSE（豁免 WriteTimeout，20s keepalive），事件类型：`run_start`、`step_start`、`thinking_delta`、`text_delta`、`tool_call_start`、`approval_required`、`approval_resolved`、`tool_call_result`、`domains_updated`、`run_done`、`error` |
| `/api/assistant/runs/{runId}/approvals/{approvalId}` | `POST` | 提交审批 `{approved: bool, reason?: string}` |
| `/api/assistant/runs/{runId}/cancel` | `POST` | 中止运行中的 Run |
| `/api/assistant/sheet-preview*` / `/sheet-image/{name}` | `POST` / `GET` | 保留的精灵图预览/服务接口（供 Demo 测试台与 Survivor 游戏插件使用） |

## 6. Playground Normal 模式测试台（`pg-assistant.js`）

- 位置：Playground 右侧边栏 Normal 模式顶部 `Window Setup` 标题行右对齐 `Assistant` 切换开关。
- 开启行为：记录当前分屏数并强制切换为单窗口全宽（隐藏分屏控制与左侧 Recent Requests 栏，锁定 `Ctrl+1..4`/`Shift+1..4`），右侧边栏下方**仅保留 `Select Model`**。
- 主界面能力：欢迎页示例指令、顶部可点击能力目录徽标（弹窗查看全部 44 项能力与风险标注）、流式思考折叠区、工具调用步骤卡片（参数/结果 JSON 折叠 + 状态色 + 耗时）、内联审批卡片（批准/拒绝 + 理由输入）。

## 7. 变更维护清单

| 变更 | 同步点 |
|---|---|
| 新增 Harness 工具/资源 | `HarnessToolProvider` 自动同步；运行 `go test ./internal/assistant/...`（`TestHarnessProviderCoversAllHarnessTools` 守卫） |
| 新增非 Harness 能力域 | 实现 `ToolProvider`/`ResourceProvider` 并在 `internal/api/router.go` 注册到 `astReg` |
| 新增暴露策略 / 审批策略 / Hook | `exposure.go` / `policy.go` / `hooks.go` + 本文 §2–§4 |
| 修改配置字段 | `internal/config/types.go` + `persistence.go` + `internal/api/settings/register.go` + `docs/config-registry-state-architecture.md` |
| 修改 Playground Assistant UI | `web/playground/static-pg/playground/pg-assistant.js` + `pg-ui.js` + `playground.css` + `web/static/i18n.js` + `web/pg-assistant.test.js` + `docs/playground-architecture.md` |
