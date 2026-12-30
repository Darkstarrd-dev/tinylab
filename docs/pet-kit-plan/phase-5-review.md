# Phase 5（M3 终审）独立审核要求文档

> **审核员指令**：本阶段为整个项目的**终态收口审核**。请在全新独立对话中零信任审查，重点把关：**2.5D 清版真正复用格斗核心（无代码复制）、`web/static/pet-kit/` 脱离 TinyLab 独立移植性 100% 实证通过、全仓 Go/JS 回归全绿、以及全仓文档与代码锚点零脱节**。任意 P0 失败即判 `FAIL`。

---

## 1. 审核前置：复用度与架构整洁度检查

- [ ] 核查 `web/games/PetBeatEmUp/main.js` 与 `web/games/PetFighter/main.js`：两者均通过 `host.petKit` 调用共享的 `Runtime`/`ActorWorld`/`InputCore`/`CombatCore`/`AiBrain`/`Render2D`，**未**在游戏插件内重复实现搓招识别、帧判定或洋红抠图逻辑。
- [ ] 核查 `web/static/pet-kit/combat-core.js`：`createBrawlerSession` 与 `createFighterMatch` 共享底层招式帧推进、取消链与命中结算逻辑，无大段复制粘贴。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：终极跨项目解耦与孤立移植性实测
亲自执行以下两项独立验证：
```powershell
# 1. 全目录静态耦合扫描（严格零命中）
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/

# 2. 孤立目录移植性测试（拷贝到系统临时目录脱离仓库独立运行全模块测试）
node web/pet-kit-portable.test.js
```
- **通过标准**：静态扫描零命中；`pet-kit-portable.test.js` 真实把目录复制到仓库外临时路径并独立执行成功（确认该测试没有偷偷 `require` 仓库内路径）。

### P0-2：2.5D 清版机制自动化测试全绿
```powershell
node web/pet-kit-brawler.test.js
```
审阅测试覆盖确保实证以下 4 点：
- [ ] 纵深 `zDepth` 判定生效（同纵深命中、跨纵深未命中）。
- [ ] 一招同时命中多名杂兵且单判定窗内对同一目标绝不重复扣血。
- [ ] 杂兵协同进攻令牌生效（多怪同屏不叠罗汉同时出拳）。
- [ ] 3 个区域锁屏/清怪解锁/Boss 战通关/拾取道具全流程无 `NaN`、无死锁。

### P0-3：全仓 Go 构建矩阵 + 全量单元测试（含 `-race`）+ 全量 JS 回归测试通过
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./...
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-portable.test.js
node web/desktop-pet.test.js
node web/settings-assistant-modal.test.js
node web/assistant-demo.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
```
- **通过标准**：全部命令 100% PASS（注：排除历史遗留、对应源码已不存在的 `web/sprite-dock-drag.test.js`）。

### P0-4：全仓文档终态一致性抽审
对照 `AGENTS.md` 的文档同步强制要求逐份核查：
- [ ] `PROJECT_MAP.md` 顶部仅 1 条“最后核对”单行摘要（无堆叠），完整覆盖 `web/static/pet-kit/` 全部 6 模块、`internal/pet/memory.go`、`internal/assistant/websearch_provider.go`、`web/games/PetFighter/`、`web/games/PetBeatEmUp/`，并确认无残留的已删除旧文件（`host_pet_window.go`/`pet-window.*` 等）。
- [ ] `docs/assistant-architecture.md`、`docs/gamedemo-progress.md`、`docs/config-registry-state-architecture.md` 顶部均仅 1 条单行“最后核对”摘要，对应历史叙述已追加至 `docs/changelog/` 顶部。
- [ ] `web/static/pet-kit/README.md` 已完整包含独立接入示例、5 大 Adapter 契约与面向街霸方块 / Top-down ARPG / Top-down SRPG 的挂接蓝图。
- [ ] `docs/pet-kit-plan/pet-bundle-authoring-guide.md` 与 `web/static/pet/pet-authoring-skill.js` 校验上限及字段完全对齐。

---

## 3. P1 质量与体验核对项

- [ ] `PetBeatEmUp.launch(host)` 的 `{ dispose() }` 干净释放所有 rAF、输入监听器与 DOM，反复 Launch/Stop/Reload 无泄漏。
- [ ] 确认 `PetBeatEmUp` 高分存档经 `host.saveState`/`loadState` 失败时（如 404 或网络异常）不破坏游玩主流程。
- [ ] 核查是否存在调试遗留 `console.log`、注释掉的废弃代码块或未清理临时文件。

---

## 4. 终审审核报告输出模板

```markdown
# Phase 5（项目终审）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 全链路终验汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| `pet-kit` 零耦合扫描 + 仓库外孤立移植测试 | PASS/FAIL | |
| 2.5D 清版纵深/多目标/波次/令牌自动化测试 | PASS/FAIL | |
| 全变体 Go 编译 + `go test -race ./...` | PASS/FAIL | |
| 全量 JS 单元测试与回归套件 | PASS/FAIL | |
| 全仓文档同步与无死锚点审计 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 最终签核
- `PASS` → 全 5 阶段圆满收官！更新 `docs/pet-kit-plan/README.md` 全部阶段状态为 `PASS`，基座正式具备向独立游戏及街霸方块 / ARPG / SRPG 衍生扩展的条件。
- `FAIL` → 列出阻塞项退回修复后复审。
```
