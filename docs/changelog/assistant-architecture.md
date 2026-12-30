## 2026-12-30 — `pet-kit` Phase 2：Per-Pet Assistant 隔离、AnySearch 联网工具与多悬浮 Pet Dialogue 窗

- `internal/anysearch/client.go` 新增 `SearchContext`/`ExtractContext`；`internal/assistant/websearch_provider.go` 实现 `WebSearchToolProvider`（只读 `web_search`/`web_extract`、`http(s)` 白名单、24 KiB UTF-8 截断、APIKey 错误脱敏）。
- `internal/assistant/` 打通 `PetInstanceID` 会话隔离与严格权限裁决（`CloneFiltered` 剥离 Harness、0 工具纯闲聊零元工具/零管理目录、`AdvancedMode` 后端强拦 403、跨 Pet 会话复用拒 400、`PetPersonaContextProvider` 随机 8-hex 围栏防注入）。
- `internal/pet/service.go` 升级为按 `instanceId` 维护独立运行态（`Snapshot.InstanceStates` + 顶层主实例兼容镜像），`/api/pet/{wake,action,ack}` 支持可选 `instanceId`。
- `web/static/pet/pet-chat.{js,css}` 重构为 `PetChatManager` + `PetChatWindow` 多悬浮可拖动/缩放窗架构（z-index `9200..9350 < 9400`、零重复实例 ID、全局唯一 `Escape` 路由、单窗切模型 `PATCH /api/pet/instances/{id}`、10 大特性零回归）。
- 独立审核 `PASS` 后收口 2 项 P2：`openCapabilitiesOverlay` 增加 `capsSeq` 与 `!win.state.open` 守卫；`ValidateAdvancedRun` 对禁用 Harness 的分析会话统一预检返回 `ErrHarnessDisabledForPet`（`403`）。

## 2026-12-30 — `pet-kit` Phase 1：窗外独立窗口退役、纯窗内多 Pet 后端与零依赖内核底座

- 彻底退役 Windows 独立透明 WebView2 窗外宠物宿主（删除 `host_pet_window.go`/`host_pet_stub.go`/`internal/pet/placement*.go`/`web/static/pet-window.html`/`web/static/pet/pet-window.js`），移除 `internal.pet_chat.toggle` UIBridge 命令、`petToken` 旁路鉴权与 `pet.Service` `ConfigSaver`/`a.petSaveMu`，`/api/pet/*` 统一走 `authMW`；审批系统 `approval.Broker.WindowToken` 完好保留。
- `Config.Pet` 升级为多实例模型（`StageMode`/`Social`/`Instances[]` + 顶层 `PetID`/`Model`/`Size` 主实例双向镜像），`pet.outsideWindow`/`pet.anchor` 经 Pattern B 自动剥离迁移。
- 新增 `GET /api/pet/manifest/{id}` 白名单 v3 扩展透传、`internal/pet/memory.go`（`{petsDir}/memory/<instanceId>.json`，16 KiB 原子写 + `GET/PUT/POST reset`）、`/api/pet/instances*` CRUD。
- 新增零依赖可复用内核 `web/static/pet-kit/`（`pet-runtime.js`/`actor-world.js`/`render2d.js`/`index.js` + Node 无头单测 `web/pet-kit-core.test.js`）；升级 `web/static/pet/pet-authoring-skill.js` 至 `3.0.0`。

## 2026-12-30 — 退役旧版精灵编辑器与 sheet 路由，Advanced Mode 迁入 Desktop Pet 设置弹窗

- 删除遗留 `internal/api/assistant/sheet.go`、`web/static/settings/settings_assistant.js`、Settings 独立 `Assistant` 行与 `settings.assistant` UIBridge 目标；`Advanced Mode (Local Automation)` 配置表单整体迁入 `web/static/settings/settings_pet.js`。
- F6 Demo 2D 测试台（`assistant-demo.js`）改从 `/api/pet/state` + `/api/pet/assets/{id}/{fileName}` 加载活跃桌面宠物精灵。
