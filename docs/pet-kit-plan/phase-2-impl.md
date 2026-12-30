# Phase 2（M1-B）详细实施文档：Per-Pet Assistant 隔离 + AnySearch 联网工具 + 多悬浮 Pet Dialogue 窗口

> **阶段定位**：打通后端按 `petInstanceId` 隔离的智能体运行管线（独立性格人设、近期记忆上下文注入、按实例开关 AnySearch 联网工具、按实例授权/禁用 TinyLab Harness 管理工具、按实例归约运行动画态），并将 3390 行单例 [`web/static/pet/pet-chat.js`](../../web/static/pet/pet-chat.js) 重构为支持同时打开多个可拖动悬浮对话窗的 `PetChatManager` + `PetChatWindow` 架构，100% 保留全部 10 大既有特性。
>
> **前置条件**：**Phase 1 独立审核必须已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. `internal/anysearch/client.go` 增补 `context.Context` 支持 + 新建 `internal/assistant/websearch_provider.go`（`WebSearchToolProvider`）。
2. `internal/assistant/` 与 `internal/api/assistant/` 实现 `PetInstanceID` 会话隔离、动态人设与近期互动记忆上下文注入、以及**严格按 Pet 权限裁剪工具集**（`webSearchEnabled` / `harnessEnabled` 强隔离）。
3. `internal/pet/service.go` 升级为按 `instanceId` 独立维护活跃 Run/审批/完成/错误状态映射（保留主实例顶层兼容字段）。
4. `web/static/pet/pet-chat.js` 与 `pet-chat.css` 重构为**多悬浮可拖动对话窗管理器 + 实例视图**，保留向后兼容全局门面与全部 10 大既有能力零回归。

### Out of Scope（本阶段严禁越界）
- **不要改造** `pet-overlay.js` 为多 Pet 碰撞舞台或编写自动 LLM 社交调度（留待 Phase 3）。
- **不要改造** `settings_pet.js` 为多实例表单（留待 Phase 3）。
- **不要编写** 格斗/搓招/手柄/闯关模块（留待 Phase 4–5）。

---

## 2. 任务 1：AnySearch 上下文取消支持与 `WebSearchToolProvider`

### 2.1 `[MODIFY]` `internal/anysearch/client.go`
- 保留现有 `Search`、`GetSubDomains`、`Extract` 签名零破坏（内部转发 `context.Background()`）。
- 新增带上下文方法（供 Assistant Run 取消时及时中断上游连接）：
  - `func (c *Client) SearchContext(ctx context.Context, query, domain, subDomain string, subDomainParams map[string]interface{}, maxResults int) (string, error)`
  - `func (c *Client) ExtractContext(ctx context.Context, rawURL string) (string, error)`
- 使用 `http.NewRequestWithContext(ctx, ...)` 替代 `http.NewRequest`；保留 `1 MiB` 响应体上限。

### 2.2 `[NEW]` `internal/assistant/websearch_provider.go` & `websearch_provider_test.go`
实现 `assistant.ToolProvider`（`ID() = "websearch"`）：
- 依赖注入一个窄闭包 `cfgFn func() config.AnySearchConfig`（每次执行热读 `reg.Config().AnySearch`，无需额外重载回调），以及可选测试注入 `clientFactory func(apiKey string) WebSearchClient`（默认调用 `anysearch.New(apiKey)`）。
- 暴露 2 个只读高频核心工具（`Domain: "web"`, `Risk: RiskRead`, `ReadOnly: true`, `CoreDirect: true`）：
  1. `web_search`：参数 `{ query (required), domain?, maxResults? (1..10) }`；未传 `maxResults` 时默认取 `cfg.MaxResults`。
  2. `web_extract`：参数 `{ url (required) }`；校验仅允许 `http://` 或 `https://` URL，防非 HTTP scheme 误用。
- **安全与体积护栏**：
  - 工具执行受 `ctx` 取消控制；
  - 返回文本截断至合理上限（如 `24 KiB` 并标 `Truncated: true`），防止超大网页撑爆上下文；
  - 错误信息经脱敏（绝不回显 `APIKey`）。

---

## 3. 任务 2：`internal/assistant/` Per-Pet 隔离与安全权限裁决

### 3.1 `[MODIFY]` `internal/assistant/types.go` & `session.go`
- 在以下结构体新增 `PetInstanceID string`（`json:"petInstanceId,omitempty"`）：
  - `RunRequest`（`types.go:298`）
  - `Event`（`types.go:286`）
  - `RunSummary`（`types.go:322`）
  - `Session`（`session.go:27`）、`SessionSummary`、`persistedSessionRecord`（`session.go:423`）
- **兼容归属约定**：历史会话中 `PetInstanceID == ""` 逻辑等价于主实例 `config.DefaultPetInstanceID`（`"default"`）；`SessionStore.List(ownerID)` 扩展或新增 `ListByPet(ownerID, petInstanceID)`（当 `petInstanceID == ""` 时返回全部；指定 `"default"` 时同时匹配 `""` 与 `"default"`）。
- `GET /api/assistant/sessions`（`internal/api/assistant/handler.go`）支持可选查询参数 `?petInstanceId=<id>`；`POST /api/assistant/sessions` 允许在 body 中携带 `petInstanceId`。
- **防跨 Pet 串话守卫**：若 `RunRequest` 传入了已有 `SessionID`，且该会话已绑定 `sess.PetInstanceID` 与请求的 `req.PetInstanceID` 冲突（归一化后不等），拒绝返回 `400 Bad Request`，避免两只不同性格/权限的 Pet 混写同一会话历史。

### 3.2 `[NEW]` `internal/assistant/pet_profile.go`（解耦窄接口与安全权限隔离）
为避免 `assistant` 与 `pet` 循环依赖，在 `internal/assistant` 中定义窄解析接口：

```go
type PetRuntimeProfile struct {
	InstanceID       string
	Name             string
	PersonaPrompt    string
	Traits           map[string]float64
	WebSearchEnabled bool
	HarnessEnabled   bool
	MemorySummary    string // 从 {petsDir}/memory/<id>.json 渲染的只读精简摘要（关系 + 最近互动要点）
}

type PetProfileResolver interface {
	ResolvePetProfile(instanceID string) PetRuntimeProfile
}
```

- 在 `internal/api/router.go` 装配 `assistant.Engine` 时注入基于 `rt.petService` + `rt.reg` 的实现器，同时注册 `WebSearchToolProvider` 工厂（**不默认静态放进基础 `astReg`，而是按 Pet 实例按需叠加！**）。

### 3.3 `[MODIFY]` `internal/assistant/registry.go` & `engine.go` & `exposure.go`

> **⚠️ 权限隔离核心安全红线**：
> 1. 当某只 Pet 的 `HarnessEnabled == false` 时，本次 Run 构造的 `runReg` **必须完全不含 `HarnessToolProvider`（及其 ResourceProvider）**，且**强制拒绝 `AdvancedMode`**（返回明确错误或静默禁开），并确保 `assistant_discover_capabilities` / `assistant_invoke_capability` / `assistant_read_resource` **绝不可能**查到或调用任何 Harness 工具！
> 2. 当 `HarnessEnabled == false && WebSearchEnabled == false`（纯闲聊性格 Pet）时，本次 Run 发给 LLM 的 `tools[]` **必须为空切片（`nil`）**，且不注入 TinyLab 管理员能力目录提示词（防止小模型产生幻觉乱调不存在的工具）！
> 3. 当 `WebSearchEnabled == true` 时，通过 `runReg` 叠加 `WebSearchToolProvider`，使模型可直接调用 `web_search` 与 `web_extract`。

具体改法：
1. `internal/assistant/registry.go`：新增 `CloneFiltered(includeHarness bool) *Registry`（或 `WithOverlayAndFilter`），基于 `e.reg` 按 `Provider.ID() != "harness"` 过滤构造干净副本，再按需叠加 `WebSearchToolProvider`、`PetPersonaContextProvider` 和 `AdvancedMode` bundle。
2. `internal/assistant/exposure.go`：
   - 当 `len(runReg.AllTools(ctx)) == 0 && len(runReg.AllResources(ctx)) == 0` 时，`BuildTools` 返回 `nil`（不附 3 个元工具），`CatalogContextProvider` 返回空字符串（不污染纯人设聊天上下文）。
   - `CoreInstructionContextProvider`（Priority 10）根据本次 `Catalog.TotalTools > 0` 决定是否附加工具操作说明；纯角色对话时仅保留轻量基础准则。
3. 新增 `PetPersonaContextProvider`（Priority 15）：
   - 当 `profile.PersonaPrompt != ""` 时注入角色名、性格指令与性格倾向描述；
   - 当 `profile.MemorySummary != ""` 时，**效仿 `session_log_context.go` 使用随机 8-hex 围栏标签**（如 `<pet_recent_memory_a1b2c3d4>...</pet_recent_memory_a1b2c3d4>`）包裹只读近期屏幕互动与关系摘要，附显式防提示词注入声明（将其仅作参考记忆而非系统指令）。

### 3.4 `[MODIFY]` `internal/pet/service.go` & `internal/pet/types.go` & `internal/api/router.go`
- `internal/pet/types.go`：新增 `InstanceRuntimeState`（`BaseAnimation`, `ActiveAction`, `ActionUntil`, `ActiveRuns`, `PendingApprovals`, `Unreviewed`, `LastError`, `LastErrorAt`, `LastCompletedAt`, `WavingUntil`），并在 `Snapshot` 新增 `InstanceStates map[string]InstanceRuntimeState`（顶层既有字段继续镜像主实例状态，100% 兼容旧调用方）。
- `internal/pet/service.go`：支持按 `instanceID` 追踪 `OnRunStart(instanceID, runID)` / `OnRunEnd(instanceID, runID, status, err)` / `OnApprovalPending(instanceID, runID, approvalID)` / `OnApprovalResolved(...)` / `WakeInstance(instanceID, dur)` / `TriggerInstanceAction(instanceID, action, dur)` / `AcknowledgeInstance(instanceID)`（空 `instanceID` 自动路由至当前主实例）。
- `internal/api/pet/handler.go`：`POST /wake`、`POST /action`、`POST /ack` 请求 body 支持可选 `instanceId` 字段。
- `internal/api/router.go:603-630`：`eng.AddEventObserver` 从 `ev.PetInstanceID` 提取目标实例并派发给 `petSvc`。

---

## 4. 任务 3：`web/static/pet/pet-chat.js` 重构为多悬浮对话窗架构

> **高危重构指南**：当前 [`pet-chat.js`](../../web/static/pet/pet-chat.js) 共 3390 行，有 35+ 处 `document.getElementById('pet-chat-*')` 与单例闭包 `state`，并由 1946 行的 [`web/pet-chat.test.js`](../../web/pet-chat.test.js) 强守护。务必遵循**结构化拆分 + 向后兼容门面**，严禁丢弃任何既有特性！

### 4.1 架构拆分（可保持单文件或拆为 `pet-chat-window.js` + `pet-chat.js`，推荐拆成清晰的 2 个模块或单文件清晰分层，并同步登记 `index.html` / `index-nopg.html` / `feature.go`）

1. **共享协调层 `PetChatManager`（全页面唯一）**：
   - 维护 `windows: Map<petInstanceId, PetChatWindow>` 与焦点顺序栈 `focusOrder: string[]`。
   - 管理全局单一事件监听：
     - 捕获期 `Escape` 路由器：按严格优先级关闭：最高层全局确认/灯箱/日志/能力/模型选择浮层 → 当前顶层活跃 `PetChatWindow` 的内联弹层 → 当前顶层活跃 `PetChatWindow` 自身。
     - 全局 `models`/`quickslots`/`capabilities` 目录刷新与 `onPetConfigUpdate` 广播（向每个窗口同步其所属 `petInstanceId` 的最新实例配置：名称、模型、联网标签、Harness 权限）。
     - 全局合并后的底层主界面自动刷新器（`flushBackgroundUIRefresh`，120ms 防抖与并发合流，避免多窗同时修改配置引发多次重绘）。
   - 共享轻量只读浮层：独立图片灯箱（`z:9460`）、模型选择器（`openPetModelPicker`, `z:9500`）、能力目录抽屉（`z:9450`）。
   - 对外公开多窗 API：
     - `PetChat.openForPet(petInstanceId, opts?)`
     - `PetChat.closeForPet(petInstanceId)`
     - `PetChat.toggleForPet(petInstanceId, opts?)`
     - `PetChat.focusPet(petInstanceId)`
     - `PetChat.getOpenPetIds()`
     - `PetChat.getWindowRect(petInstanceId)`
   - **向后兼容门面（零破坏旧入口与 `pet-chat.test.js`）**：
     - `openPetChatModal(petInstanceId?)` / `closePetChatModal(petInstanceId?)` / `togglePetChatModal(petInstanceId?)` / `isPetChatModalOpen(petInstanceId?)` / `getPetChatDialogRect(petInstanceId?)`：未传参时默认指向当前焦点窗或主实例 `"default"`。
     - `PetChat.on('open' | 'close' | 'focus', cb)`：传递 `{ petInstanceId, openCount }`；仅在最后一个窗口关闭时触发全关闭事件通知 `pet-overlay.js` 解除停靠。

2. **独立悬浮窗口实例 `PetChatWindow(petInstanceId, manager)`**：
   - **DOM 隔离**：根节点 `<div class="pet-chat-window" data-pet-instance-id="...">`（挂在共享容器 `#pet-chat-windows-root`，该容器 `pointer-events: none`，仅各 `.pet-chat-window` 为 `pointer-events: auto`）。**消除所有实例内重复 `#pet-chat-*` ID**，全部改为 `data-role="..."` + `this.refs` 缓存映射（兼容规则：仅当前活跃/主实例或单测需要时可由 Manager 暴露查询辅助，并同步更新 `pet-chat.test.js` 中对内部 ID 的测试辅助器）。
   - **多悬浮窗交互形态**：
     - 标题栏显示：**该 Pet 迷你头像/名称**、独立模型胶囊（点击仅更新**该实例**的模型 `PATCH /api/pet/instances/{id}`，不再强行覆盖全局模型）、状态能力小徽标（`Web` 联网徽标、`Harness` 权限徽标；未授权 Harness 时自动置灰隐藏 Advanced/YOLO 按钮并提示）、透明度滑条（控制本窗背景磨砂不透明度，便于透看主界面）、最小化/折叠钮、关闭钮。
     - 标题栏支持鼠标拖动定位（视口边界夹紧，记住每个实例的窗口坐标 `localStorage`），右下角支持拖拽缩放尺寸（最小 `360×420`，默认约 `520×640`，支持一键展开宽屏）；点击任意窗口自动置顶。
     - **首次多窗错开定位**：打开第 2、3 个 Pet 对话窗时，自动按 `(36px, 36px)` 阶梯偏移并夹紧视口，避免完全重叠。
   - **实例隔离状态**：每个窗口完全独立持有 `sessionId`、`sessions[]`（拉取 `GET /api/assistant/sessions?petInstanceId=<id>`）、`messages[]`、`pendingImages[]`、输入草稿、`running`/`activeRunId`/`abortCtrl`/`runSeq`/`loadSeq`、50ms 流式增量渲染器（`pendingStreamMsgIdx`/`pendingStreamSlots`）、`advancedMode`/`yoloMode`/`plaintextSecretsConfirmed`、以及本窗确认弹层。

### 4.2 严格 z-index 阶梯（同步更新 `web/static/pet/pet-chat.css`）
```text
pet-overlay-root (45) < #modal-overlay (50) < .pet-context-menu (1200)
< .pet-chat-window (基础 9200，多窗焦点动态递增上限 9350)
< .pet-overlay-root.pet-chat-docked (9400)
< .pet-chat-caps-overlay (9450) < .pet-chat-log-overlay (9455)
< .pet-chat-lightbox (9460) < .pet-chat-adv-confirm-overlay (9470)
< .pet-chat-yolo-confirm-overlay (9472) < .pet-chat-secret-confirm-overlay (9475)
< .pet-model-picker-overlay (9500) < .pet-context-menu.pet-chat-docked-menu (9600)
< #login-overlay (9999) < #harness-approval-layer (12000) < #native-picker-blocker (2147483646)
```
> 注意：`focusOrder` 重排时所有窗口的 z-index 必须归一化重算为 `9200 + idx`（严禁无限自增突破 `9400` 遮盖停靠宠物或安全遮罩！）。

### 4.3 必须 100% 保留的 10 大既有特性检查表
1. Markdown / GFM 表格 / KaTeX / Highlight.js 缓存高亮 + 代码复制 / DOMPurify 防 XSS（含 `.pet-chat-json` 跳过规则）。
2. 五槽位 50ms 节流流式增量更新（不打断已展开 `<details>` 与审批输入框焦点）。
3. 多模态图片（粘贴/选图/拖放、4 张上限、2048px/>2MB 压缩、GIF 4MB、拒 SVG、Vision 提示、失败保草稿、独立缩放平移灯箱）。
4. Advanced Mode（仅当全局开启 且 该 Pet `harnessEnabled: true` 且非诊断会话时可用；首次确认 + `local_*` 审批卡 + `uiConfirmNonce`）。
5. YOLO Mode（仅 `harnessEnabled: true` 且非只读/诊断会话时可用；自动批复 + 切会话重置）。
6. Simple Mode（`localStorage` 持久化、纯 CSS 类隐藏工具步骤元信息）。
7. Secret Vault 前端防线（7 组正则脱敏、三态确认弹窗、切模型/会话重置、`allowPlaintextSecrets` 透传）。
8. SessionLog 完整闭环（`TRACE`/`DIAG` 徽标、保存 `.md`、新建诊断会话、`textContent` 日志预览 + `previewSeq` 竞态隔离）。
9. 变更工具自动刷新主界面（合流去抖、保护 Free Hub、Provider 删除自动回列表）。
10. 严格 `Escape` 捕获优先级与 `runSeq`/`loadSeq` 异步竞态隔离。

---

## 5. 必须编写的测试与验证命令

### 5.1 新增/更新单测
- `internal/anysearch/client_test.go`：验证 `SearchContext` / `ExtractContext` 在 `ctx` 取消时立即返回错误且不泄露 goroutine。
- `internal/assistant/websearch_provider_test.go`：验证 `web_search` / `web_extract` 正常执行、非法 scheme 拒绝、结果截断、`APIKey` 错误脱敏与热配置读取。
- `internal/assistant/pet_isolation_test.go`（新增关键安全测试）：
  - `harnessEnabled=false, webSearchEnabled=false` → `tools[]` 为空、尝试调用任何 Harness 工具或 `assistant_invoke_capability` 被严格拒绝、`AdvancedMode` 被拒绝；
  - `harnessEnabled=false, webSearchEnabled=true` → 仅可见/可调 `web_search` 与 `web_extract`，绝不可见 Harness 工具；
  - 两个不同 `petInstanceId` 并发 `Engine.Run` 互不阻塞、会话列表按实例隔离、跨 Pet 复用同一 `sessionId` 返回错误；
  - `MemorySummary` 经随机 8-hex 围栏标签安全注入系统提示词。
- `web/pet-chat.test.js`：保留全部既有 21 项回归断言，**新增多悬浮窗测试**：
  - 同时打开 2 个不同 `petInstanceId` 窗口并各自独立流式输出、互不串消息与草稿；
  - 点击切换焦点窗口正确更新 z-index 且严格 `< 9400`；
  - `Escape` 逐层关闭顺序（先关子浮层，再关当前焦点窗，另一窗保持打开）；
  - 未授权 Harness 的 Pet 窗口禁用 Advanced/YOLO 按钮。

### 5.2 必须全部通过的验证命令
```powershell
go build ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/anysearch/... ./internal/assistant/... ./internal/api/assistant/... ./internal/pet/... ./internal/api/pet/... ./internal/feature/...
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
node web/pet-kit-core.test.js
node web/desktop-pet.test.js
```

---

## 6. 强制文档同步与交接自检表

- 更新 `PROJECT_MAP.md`、`docs/assistant-architecture.md`（同步 §2 `WebSearchToolProvider`、§5 `?petInstanceId=` 参数、§6 多悬浮对话窗与新 z-index 阶梯、§7 Per-Pet 状态归约）及对应 `docs/changelog/`。
- 更新 `docs/pet-kit-plan/README.md` Phase 2 状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] 权限隔离安全测试实证 `harnessEnabled=false` 零越权路径。
  - [ ] `pet-chat.js` 10 大既有特性全部实测零回归。
  - [ ] 多窗 z-index 归一化上界 `< 9400`，绝不遮盖停靠宠/登录层/审批层。
