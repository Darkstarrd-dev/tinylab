# Phase 4（M4）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 4（Assistant Demo 7+1 全形态 2D 引擎升级）。重点把关：**全部 8 种形态（Platformer / RunAndGun / BeatEmUp / SideSTG / ARPG / VertSTG / Survivor / Isometric Tactic）物理与朝向锁逻辑零偏差、连字符+下划线双向别名兼容、自动水平镜像不发生原生左向二次翻转、跨图集不同尺寸脚底锚点稳定、弹幕与等距寻路无内存泄漏、以及全套 VM 单元测试覆盖度**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 5。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git status` 与 `git diff --stat` 确认改动限定于：`web/static/assistant-demo.js`、`web/static/style-demo.css`、`web/static/i18n.js`、`web/static/shortcut-hints.js`、`web/assistant-demo.test.js` 及受影响文档。
- [ ] **未越界**：未修改任何 Go 后端代码、`pet-kit` 文件、内置图集资产或 Phase 5 的 `docs/pet-creation-guide/index.html` / `.github/workflows/pages.yml`。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：全量 JS 测试、i18n Lint 与 Go 编译全绿
亲自执行：
```powershell
node web/assistant-demo.test.js
node web/shortcut-hints.test.js
node web/desktop-pet.test.js
node web/demo-games.test.js
node web/pet-kit-core.test.js
node web/pet-kit-portable.test.js
node web/tools/i18n-lint.mjs
go build ./...
```
- **通过标准**：所有测试与构建 100% PASS。

### P0-2：7+1 形态物理、朝向锁定与动作派发逐项审查
逐行审查 `web/static/assistant-demo.js` 并核对 `web/assistant-demo.test.js` 的断言是否真实覆盖以下全部硬要求：
- [ ] **`scroller / Platformer`**：地面按 `↓`/`S` 进入 `crouch`（碰撞盒高度缩小且脚底 Y 不跳动），头顶受阻时不可强行卡入碰撞体起身，空中按 `↓` 仍为加速下落；支持攻击、`dash` 冲刺（`K`/双击）与站/蹲防御（`L` → `block-high`/`block-low`）。
- [ ] **`scroller / RunAndGun`**：支持水平/正上/斜上/斜下/蹲射 8 向瞄准事件，按攻击/射击键发射玫瑰弹道且速度方向与瞄准向量一致，碰墙或碰撞体正确销毁。
- [ ] **`scroller / BeatEmUp`**：纯上下（Z 轴）移动时 `facing` **严格锁定保持当前左右朝向**，不因上下移动改朝向；仅当水平移动 `|vx| > 1` 时才翻转 `facing`；支持 Y 轴跳跃、地面高度感知椭圆影、`dash` 冲刺与 `block-high` 防御。
- [ ] **`scroller / SideSTG`**：无重力全向移动，**向左后退时 `facing` 恒为 `+1`（永不转身/永不镜像）**；上移触发 `stg-side-up`、下移触发 `stg-side-down`、其余 `stg-side-idle`；弹幕恒向右飞。
- [ ] **`topdown / ARPG`**：无重力 8 方向归一化移动，朝向由移动方向驱动（**不被鼠标悬停覆盖**），支持 8 方向动画与对称水平镜像、**停步保持最后朝向（优先 `idle-*` 否则定格末向第 0 帧，不瞬转正面）**、多向攻击、`dash` 冲刺与 `block-high` 防御。
- [ ] **`topdown / VertSTG`**：无重力全向移动，**恒保持背朝上姿态（永不向下或侧向转身）**，左移 `stg-vert-left`、右移 `stg-vert-right`、其余 `stg-vert-idle`，弹幕恒向上飞。
- [ ] **`topdown / Survivor`**：8 方向移动 + 鼠标悬停实时决定左右朝向并正确驱动水平镜像翻转 + 朝向鼠标发射。
- [ ] **`isometric / Tactic`**：已替换 `"coming soon"` 占位；绘制等距菱形网格地板，支持点击目标格 BFS/A* 寻路（避开障碍格、无解不死循环、到达停步保持末朝向）与方向键逐格移动。

### P0-3：多图集加载、脚底锚点对齐、自动镜像与生命周期防泄漏审查
逐行审查 `web/static/assistant-demo.js`：
- [ ] 同时支持加载内置 `builtin-neko-ojousama` 与自定义 bundle 的全部 `sprite.sheets`（经 `/api/pet/assets/{id}/{fileName}`）以及 `GET /api/pet/manifest/{id}` 中的 `locomotion` 配置（缺省优雅回退）。
- [ ] 连字符（`walk-up`、`walk-up-right`、`stg-side-idle` 等）与历史下划线（`walk_up`、`move_up_left` 等）在 `EVENT_ALIASES` 中均有效匹配。
- [ ] 自动水平镜像严格遵守防二次翻转原则：`e.facing === -1` 且当前动画不是原生左向（不在 `leftNativeAnimations` 且不以 `-left`/`_left` 结尾）时才 `ctx.scale(-1, 1)`；原生 `running-left` 绝不翻转。
- [ ] 从 `192×208` 切到 `256×256` 宽格动作（如 `atk-hp`）时，以实体脚底中心基准绘制，不会造成角色跳帧、缩水或悬空。
- [ ] 弹幕与火花粒子池有硬上限，且在 `ademoSetType` 与 `cleanupAssistantDemo` 时清空；切入 Games 页时 `__ademo.setPaused(true)` 仍正确冻结键盘与物理步进；表单输入框/模态框打开时键盘监听不劫持输入。

---

## 3. P1 质量与同步核对项

- [ ] 画布 HUD 清晰展示当前 `mode`、`policy`、`state`（含 `[mirror]`/`[fallback]`）、`facing`、`crouch/ground` 等诊断信息，便于用户核对每种形态。
- [ ] `i18n.js` 全部 `demoSub*` 与 `demoHint*` 中英文双语完整且准确。
- [ ] `docs/assistant-architecture.md`、`PROJECT_MAP.md` 与 `docs/pet-demo-2d-plan/README.md` 已同步更新。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 4（M4）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| `assistant-demo.test.js` 等全量 JS 测试与 `i18n-lint` | PASS/FAIL | |
| 7+1 形态（含朝向锁 / 下蹲 / 弹幕 / 等距寻路）代码与测试核对 | PASS/FAIL | |
| 多图集加载、`locomotion` 消费、双向别名与自动镜像防二次翻转 | PASS/FAIL | |
| 跨图集脚底锚点稳定、粒子池上限与切页/暂停清理核查 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M4 闭环！更新 `docs/pet-demo-2d-plan/README.md` Phase 4 为 `PASS` 后允许开启 Phase 5（交互式制作记录页 + GitHub Pages + 终审封板）实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
