# TinyLab 智能助手系统基座架构（基于 Harness API）

> **最后核对（2027-01-01，Phase 5 独立终审 `PASS` 封板）：** 零依赖离线制作记录指南 `docs/pet-creation-guide/` 与 `.github/workflows/pages.yml`（精准发布至 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`，未进入 `//go:embed`）通过独立终审并收口全部 3 P2（源码摘录闭合、`arpg-8dir` 停步防闪帧、Pages 资产按引用精简）。过程叙述见 docs/changelog/assistant-architecture.md。

## 1. 定位与设计原则

`internal/assistant/` 是 TinyLab 进程内统一的**智能助手系统基座**，面向多端复用（Desktop Pet 高优先级对话 Modal 是主消费者；CLI、自动化编排等可直接复用同一核心引擎）：

- **零第三方依赖**：纯 Go 标准库 + TinyLab 内部包（无数据库、无外部 Agent SDK）。
- **零手工硬编码能力**：通过 `HarnessToolProvider` 动态读取 `harness.Service.Schema()`，自动映射全部 81 个 Harness 工具与 17 个 MCP 资源；未来 Harness 新增工具自动发现并按 REST 方法落入 fail-safe 风险级别。
- **继承全部 Harness 安全红线**：进程内直调 `harness.Service.CallToolContext`，无明文 API Key 泄露、FreeHub 写操作恒 403、并发限流、媒体净化与 `harness.readOnly` 守卫全部自动生效。
- **进程内直调 Proxy 推理**：`ProxyLLMClient` 经 `proxy.Handler.ChatCompletions` + 流式 `ResponseWriter` 进程内零跳调用 TinyLab 任意已配置模型（Provider / Combo / QuickSlot / FreeHub / LocalEngine），自动复用轮转、故障转移、用量统计与 Trace。

## 2. 7 大核心扩展接口（`internal/assistant/`）

| 接口 | 文件 | 职责与未来扩展示例 |
|---|---|---|
| `ToolProvider` | `types.go` / `registry.go` | 能力提供者插件（内置 `HarnessToolProvider` 与按 Pet 实例按需叠加的 `WebSearchToolProvider`；未来可注册 Notes、Download、Gallery、外部 MCP 客户端、自定义工作流） |
| `ResourceProvider` | `types.go` / `registry.go` | URI 寻址只读资源提供者（内置 `HarnessToolProvider` 映射 `tinylab://*`；`CloneFiltered(false)` 时随 Harness 一并剥离） |
| `ContextProvider` | `types.go` / `exposure.go` / `pet_profile.go` | 按 Priority 组装系统提示词片段（内置 `CoreInstructionContextProvider` Priority 10、`PetPersonaContextProvider` Priority 15 随机 8-hex 围栏记忆、`CatalogContextProvider` Priority 20、`AttachedSessionLogContextProvider` Priority 45） |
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
| `/api/assistant/capabilities` | `GET` | 返回 `CatalogSnapshot`（支持可选 `?petInstanceId=<id>` 按实例裁剪可见工具、资源与 `advancedModeAvailable`） |
| `/api/assistant/sessions` | `GET` / `POST` | 列出 / 创建会话（支持 `?petInstanceId=<id>` 过滤；`POST` body 支持 `petInstanceId`，`"default"` 兼容历史 `""` 会话；复用已有 ID 跨 Pet 冲突返回 `400`） |
| `/api/assistant/sessions/{id}` | `GET` / `DELETE` | 读取会话详情（含轻量 `attachedContext` 摘要与 `petInstanceId`，不含正文） / 重置删除会话（同步清理内存 `SessionLog`） |
| `/api/assistant/sessions/{id}/log` | `GET` | 读取会话完整步级执行日志（`format=json` 默认或 `format=markdown`；重启后内存为空时自动降级重建并标记 `partial: true`，严格 owner 隔离） |
| `/api/assistant/sessions/{id}/log/save` | `POST` | 将会话完整日志原子导出至 `{configDir}/session-logs/session-<YYYYMMDD-HHMMSS>-<shortId>.md`，响应仅返回相对路径与字节数，绝不泄露宿主机绝对路径 |
| `/api/assistant/sessions/{id}/analyze` | `POST` | 使用当前选中模型新建隔离诊断会话并挂载源会话脱敏日志上下文（继承源 `petInstanceId`，若显式传值冲突返回 `400`；随机 8-hex 围栏防注入、强制 `tiered`/`read-only` 且禁用 `AdvancedMode`、不自动发问） |
| `/api/assistant/runs` | `POST` | 启动多步运行并返回 `text/event-stream` SSE（支持 `petInstanceId`；跨 Pet 会话冲突返回 `400`；未授权 Harness 实例请求 `advancedMode: true` 返回 `403`；豁免全局 1 MiB body 限流，独立施加 24 MiB `MaxBytesReader` 返回 413；支持最多 4 张图片 `images[]` 与纯图片消息；豁免 WriteTimeout，20s keepalive），事件类型：`run_start`、`user_message`、`step_start`、`thinking_delta`、`text_delta`、`tool_call_start`、`approval_required`、`approval_resolved`、`tool_call_result`、`domains_updated`、`run_done`、`error` |
| `/api/assistant/media/{mediaId}` | `GET` | 读取归属当前 `owner.Middleware` 的持久化图片附件（严格 UUID v4 校验、防跨 owner IDOR 返回 404，响应头含白名单 `Content-Type`、`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Cache-Control: private, max-age=3600`） |
| `/api/assistant/runs/{runId}/approvals/{approvalId}` | `POST` | 提交审批 `{approved: bool, reason?: string, nonce?: string}`（4 层防自审批守卫：拒 Bearer、校验同源 Origin、校验 UI session/token、校验 `uiConfirmNonce`） |
| `/api/assistant/runs/{runId}/cancel` | `POST` | 中止运行中的 Run（按 owner 校验归属） |

## 6. Desktop Pet 多悬浮对话窗（`pet-chat.js` / `pet-chat.css`）

原单例对话 Modal 已重构为 **`PetChatManager` + `PetChatWindow` 多悬浮可拖动对话窗架构**（共享 `#pet-chat-windows-root`，`pointer-events: none`），在含/不含 `-tags playground` 的全部构建变体中均可独立运行并保持旧门面函数 100% 向后兼容：

- **交互形态**：支持同时打开多只 Pet 的独立对话窗（首次错开 `36px` 阶梯定位），标题栏展示对应 Pet 迷你头像/昵称、`Web`/`Harness` 能力徽标、独立模型胶囊（点击仅 `PATCH /api/pet/instances/{id}` 更新该实例，绝不覆盖全局或其他实例）、窗口磨砂透明度滑条、宽屏展开钮、最小化/折叠钮与关闭钮；支持标题栏拖动定位（记忆坐标 `localStorage`）、右下角缩放尺寸（最小 `360×420`）与点击置顶。
- **DOM 隔离与严格层级阶梯**：窗口实例内部禁止使用重复 `#pet-chat-*` ID，统一采用 `data-role` + `this.refs`；全局捕获期 `Escape` 监听器仅在 Manager 注册一次（仅最后一个窗口关闭时触发 `'close'` 事件通知 `pet-overlay.js` 解除停靠）。层级阶梯：`pet-overlay-root (45) < #modal-overlay (50) < .pet-context-menu (1200) < .pet-chat-window (基础 9200，焦点归一化上限 9350) < .pet-overlay-root.pet-chat-docked (9400) < .pet-chat-caps-overlay (9450) < .pet-chat-log-overlay (9455) < .pet-chat-lightbox (9460) < .pet-chat-adv-confirm-overlay (9470) < .pet-chat-yolo-confirm-overlay (9472) < .pet-chat-secret-confirm-overlay (9475) < .pet-model-picker-overlay (9500) < .pet-context-menu.pet-chat-docked-menu (9600) < #login-overlay (9999) < #harness-approval-layer (12000) < #native-picker-blocker (2147483646)`。
- **10 大既有特性零回归**：Markdown/GFM/KaTeX/Highlight.js 复制与 DOMPurify、每窗独立五槽位 50ms 节流增量更新、多模态 4 图粘贴/选图/拖放/压缩/拒 SVG/灯箱缩放平移、Advanced Mode（受全局 + 实例 `harnessEnabled` 双门控）与 `uiConfirmNonce`、YOLO Mode（受实例 `harnessEnabled` 门控）、Simple Mode、Secret Vault 7 组正则脱敏与三态确认弹窗、SessionLog `TRACE`/`DIAG`/导出/诊断/`textContent` 预览与 `previewSeq` 竞态隔离、Manager 合流去抖自动刷新主界面（保护 Free Hub）、以及 per-window `runSeq`/`loadSeq` 异步竞态保护。

## 7. 桌面宠物视觉伴侣模块（`internal/pet/` + `web/static/pet-kit/` + `web/static/pet/`）

桌面宠物作为 `internal/assistant/` 的纯窗内视觉伴侣，采用纯 Go 零 CGO、零数据库、零前端框架与零依赖原生 JS 内核实现：

- **配置与平滑迁移（`internal/config/`）**：`Config.Pet`（`PetConfig`）包含 `enabled`（默认 `false`）、`visible`（`*bool`，默认 `true`）、`stageMode`（`"ground"` | `"free2d"`，默认 `"ground"`）、`social`（`autonomousEnabled` 默认 `false`、`cooldownSec` `[30,3600]` 默认 `120`、`maxTurns` `[2,6]` 默认 `3`、`memoryCompactAt` `[6,32]` 默认 `12`）、`instances[]`（最多 12 只，含 `id`/`petId`/`name`/`enabled`/`isPrimary`/`size`/`model`/`personaPrompt`/`traits`/`webSearchEnabled`/`harnessEnabled`/`combatArchetype`/`position`）与 `customPets[]`；顶层 `petId`/`model`/`size` 始终与唯一主实例双向镜像，旧单 Pet 配置自动迁移至 `instances[0]`（`id: "default"`, `isPrimary: true`, `harnessEnabled: true`）；已退役的 `pet.outsideWindow`/`pet.anchor` 经 `persistence.go::deprecatedFieldPaths` Pattern B 自动剥离迁移。
- **Per-Pet 状态归约与实时推送（`internal/pet/service.go`）**：`internal/api/router.go` 通过 `assistant.Engine.AddEventObserver` 将 `ev.PetInstanceID` 对应的 `run_start` / `approval_required` / `approval_resolved` / `run_done` / `error` 事件派发给 `pet.Service` 的按实例 tracker（`OnRunStartInstance`/`OnApprovalPendingInstance`/`OnApprovalResolvedInstance`/`OnRunEndInstance`）。纯函数 `ReduceBaseAnimation` 严格按优先级归约：`waiting` > `running` > `activeAction` > `failed` > `review` > `waving` > `idle`；`Snapshot.InstanceStates` 输出每实例状态，顶层既有字段继续镜像主实例；`/api/pet/{wake,action,ack}` 支持可选 `instanceId`（空路由至主实例）。`/api/pet/*` 全路由统一受管理面 `authMW` 保护。
- **资产存储、v3 扩展透传、导出与精简记忆（`internal/pet/{builtin,store,memory}.go`）**：唯一默认内置宠为 `builtin-neko-ojousama`（4 图集 `kind: "bundle"`，`app.go` 启动期注入 `web.Static` 子 FS，经 `/api/pet/assets/builtin-neko-ojousama/{fileName}` 白名单只读服务；旧 ID `builtin-tinylab`/`builtin-neko` 由 `config/defaults.go::normalizeBuiltinPetID` 自动迁移），自定义资产存于 `{configDir}/pets/custom/`；`ReadManifestExtras` 与 `BuiltinManifestExtras` 均经白名单暴露 `schemaVersion`/`description`/`locomotion`/`persona`/`stats`/`combat`/`skills`/`puzzle`/`rpg`（防符号链接/越界/非白名单泄露）；`GET /api/pet/export/{id}` 支持导出内置宠、自定义多图集 bundle（平铺文件还原原始相对路径）及自定义栅格单图（自动生成最小 `pet.json`；SVG 单图安全拒绝），保证导出→再导入闭环；`POST /api/pet/open-guide` 仅打开硬编码 GitHub Pages 指南 URL（忽略客户端输入）；`MemoryStore` 将单实例关系表与精简回忆以 `fsutil.AtomicWrite`（`0600`）落盘至 `{petsDir}/memory/<instanceId>.json`（regex 校验 + 硬上限 `16 KiB` 自动裁旧），暴露 `GET/PUT /api/pet/instances/{id}/memory` 与 `POST /api/pet/instances/{id}/memory/reset`；`POST/PATCH/DELETE /api/pet/instances*` 维护多实例 CRUD（删除自定义外观自动将所有引用实例回退至 `builtin-neko-ojousama`）。
- **解耦内核与窗内多 Pet 碰撞舞台（`web/static/pet-kit/` + `web/static/pet/`）**：`pet-kit`（v0.5.0）为零外部依赖、零 TinyLab 耦合、支持 Browser/Node 双环境且可整体复制到孤立目录独立运行的共享底座，覆盖 `pet-runtime.js`（含 `locomotion` 清洗与 2D 全形态回退链）/`actor-world.js`/`render2d.js`/`ai-brain.js`/`input-core.js`/`combat-core.js`（同时驱动桌面多 Pet 社交舞台、`PetFighter` 街机格斗与 `PetBeatEmUp` 2.5D 清版闯关）；`web/static/pet/pet-social-host.js` 为 TinyLab 宿主适配器（非流式 `/v1/chat/completions` + `/api/pet/instances/{id}/memory*`）；`pet-overlay.js` 重构为 `#tinylab-pet-stage`（`pointer-events: none`）单一 rAF 多 Pet 统一物理碰撞舞台（每宠独立 `<canvas class="pet-actor-canvas">` 经 `SpriteClock` + `Render2D.drawPetFrame` 统一渲染、`ActorWorld` 防穿透推挤与 `ground`/`free2d` 切换、HTML `textContent` 防 XSS 气泡、独立单击/双击 `PetChat.toggleForPet(id)`/7 项右键菜单、隐藏停帧与 `abort()`）；`settings_pet.js` 升级为 4 持久容器隔离的多实例/自治社交/性格/权限/记忆重置管理中心（独立二次确认 `.pet-confirm-overlay` 不覆盖 `#modal-overlay`，抗高频 SSE 草稿保护）；`pet-authoring-skill.js` 升级至 `3.1.0`，覆盖 4 图集、`locomotion` 规范与 QA/打包流程。
- **Assistant Demo 7+1 全形态测试台（`web/static/assistant-demo.js`）**：两级下拉 `ADEMO_TYPES` 覆盖 **Scroller**（`Platformer` / `RunAndGun` / `BeatEmUp` / `SideSTG`）、**Topdown**（`ARPG` / `VertSTG` / `Survivor`）与 **Isometric**（`Tactic`）共 8 种形态。并行拉取 `/api/pet/state` + `GET /api/pet/manifest/{id}` 消费 `locomotion`（`facingPolicies`、`symmetricMirror`、`projectileStyle`），缺失时安全回退默认策略且过滤原型污染键；按 URL 去重缓存多图集并用基准 `defaultAnimation`/`idle` 帧尺寸驱动碰撞箱、渲染时以脚底中心 `(footX, footY)` 按世界像素比例锚定绘制（`192×208` → `256×256` 宽格零跳动）；`EVENT_ALIASES` 双向兼容连字符与下划线命名；`ademoShouldMirror` 仅在 `facing === -1`、非 `lock-right`/`lock-up`、且非原生左向（不在 `leftNativeAnimations` 且不以 `-left`/`_left` 结尾）时执行水平镜像。物理与行为：`Platformer` 地面下蹲（碰撞箱缩 35% 且头顶受阻不起身）/`K` 或双击冲刺/`L` 站蹲防御；`RunAndGun` 8 向瞄准（`aim-right`/`aim-up`/`aim-diag-up`/`aim-diag-down`/`crouch-shoot`）与玫瑰魔法弹连射；`BeatEmUp` 2.5D `(x, z, y)` 移动与 `lock-lr-on-z` 锁朝向 + 高度感知阴影；`SideSTG` `lock-right` 恒朝右向右 3 路弹幕；`ARPG` 8 向归一化移动（不受鼠标覆盖）与停步保持末朝向（优先 `idle-*`，否则定格末向第 0 帧）+ 多向攻击/冲刺/防御；`VertSTG` `lock-up` 恒背朝上向上 3 路弹幕；`Survivor` 鼠标悬停驱动镜像与向光标射击；`Tactic` 10×10 标准 2:1 等距菱形网格 + 8 向 A* 寻路（避障防斜穿、停步保持末朝向）+ 方向键逐格步进。弹幕（上限 48）与火花（上限 64）池在切换形态与 `cleanupAssistantDemo` 时清空，HUD 实时展示 `mode`/`policy`/`state`/`[mirror]`/`[fallback]`/`[hold]`/`event`/`facing`/`ground`/`crouch`/`aim`/`proj`。

- **交互式制作记录指南（`docs/pet-creation-guide/` + `.github/workflows/pages.yml`，严禁 embed）**：零外部 CDN/零 `fetch`/零 `getImageData` 的 6 段式纯原生静态页（`index.html`/`guide.css`/`guide.js`/`data.js`/`scripts/build_guide_data.py`/`assets/final/`），完整还原 `Neko Ojousama v3` 从 Tier 1 单图到 4 图集 62 动画 3.36 MiB 成品包的真实 55 步（17 次退回）过程与内置 Canvas 2D 全形态预览器；经 GitHub Pages 自动部署至 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`，与 `POST /api/pet/open-guide` 硬编码常量严格一致。

## 8. 变更维护清单

| 变更 | 同步点 |
|---|---|
| 新增 Harness 工具/资源 | `HarnessToolProvider` 自动同步；运行 `go test ./internal/assistant/...`（`TestHarnessProviderCoversAllHarnessTools` 守卫） |
| 新增非 Harness 能力域 | 实现 `ToolProvider`/`ResourceProvider` 并在 `internal/api/router.go` 注册到 `astReg` |
| 新增暴露策略 / 审批策略 / Hook | `exposure.go` / `policy.go` / `hooks.go` + 本文 §2–§4 |
| 修改配置字段 | `internal/config/types.go` + `persistence.go` + `internal/api/settings/register.go` + `docs/config-registry-state-architecture.md` |
| 修改 Advanced Mode 本地工具与管控 | `internal/assistant/localtools/*` + `internal/config/{types,defaults,paths}.go` + `internal/harness/batch3_system.go` + `internal/api/settings/register.go` + `internal/api/assistant/{handler,advanced_mode_test}.go` + `web/static/settings/settings_pet.js` + `web/static/pet/pet-chat.{js,css}` + `web/settings-assistant-modal.test.js` |
| 修改 Desktop Pet 对话 Modal | `web/static/pet/pet-chat.{js,css}` + `pet-overlay.js` + `pet-engine.js` + `web/static/i18n.js` + `web/pet-chat.test.js` + `web/pet-engine-dblclick.test.js` |
| 修改桌面宠物与 `pet-kit` 内核 | `internal/pet/*` + `internal/api/pet/*` + `web/static/pet-kit/*` + `web/static/pet/*` + `web/static/settings/settings_pet.js` + `web/{pet-kit-core,pet-kit-social,pet-kit-fighter,pet-kit-brawler,pet-kit-portable,desktop-pet}.test.js` + 本文 §7 + `PROJECT_MAP.md` |
| 修改 Assistant Demo 7+1 测试台 | `web/static/assistant-demo.js` + `web/static/style-demo.css` + `web/static/i18n.js` + `web/static/shortcut-hints.js` + `web/assistant-demo.test.js` + 本文 §7 + `PROJECT_MAP.md` |
| 修改 Pet 离线制作记录指南 / Pages | `docs/pet-creation-guide/{index.html,guide.css,guide.js,data.js,log.json}` + `scripts/build_guide_data.py` + `.github/workflows/pages.yml`（严禁 embed）+ 本文 §7 + `PROJECT_MAP.md` |
