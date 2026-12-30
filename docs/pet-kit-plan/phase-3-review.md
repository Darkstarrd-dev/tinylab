# Phase 3（M1-C）独立审核要求文档

> **审核员指令**：本阶段收口整个 **M1（多 Pet 桌面生态）**。请在全新独立对话中零信任审查 `git diff`、亲自实跑全部自动化测试与解耦扫描，重点把关：**碰撞零穿透、高自治社交防烧 Token 护栏、记忆体积上限与压缩闭环、Settings 抗 SSE 草稿覆盖、以及 `pet-kit` 零耦合红线**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 4。

---

## 1. 审核前置：范围与防越界检查

- [ ] 改动聚焦 `web/static/pet-kit/ai-brain.js`（社交记忆轨）、`web/static/pet/pet-overlay.js`（及可选 `pet-social-host.js`）、`web/static/settings/settings_pet.js`、`web/static/style.css`、`web/static/i18n.js`、双 HTML、`feature.go` 及测试/文档。
- [ ] 未提前引入 `input-core.js`、`combat-core.js` 或修改 `demo-games.js` / `web/games/`（留待 Phase 4–5）。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：`pet-kit` 解耦零耦合静态扫描复查
```powershell
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/
```
- **通过标准**：严格**零命中**；且 `node -e "const pk = require('./web/static/pet-kit'); console.log(Object.keys(pk));"` 正常导出含 `AiBrain` 的完整命名空间。

### P0-2：高自治社交防烧 Token 护栏代码审计
逐行审查 `web/static/pet-kit/ai-brain.js` 与宿主社交接线代码：
- [ ] **默认关闭**：`PetSocialConfig.AutonomousEnabled` 默认值恒为 `false`；关闭时后台**零** `/v1/chat/completions` 请求。
- [ ] **可见性门控**：`document.hidden === true` 时不触发新社交轮次，且主舞台 rAF 循环暂停不空转耗电。
- [ ] **并发锁与预算上限**：存在全局单 `inFlight` 互斥锁、可配置 `cooldownSec`（≥ 30s）、单轮句数硬夹紧（`2..6`）、每小时总次数上限（防长挂机耗光额度）。
- [ ] **异常与取消安全**：关闭宠物/隐藏宠物时 `AbortController` 取消在途社交请求；某轮 LLM 失败不会锁死 `inFlight` 导致后续永远无法触发。

### P0-3：精简记忆体积上限、定期压缩与重置闭环审计
审阅 `ai-brain.js::MemoryManager`、`internal/pet/memory.go`、`settings_pet.js`：
- [ ] 关系数值夹紧 `[-100, +100]`，单条回忆长度受控，磁盘文件严格受 `<= 16 KiB` 保护。
- [ ] 当回忆条数达到 `compactAt` 时触发异步归纳压缩，并有防并发锁与 LLM 失败安全降级策略。
- [ ] Settings 中的「重置记忆」调用 `POST /api/pet/instances/{id}/memory/reset` 并同步清除前端内存缓存，刷新后记忆保持为空。
- [ ] 社交产生的新回忆在打开该 Pet 的 Dialogue 时，确实经 Phase 2 的 `PetProfileResolver`（带随机围栏标签）注入上下文。

### P0-4：窗内多 Pet 碰撞防穿透与主 UI 零干扰审计
审阅 `web/static/pet/pet-overlay.js` 与 `style.css`：
- [ ] `#tinylab-pet-stage` 必须为 `pointer-events: none`，仅各 `.pet-actor-node` 自身（与可见气泡）为 `pointer-events: auto`，绝不阻塞底层主界面操作。
- [ ] 确认拖动一只 Pet 撞向另一只时，经过 `ActorWorld` 解算分离推开，无重叠穿透与坐标 `NaN`；切回 `ground` / `free2d` 两种模式时坐标均正确夹紧在视口边界内（`top >= HEADER_SAFE_TOP`）。
- [ ] 每个 Pet 节点的 DOM/Canvas/rAF/事件监听器在删除实例或关闭宠物时完整释放（无悬空 Canvas 或内存泄漏）。

### P0-5：全变体编译与全部自动化测试通过
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/config/... ./internal/pet/... ./internal/api/pet/... ./internal/assistant/... ./internal/api/assistant/... ./internal/feature/... ./internal/harness/... ./internal/api/settings/...
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/desktop-pet.test.js
node web/settings-assistant-modal.test.js
node web/assistant-demo.test.js
node web/demo-games.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
```
- **通过标准**：全部编译与测试 100% PASS。

---

## 3. P1 质量与体验核对项

- [ ] **Settings 抗 SSE 重绘草稿保护**：核查 `settings_pet.js` 中实例编辑表单容器是否在收到高频 `/api/pet/events` 推送时保持 DOM 不被销毁重建，确保编辑 `personaPrompt` 不会丢字或失焦；同时核查 `Advanced Mode` 区域 DOM ID 未改动。
- [ ] **i18n 双语完整性**：抽查 `web/static/i18n.js` 新增键在 `en` 与 `cn` 两块中 1:1 完整配对，无硬编码未翻译中文/英文散落。
- [ ] **气泡 XSS 防护**：`.pet-actor-bubble` 渲染 LLM 生成文本必须使用 `textContent`（禁止 `innerHTML` 裸插 LLM 输出）。
- [ ] **文档同步**：`PROJECT_MAP.md`、`docs/assistant-architecture.md` 均已更新单行最新核对摘要并追加 changelog。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 3（M1 终审）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| `pet-kit` 零耦合静态扫描 | PASS/FAIL | |
| 自治社交防烧 Token 护栏（默认关/后台停/冷却/锁/预算） | PASS/FAIL | |
| 记忆上限（16 KiB）/ 归纳压缩 / 重置闭环 | PASS/FAIL | |
| 多 Pet 碰撞分离 / 鼠标穿透 / 气泡 XSS 防护 | PASS/FAIL | |
| 全变体编译 + Go/JS 全套回归与新增测试 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M1 全部闭环！更新 `docs/pet-kit-plan/README.md` 后允许开启 Phase 4（M2 格斗引擎与 `PetFighter` Demo）实施对话。
- `FAIL` → 退回修复阻塞项后复审。
```
