# Phase 1（M1-A）独立审核要求文档

> **审核员指令**：你处于全新独立审核对话中，执行**零信任审查**。不得轻信实施对话的自述，必须亲自检查 `git diff`、实跑全部编译/测试/静态扫描命令，并按本清单逐条核验。**任意 P0 项失败即判 `FAIL`，禁止进入 Phase 2。**

---

## 1. 审核前置：范围与防越界检查

先执行 `git status` 与 `git diff --stat`，核对改动范围：
- [ ] 改动严格聚焦 Phase 1（窗外退役、`pet-kit` 基础三模块、多 Pet 配置/扩展协议/记忆后端、Authoring Skill v3、对应测试与文档）。
- [ ] **无越界改动**：未提前大改 `internal/assistant/`、`internal/anysearch/`、`web/static/pet/pet-chat.js`（多窗重构）、`web/static/pet/pet-overlay.js`（多 Pet 舞台）或编写格斗/闯关逻辑。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：窗外模式清理彻底，且未误删审批系统 `WindowToken`
亲自运行以下只读检索命令并逐条核验输出：
```powershell
# 1. 确认 6 个已退役文件均不存在
Test-Path host_pet_window.go, host_pet_stub.go, internal/pet/placement.go, internal/pet/placement_chat_test.go, web/static/pet-window.html, web/static/pet/pet-window.js

# 2. 全仓源码检索窗外残留（排除 docs/archive、docs/changelog、docs/pet-kit-plan、ref）
git grep -n -E "host_pet_window|host_pet_stub|pet-window|OutsideWindow|outsideWindow|WindowController|PickChatCornerBounds|petPopOutWindow|petOutsideWindow|internal\.pet_chat\.toggle" -- ':!docs/archive/*' ':!docs/changelog/*' ':!docs/pet-kit-plan/*'
```
- **通过标准**：
  - 6 个文件全部返回 `False`；
  - `git grep` 仅允许出现于 `internal/config/persistence.go`（`deprecatedFieldPaths`）及 `internal/config/pet_config_test.go`（旧配置剥离迁移用例），其余业务源码**零命中**。
  - 核查 `host_webview_window.go` 中 `tagPOINT` 与 `setTransparentBackground` 死代码已移除，但 L294 附近 `hctx.Approval.WindowToken()` 完好存在。
  - 核查 `internal/approval/broker.go`、`internal/api/approvals/`、`internal/api/sse/mux.go`、`internal/api/uibridge/` 中审批 `WindowToken` 均未被改动。

### P0-2：全构建变体编译通过（含 Windows tray/webview/playground）
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
```
- **通过标准**：三条命令退出码均为 `0`，无警告或未定义符号错误。

### P0-3：Go 与 JS 自动化测试全绿
```powershell
go test -race ./internal/config/... ./internal/pet/... ./internal/api/pet/... ./internal/feature/... ./internal/harness/... ./internal/api/settings/... ./internal/approval/... ./internal/api/approvals/... ./internal/api/uibridge/...
node web/pet-kit-core.test.js
node web/desktop-pet.test.js
node web/settings-assistant-modal.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
```
- **通过标准**：全部测试 100% PASS，无 `-race` 数据竞争，无被跳过（`skip`）的核心用例。

### P0-4：旧配置平滑迁移与 YAML 严格解码守卫
逐行审阅 `internal/config/persistence.go`、`defaults.go` 与 `pet_config_test.go`：
- [ ] `decodeConfig` 保持 `KnownFields(true)` 未被削弱。
- [ ] 存在测试实证：含 `pet.outsideWindow: true` 与 `pet.anchor: {x: 100, y: 200}` 的旧 `config.yaml` 可无报错加载并剥离回写。
- [ ] 存在测试实证：仅含旧单 Pet `pet.petId`/`pet.model`/`pet.size` 的配置无损迁移为 `Instances[0]`（`isPrimary: true`, `harnessEnabled: true`）。
- [ ] 存在测试实证：非废弃未知字段（如 `pet.unknownTypo: 1`）依然触发严格报错。

### P0-5：安全与路径隔离红线
审阅 `internal/pet/store.go::ReadManifestExtras`、`internal/pet/memory.go`、`internal/api/pet/handler.go`：
- [ ] `GET /api/pet/manifest/{id}` 仅返回白名单扩展段，对非法 UUID/符号链接/越界路径返回 400/404，绝不泄露宿主机路径。
- [ ] `internal/pet/memory.go` 校验 `instanceId` 正则、使用 `fsutil.AtomicWrite`（`0600`）、单文件硬上限 `<= 16 KiB`。
- [ ] `/api/pet/*` 全部路由均经 `authMW` 保护，无残留 `petToken` 绕过路径。
- [ ] `internal/harness/batch3_system.go` 仅改 `pet.model` 仍为 `L1_LOW`，修改实例列表/社交配置/启停为 `L2_HIGH`。

### P0-6：`web/static/pet-kit/` 零耦合静态扫描
```powershell
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/
```
- **通过标准**：上述命令**严格零命中**（`pet-kit/` 内部不得出现 TinyLab 专属接口、硬编码 URL 或未注入的浏览器持久层直调）。
- 验证脱离项目独立可运行：`node -e "const pk = require('./web/static/pet-kit'); console.log(Object.keys(pk));"` 正常输出 `['VERSION', 'Runtime', 'ActorWorld', 'Render2D']`（或等价命名）且零报错。

---

## 3. P1 质量与架构核对项

- [ ] **`ActorWorld` 碰撞防穿透质量**：审查 `actor-world.js` 与 `web/pet-kit-core.test.js`，确认 `ground`、`free2d`、`side2d`、`belt25d` 均使用固定逻辑坐标解算，且被拖拽/固定实体可自然推开未固定实体而不会导致穿透或震荡爆炸（NaN）。
- [ ] **`SpriteClock` 帧同步精度**：确认支持 `frameDurationsMs` 不等长帧、`col` 偏移、`loop: false -> next` 与按进度寻帧，不依赖浏览器 CSS `@keyframes`。
- [ ] **Authoring Skill 一致性**：抽查 `web/static/pet/pet-authoring-skill.js` 的 `SKILL_VERSION` 与核心字段表是否与 `docs/pet-kit-plan/pet-bundle-authoring-guide.md` 一致。
- [ ] **双 HTML 与 `feature.go` 一致性**：`web/static/index.html`、`web/static/index-nopg.html` 与 `internal/feature/feature.go` 中加载的 `pet-kit/*.js` 清单及顺序完全一致，且加载在 `pet-engine.js` 之前。
- [ ] **文档同步完整性**：`PROJECT_MAP.md`、`docs/assistant-architecture.md`、`docs/config-registry-state-architecture.md` 顶部均只保留单行替换后的“最后核对”行，过程记录追加至对应 `docs/changelog/`。

---

## 4. 独立审核报告输出模板

审核结束后请严格按此结构向用户输出裁决：

```markdown
# Phase 1 独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD> (dirty/clean)`

## 1. 实跑命令结果汇总
| 检查项 | 命令 | 结果 | 备注 |
|---|---|---|---|
| 窗外残留扫描 | `git grep ...` | PASS/FAIL | |
| 全变体编译 | `go build ...` ×3 | PASS/FAIL | |
| Go 测试（含 `-race`） | `go test -race ...` | PASS/FAIL | |
| JS 测试套件 | `node ...` + `node --test ...` | PASS/FAIL | |
| `pet-kit` 零耦合扫描 | `git grep ... web/static/pet-kit/` | PASS/FAIL | |

## 2. 问题清单（按严重度分级）
- **P0（硬阻塞，须全清零方可放行）**：无 / 逐条列 `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- 若 `PASS`：允许更新 `docs/pet-kit-plan/README.md` Phase 1 审核列为 `PASS` 并开启 Phase 2 实施对话。
- 若 `FAIL`：列出阻塞项，退回修复后重新开启审核核验。
```
