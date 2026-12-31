# Phase 2（M2）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 2（`pet-kit` v0.5.0 格斗调试与 Dummy 内核增强）。重点把关：**`pet-kit` 零耦合零依赖铁律、帧差优势数学严谨性、Dummy 6 种防御策略与 Reversal 时序正确性（含左右换边镜像）、`forceSkill`/`updateProfile`/`setOpponentEnabled` 边界安全性、以及既有格斗/清版/桌宠零回归**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 3。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git diff --stat` 确认业务代码改动严格收敛于 `web/static/pet-kit/`（`pet-runtime.js`、`combat-core.js`、`ai-brain.js`、`render2d.js`、`index.js`、`package.json`、`README.md`）及相关测试与文档。
- [ ] 未提前创建 `demo-fighter-lab*.js`、未修改 `index.html`/`app-demo.js`/`app-router.js` 等 Phase 3 文件。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：`pet-kit` 零耦合扫描与孤立临时目录移植实测
亲自执行：
```powershell
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/
node web/pet-kit-portable.test.js
```
- **通过标准**：`git grep` 严格零命中；`pet-kit-portable.test.js` 在 `os.tmpdir()` 孤立目录独立子进程中跑通全部 6 模块及 v0.5.0 新增调试/Dummy API 并输出 `STANDALONE_PORTABLE_OK:0.5.0`。

### P0-2：全量无头确定性测试与编译全绿
亲自执行：
```powershell
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-debug.test.js
node web/demo-games.test.js
node web/desktop-pet.test.js
go build ./...
```
- **通过标准**：全部命令 100% PASS。

### P0-3：深度审阅 `web/pet-kit-debug.test.js` 与核心实现（防走过场弱测试/数学漏洞）
逐项对照源码与测试断言确认：
- [ ] **帧差优势精确性**：检查 `combat-core.js` 中 `frameAdvantage` 是否真正按 `defenderStun - attackerRecoveryLeft` 计算（而非写死常量），确认在近战与飞行道具两种命中/被防路径下 `attackerRecoveryLeft` 不会出现负数或忽略 `moveFrame`。
- [ ] **Dummy 6 种防御 + 换边对称性**：确认 `ai-brain.js::createDummyController` 在 `facing = +1` 与 `facing = -1` 下都能正确输出对应的原始方向（`high_only` 挡高吃低、`low_only` 挡低吃高、`after_first` 真连命中且伪连格挡、`random` 单招内锁存不逐帧抖动）。
- [ ] **Reversal 精准第 1 帧**：确认 `onBlock` / `onWakeup` Reversal 在守方刚退出 `blockstun`/`wakeup` 的首个可行动帧触发，且不会在仍在硬直中违法出招，也不会无限循环连发。
- [ ] **不可变性与边界安全**：
  - `Runtime.applyProfileEdits` 严禁原地修改原始 `baseProfile`（嵌套对象深拷贝）；
  - `match.updateProfile` 更新 `pushbox` / `hitbox` / `frameData` 不会引入 `NaN` 或负宽/零宽死循环；
  - `match.setOpponentEnabled(false)` 时既不发生隐形推挤也不发生幽灵受击，重新启用后可立即恢复实战；
  - `match.setTrainingOptions({ autoRefillHp: false, fixedHp })` 确实可正常打出 KO 与倒地起身流程。
- [ ] **分层 `drawDebugBoxes` 隔离性与向后兼容**：
  - 独立关闭 `showHitbox` 或 `showHurtbox` 时对应框严格不绘制；
  - `PetFighter` 传入布尔值 `showBoxes: true` 时仍保持原有全部判定框绘制行为。

---

## 3. P1 质量与规范核对项

- [ ] **动画 Fallback 诊断准确性**：确认正常存在的动画（含缺省 `idle`）`isFallback === false`，缺失并回退到其他动作（如 `sp-projectile -> idle`）时 `isFallback === true`。
- [ ] **2.5D 清版共享管线无副作用**：确认 `combat-core.js` 对 `snapshotCombatActor` 与 `applyCombatOutcome` 的增强未破坏 `createBrawlerSession`（`web/pet-kit-brawler.test.js` 全绿且 `strictZDepth` 逻辑未退化）。
- [ ] **文档同步**：`web/static/pet-kit/README.md`、`PROJECT_MAP.md` 与 `docs/changelog/PROJECT_MAP.md` 已按规则更新，`docs/fighter-lab-plan/README.md` 状态准确。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 2（M2）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| `pet-kit` 零耦合扫描 + 孤立目录移植测试 | PASS/FAIL | |
| `pet-kit-debug.test.js`（帧差/Dummy/Reversal/分层框） | PASS/FAIL | |
| 既有 `pet-kit` 格斗/清版/社交/核心全量回归 | PASS/FAIL | |
| 核心边界条件与不可变性代码审查 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M2 闭环！更新 `docs/fighter-lab-plan/README.md` Phase 2 为 `PASS` 后允许开启 Phase 3（`Fighter Lab` 主工作台与内存解包）实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
