# TinyLab 智能助手系统基座架构（基于 Harness API）

> **最后核对（2026-12-27，轻量运行时护栏 1–6 项）：** 在 `internal/assistant/` 新增纯 Go 标准库轻量运行时护栏（`guards.go`、`toolclear.go`、`watchdog.go`、`guards_test.go`），覆盖：① 轻量 `repair`（`parseToolArgs` Markdown code fence 剥离 + 状态机安全去尾逗号 + 显式 `INVALID_TOOL_ARGS` 重试报错 + 精确唯一大小写/`-`/`_` 工具名归一化且严格经过策略与审批管线）、② per-Run `repeatcall` 重复调用指纹熔断（剥离易变时间字段，连续 5 次同参同结果即熔断）、③ Wire 层只读 `toolclear`（保留最近 3 条与 `< 1 KiB` 工具结果，总节省 `< 2 KiB` 时跳过，绝不修改 `sess.Messages` 与 `SessionLog`）、④ `reasoningloop` 思考逐字复读检测（32 KiB 窗口、200B 回搜、≥ 4000B 跨度且 ≥ 4 遍即取消 `stepCtx`）、⑤ `watchdog` + `userwait`（首字超时远程 `180s`/本地 `10m`、流式增量空闲超时 `90s`，审批等待期间暂停计时且无 goroutine 泄漏）、⑥ `runaway` 工具参数流退化截断（尾部 16 KiB 周期 `1..256` 短串重复即中断并返回 `ErrRunawayToolArgs`）。同时完整保留既有 SessionLog（`46d6f54`）与 Advanced Mode（`8f4c91e`）全部安全护栏。

## 1. 定位与设计原则

`internal/assistant/` 是 TinyLab 进程内统一的**智能助手系统基座**，面向多端复用（Desktop Pet 高优先级对话 Modal 是主消费者；CLI、自动化编排等可直接复用同一核心引擎）：

- **零第三方依赖**：纯 Go 标准库 + TinyLab 内部包（无数据库、无外部 Agent SDK）。
- **零手工硬编码能力**：通过 `HarnessToolProvider` 动态读取 `harness.Service.Schema()`，自动映射全部 81 个 Harness 工具与 17 个 MCP 资源；未来 Harness 新增工具自动发现并按 REST 方法落入 fail-safe 风险级别。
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
| `SessionStore` / `LLMClient` | `session.go` / `llm_proxy.go` | 会话存储（生产默认原子写 `FileSessionStore`：`{configDir}/assistant-sessions.json`，兼容 `.tmp` 崩溃恢复与 `.corrupt` 降级，保留最近 64 会话 / 120 消息，提供脱敏 `FirstMessage` 摘要；另有 `MemorySessionStore` 供纯内存单测）与推理客户端（内置 `ProxyLLMClient`，`source="assistant"`） |

## 3. 混合分层暴露（`exposure.go`）

默认策略 `hybrid` 在节省上下文 Token 与一步直达之间取得平衡：

1. **9 个高频只读核心工具直出**：`availability_overview`、`monitor_snapshot`、`model_list`、`provider_list`、`combo_list`、`quickslot_list`、`engine_list`、`freehub_balance`、`trace_list`。
2. **3 个基座元工具常驻**：
   - `assistant_discover_capabilities(domain?, query?)`：返回匹配能力的完整 JSON Schema，并在当前会话 `ActiveDomains` 中激活对应领域，使下一轮 LLM 可直接以原生函数名调用该领域全部工具；
   - `assistant_invoke_capability(name, arguments)`：万能直调桥，**严格经由同一套 `executeRegisteredTool` 管线**（绝不绕过 `PolicyEngine` / `ApprovalBroker` / `Hooks`）；
   - `assistant_read_resource(uri)`：读取已注册只读资源（经 `harness.Service.ReadResource` 共享实现）。
3. **动态领域展开**：`ActiveDomains` 中已激活领域的全部工具自动加入后续步骤的 `tools[]`。

## 4. 分级审批门控（`policy.go` + `approval.go`）

- `read`（所有 `GET` 工具与元工具）与 `action`（`model_probe`/`model_invoke`/`freehub_claim`/`freehub_claim_all`/`ui_navigate`/`ui_modal`）：默认 `allow` 自动放行。
- `write`（创建/更新/重排/本地引擎启停）与 `destructive`（所有 `DELETE` 工具）：默认 `require_approval`。
- 运行中命中 `require_approval` 时，引擎通过 `userWaitTracker.Begin()` 包裹 `ApprovalBroker.Wait` 挂起当前步骤并发出 `approval_required` SSE 事件，确保审批等待期间不触发流静默看门狗；客户端提交 `POST /api/assistant/runs/{runId}/approvals/{approvalId}` 恢复执行或将拒绝结果回传模型。取消或超时均安全释放，不泄漏 goroutine。

## 4.1 轻量运行时护栏（`guards.go` + `toolclear.go` + `watchdog.go`）

面向本地模型（LocalEngine）与免费模型（FreeHub）的 6 项零依赖运行时保护，全链路保持 `sess.Messages`、`SessionLog` 与 Advanced Mode 策略/审批红线不变：

1. **轻量 `repair`（`guards.go` + `engine.go`）**：`parseToolArgs` 支持剥离首尾 Markdown code fence 与跳过字符串字面量的状态机去尾逗号；不可修复的非对象 JSON 不再静默返回 `{}`，而是直接向模型返回 `INVALID_TOOL_ARGS`（`Retryable: true`）且不触发审批与工具执行。工具名未精确命中时仅做当前 Run 可见集合内的大小写与 `-`/`_` 精确唯一归一化，严禁模糊匹配与自动补参，归一化后完整经过 `PolicyEngine.Evaluate` → `ApprovalBroker.Wait` → `BeforeToolCall`。
2. **`repeatcall` 重复调用熔断（`guards.go` + `engine.go`）**：每 `Engine.Run` 独立实例化 `repeatCallGuard`，对 `(toolName, args, status, normalizedResult)` 生成指纹并递归剥离 `*Ms`/`*At`/`timestamp`/`requestId`/`wallTimeMs`/`durationMs` 等易变字段；连续 `5` 次完全相同即熔断结束 Run，记录错误到 `RunSummary` 与 `SessionLog` 且保留已完成消息。
3. **`toolclear` Wire 层旧大输出清理（`toolclear.go` + `llm_proxy.go`）**：在 `buildWireMessagesWithBudget` 仅对发往上游 LLM 的消息副本执行只读裁剪，保留最近 `3` 条 `role:"tool"` 与 `< 1024B` 短结果；更早大结果替换为固定无诱导占位 `[Earlier tool result cleared to save context window]`（总节省 `< 2048B` 时原样跳过以保护 KV cache），原 `sess.Messages`、落盘 JSON 与 `SessionLog` 字节级不变。
4. **`reasoningloop` 思考复读熔断（`guards.go` + `engine.go`）**：`reasoningLoopDetector` 挂载于 `StreamChat` 的 `ThinkingDelta` 回调（32 KiB 尾部窗口、200B 后缀回搜、每 512B 检查一次），检测到总跨度 ≥ 4000B 且重复 ≥ 4 遍的逐字复读时立即取消 `stepCtx` 并返回 `ErrReasoningLoop`。
5. **`watchdog` + `userwait`（`watchdog.go` + `llm_proxy.go` + `engine.go`）**：`ProxyLLMClient.StreamChat` 采用带空闲计时器的 `select` 接收循环，首字超时远程默认 `180s`（本地模型如 `local/` 放宽至 `10m`）、流式增量空闲超时 `90s`（均支持配置覆盖）；超时取消 `streamCtx` 并等待后台 `ChatCompletions` goroutine 退出确保零泄漏，且在 `userWaitTracker` 活跃期间暂停触发超时。
6. **`runaway` 参数流退化截断（`guards.go` + `llm_proxy.go`）**：`runawayDetector` 嵌入 `streamAccumulator` 的工具参数增量写入路径，每累计 1024 rune 检查尾部 16 KiB 是否完全由周期 `1..256` 的重复短串构成，命中即取消上游流并返回 `ErrRunawayToolArgs`。

## 5. HTTP / SSE 协议（`internal/api/assistant/`）

挂载于 `/api/assistant`（受管理面 `authMW` 与 `owner.Middleware` 保护）：

| 端点 | 方法 | 说明 |
|---|---|---|
| `/api/assistant/capabilities` | `GET` | 返回 `CatalogSnapshot`（domains/tools/resources/strategy/policy/harnessReadOnly） |
| `/api/assistant/sessions` | `GET` / `POST` | 列出 / 创建会话 |
| `/api/assistant/sessions/{id}` | `GET` / `DELETE` | 读取会话详情（含轻量 `attachedContext` 摘要，不含正文） / 重置删除会话（同步清理内存 `SessionLog`） |
| `/api/assistant/sessions/{id}/log` | `GET` | 读取会话完整步级执行日志（`format=json` 默认或 `format=markdown`；重启后内存为空时自动降级重建并标记 `partial: true`，严格 owner 隔离） |
| `/api/assistant/sessions/{id}/log/save` | `POST` | 将会话完整日志原子导出至 `{configDir}/session-logs/session-<YYYYMMDD-HHMMSS>-<shortId>.md`，响应仅返回相对路径与字节数，绝不泄露宿主机绝对路径 |
| `/api/assistant/sessions/{id}/analyze` | `POST` | 使用当前选中模型新建隔离诊断会话并挂载源会话脱敏日志上下文（`AttachedSessionLogContextProvider` 随机 8-hex 围栏防注入、强制 `tiered`/`read-only` 且禁用 `AdvancedMode`、不自动发问） |
| `/api/assistant/runs` | `POST` | 启动多步运行并返回 `text/event-stream` SSE（豁免全局 1 MiB body 限流，独立施加 24 MiB `MaxBytesReader` 返回 413；支持最多 4 张图片 `images[]` 与纯图片消息；豁免 WriteTimeout，20s keepalive），事件类型：`run_start`、`user_message`、`step_start`、`thinking_delta`、`text_delta`、`tool_call_start`、`approval_required`、`approval_resolved`、`tool_call_result`、`domains_updated`、`run_done`、`error` |
| `/api/assistant/media/{mediaId}` | `GET` | 读取归属当前 `owner.Middleware` 的持久化图片附件（严格 UUID v4 校验、防跨 owner IDOR 返回 404，响应头含白名单 `Content-Type`、`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Cache-Control: private, max-age=3600`） |
| `/api/assistant/runs/{runId}/approvals/{approvalId}` | `POST` | 提交审批 `{approved: bool, reason?: string, nonce?: string}`（4 层防自审批守卫：拒 Bearer、校验同源 Origin、校验 UI session/token、校验 `uiConfirmNonce`） |
| `/api/assistant/runs/{runId}/cancel` | `POST` | 中止运行中的 Run（按 owner 校验归属） |
| `/api/assistant/sheet-preview*` / `/sheet-image/{name}` | `POST` / `GET` | 保留的精灵图预览/服务接口（供 Demo 测试台与 Survivor 游戏插件使用） |

## 6. Desktop Pet 高优先级对话 Modal（`pet-chat.js` / `pet-chat.css`）

原 Playground Normal 模式下的 Assistant Mode 已彻底剥离并整合为桌面宠物独立对话 Modal（`#pet-chat-modal-overlay`），在含/不含 `-tags playground` 的全部构建变体中均可独立使用：

- **交互形态**：双击桌面宠物打开/关闭（`230ms` 单双击消抖，拖拽不误触发），右键菜单辅助入口「打开/关闭助手对话」。打开时宠物随机停靠于弹窗四角之一（`top-left` / `top-right` / `bottom-left` / `bottom-right`，严格 clamp 在视口或屏幕工作区边界内），再次双击停靠宠物即可关闭。
- **层级阶梯**：`#modal-overlay (50) < .pet-context-menu (1200) < #pet-chat-modal-overlay (9300) < .pet-overlay-root.pet-chat-docked (9400) < .pet-chat-caps-overlay (9450) < .pet-chat-log-overlay (9455) < .pet-chat-lightbox (9460) < .pet-chat-adv-confirm-overlay (9470) < .pet-chat-secret-confirm-overlay (9475) < .pet-model-picker-overlay (9500) < .pet-context-menu.pet-chat-docked-menu (9600) < #login-overlay (9999) < #harness-approval-layer (12000) < #native-picker-blocker (2147483646)`。
- **Advanced Mode 与背景 Overlay 透明度控制**：顶栏提供 `Advanced` 切换胶囊（后端默认关闭；未启用或处于 SessionLog 诊断会话时自动置灰禁用；首次开启弹出风险确认层 `z-index: 9470`），开启后输入框上方显示当前工作区与策略横幅，审批卡片针对 `local_shell`/`local_edit`/`local_write` 渲染风险徽标（`WRITE`/`DESTRUCTIVE`）、转义等宽命令代码块、工作目录/路径摘要并透传 `uiConfirmNonce`；紧邻 `Advanced` 胶囊旁提供背景 Overlay 透明度滑条（`0–100`，默认 `100`），通过 `--pet-chat-overlay-alpha`、`--pet-chat-overlay-blur` 与 `.is-overlay-clear` 同步线性调节背景遮罩透明度与模糊度（`0%` 完全透明无模糊，便于观察背后页面自动跳转），状态持久化于 `localStorage`（`tinylab_pet_chat_overlay_opacity`）并阻断事件冒泡避免误关弹窗。
- **富文本与多模态能力**：顶部模型胶囊双向同步 `PetConfig.Model` 与 `openPetModelPicker`、能力目录弹层、可折叠持久化历史会话侧栏（`GET/DELETE /api/assistant/sessions*`）、共享 `web/static/md-render.js`（GFM 表格 `.tl-table-wrap`、KaTeX 行内/块级公式、`highlight.js`+FNV-1a/LRU 缓存与 `.tl-code-copy` 复制、零 XSS 与无 `DOMPurify` 安全降级，零 Playground 依赖）、流式局部增量更新与滚底保护、思考折叠区、工具步骤卡片、`ui_navigate`/`ui_modal` 切换提示条、内联审批卡片、底部 `Ctrl+V` 粘贴/拖拽/选图入口（白名单 PNG/JPEG/WebP/GIF、限 4 张、离屏缩放压缩、44×44 预览条、非视觉模型软提示、上游报错保留草稿）、气泡缩略图网格与独立灯箱（滚轮 0.5x–6x、左键拖拽平移、`Esc` 优先关闭灯箱）。
- **SessionLog 完整轨迹、保存与隔离分析（`session_log.go` + `session_log_context.go`）**：默认纯内存有界 LRU（64 会话 / 4 MiB / 256 步，零默认落盘），采集同 Run 去重的系统提示词、TTFT、Provider/KeyName/RequestID、思考、全部元工具/注册工具调用参数与脱敏结果预览、审批耗时与首步错误回滚；会话列表删除按钮旁提供「分析」与「保存」图标按钮——「保存」将完整 Markdown 文档原子落盘至 `{configDir}/session-logs/`，「分析」以当前模型新建诊断会话并挂载防注入围栏日志上下文（仅注入上下文，不自动发问），支持顶部上下文横幅与纯 `textContent` 日志预览弹层（`z-index: 9455`）。
- **多模态媒体外置持久化（`internal/assistant/media.go`）**：图片经四重校验（张数 ≤ 4、MIME 白名单拒绝 SVG、解码前粗估与单张 ≤ 5 MiB/总 ≤ 16 MiB、文件头魔数一致）后，以 `{uuidv4}.{ext}` 原子写入 `{configDir}/assistant-media`（目录 `0700`/文件 `0600`），会话 JSON 仅保存轻量化 `StoredMessage.Attachments` 引用（解耦 OpenAI wire `LLMMessage.MarshalJSON`）；`SaveBatch` 写盘前预占 `inFlight` 引用计数，配合 `FileSessionStore`/`MemorySessionStore` 的启动加载、消息裁剪、LRU 淘汰与删除钩子执行并发安全孤儿 GC；`ProxyLLMClient` 通过 `buildWireMessages` 水合为 OpenAI `image_url` data URL 数组（缺失媒体优雅降级），`logredact` 仅扫描文本字段。
- **窗外模式联动**：`host_pet_window.go` 通过仅进程内可用的 `uibridge` 命令 `internal.pet_chat.toggle` 切换主控制台对话 Modal，经 `ClientToScreen` + DPI 换算 + `pet.PickChatCornerBounds` 将独立透明宠物小窗移动至弹窗四角之一并保持 `HWND_TOPMOST` / `SWP_NOACTIVATE`。

## 7. 桌面宠物视觉伴侣模块（`internal/pet/` + `host_pet_window.go` + `web/static/pet/`）

桌面宠物作为 `internal/assistant/` 的视觉伴侣，采用纯 Go 零 CGO、零数据库、零前端框架实现：

- **配置与持久化（`internal/config/`）**：`Config.Pet`（`PetConfig`，全字段 `omitempty` 向后兼容）包含 `enabled`（默认 `false`）、`visible`（`*bool`，默认 `true`）、`outsideWindow`（默认 `false`）、`petId`（默认 `builtin-tinylab`）、`size`（60–360，默认 180）、`anchor`（脚底中心点 `{x, y}`）与 `customPets[]`。`PATCH /api/settings` 与 `PATCH /api/pet/config` 均采用 presence-aware 局部合并。
- **状态归约与实时推送（`internal/pet/service.go`）**：`internal/api/router.go` 通过 `assistant.Engine.AddEventObserver` 将 `run_start` / `approval_required` / `approval_resolved` / `run_done` / `error` 事件接入 `pet.Service`。纯函数 `ReduceBaseAnimation` 严格按优先级归约：`waiting`（有待审批）> `running`（Assistant 运行中）> `failed`（15s 内未确认错误）> `review`（完成未查看）> `waving`（唤醒打招呼）> `idle`，并通过 `/api/pet/state` 与 `/api/pet/events` SSE 推送快照；提供 `POST /api/pet/wake` 与 `POST /api/pet/ack` 入口。
- **资产存储与导入（`internal/pet/store.go` + `image_dims.go` + `codex_defaults.go`）**：内置两款 SVG 宠物（`builtin-tinylab` / `builtin-neko`），自定义资产存于 `{configDir}/pets/custom/`；支持单图（PNG/APNG/GIF/WebP/SVG/JPEG，上限 64 MiB）及 `.codex-pet` 精灵包（ZIP 上传或本地目录选择，校验 `pet.json`、防路径遍历/符号链接/zip-slip、纯 Go 解析 WebP `VP8X`/`VP8L`/`VP8 ` 与 PNG/GIF/JPEG 尺寸、兼容 192×208 8 列 9 行 Codex 默认契约、原子落盘）。静态资产路由 `GET /api/pet/assets/{id}/{fileName}` 执行严格 UUID 校验、`filepath.Clean`、严格 `Content-Type` + `X-Content-Type-Options: nosniff`，对 SVG 额外施加 `default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; sandbox` CSP。
- **Windows 独立透明 WebView2 窗口（`host_pet_window.go` + `host_pet_stub.go`）**：在 `tray && webview && windows` 变体下，使用独立 Win32 类 `TinyLabPetWindow`（`WS_POPUP | WS_EX_TOPMOST | WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE`、`WM_MOUSEACTIVATE` 返回 `MA_NOACTIVATE`、`DwmExtendFrameIntoClientArea` + `PutDefaultBackgroundColor(0,0,0,0)`）直嵌 `edge.NewChromium()`；与主控制台 `webviews` 注册表彻底解耦（不影响托盘 `hasAnyWebview()`，关控制台不误关，退出应用一并清理）。初始隐藏，待 `/pet-window.html` 通过 `ResizeObserver` 回调 `petFit(w, h)` 后按脚底锚点与最近显示器 `rcWork` 夹紧并 `SW_SHOWNOACTIVATE`；拖拽由 Go 读 `GetCursorPos` 并始终以完整矩形 `SetWindowPos(x, y, cx, cy)` 跨 DPI 定位；支持原生右键菜单（开启控制台/移回窗口内/隐藏宠物）及托盘显示/隐藏切换。
- **前端双模式与三级动画管线（`web/static/pet/`）**：`pet-engine.js` 实现 L1（原生单图/动图 + CSS `pet-bob`，独立窗 `steps(4)` 省电）、L2（`.codex-pet` 清单精灵表 → 动态 `@keyframes` 均匀 `steps(N)` / 非均匀 `step-end` 百分比关键帧，`keyId` 纳入安全清洗与短哈希防碰撞 `animName`）、L3（无清单精灵表 → 离屏 Canvas `keyMagenta` 去边 + 透明沟槽自动切帧 → `ImageBitmap` + `rAF`，参数未变时不中断循环）；支持指针捕获 4px 防抖拖拽、±4px 横向滞回 `running-left`/`running-right`、悬停 `jumping`、实时 `visibilitychange`/`focus`/`pageshow` 可见性恢复，默认忽略 `prefers-reduced-motion`（显式 `respectReducedMotion: true` 才启用）；`pet-window.js` 使用 `scheduleFit()` 同步首试 + `rAF` 校准并按宽高去重；Settings 侧栏提供「桌面宠物」开关与管理弹窗（`settings_pet.js`）。

## 8. 变更维护清单

| 变更 | 同步点 |
|---|---|
| 新增 Harness 工具/资源 | `HarnessToolProvider` 自动同步；运行 `go test ./internal/assistant/...`（`TestHarnessProviderCoversAllHarnessTools` 守卫） |
| 新增非 Harness 能力域 | 实现 `ToolProvider`/`ResourceProvider` 并在 `internal/api/router.go` 注册到 `astReg` |
| 新增暴露策略 / 审批策略 / Hook | `exposure.go` / `policy.go` / `hooks.go` + 本文 §2–§4 |
| 修改配置字段 | `internal/config/types.go` + `persistence.go` + `internal/api/settings/register.go` + `docs/config-registry-state-architecture.md` |
| 修改 Advanced Mode 本地工具与管控 | `internal/assistant/localtools/*` + `internal/config/{types,defaults,paths}.go` + `internal/harness/batch3_system.go` + `internal/api/settings/register.go` + `internal/api/assistant/{handler,advanced_mode_test}.go` + `web/static/settings/settings_modal.js` + `web/static/pet/pet-chat.{js,css}` |
| 修改 Desktop Pet 对话 Modal | `web/static/pet/pet-chat.{js,css}` + `pet-overlay.js` + `pet-window.js` + `pet-engine.js` + `host_pet_window.go` + `web/static/i18n.js` + `web/pet-chat.test.js` + `web/pet-engine-dblclick.test.js` |
| 修改桌面宠物视觉伴侣 | `internal/pet/*` + `internal/api/pet/*` + `host_pet_window.go`/`host_pet_stub.go` + `web/static/pet/*` + `web/static/pet-window.html` + `web/static/settings/settings_pet.js` + `web/desktop-pet.test.js` + 本文 §7 + `PROJECT_MAP.md` |
