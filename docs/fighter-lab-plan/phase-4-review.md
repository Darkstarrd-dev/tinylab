# Phase 4（M4）独立终审要求文档

> **审核员指令**：在全新独立对话中以零信任视角执行本项目的**最终独立验收审核**（Phase 4：画布直拖判定框、内存调参导出、快捷键体系 + 全 4 阶段系统终审）。重点把关：**画布↔局部坐标双向换算在左右朝向与多缩放下的数学正确性、8 手柄边界安全、三粒度 JSON 导出保真度与严格不落盘红线、快捷键体系无冲突、全仓零 Phaser 残留复检、`pet-kit` 独立移植复检、以及所有架构文档与代码 100% 一致**。任意 P0 失败即判 `FAIL`。

---

## 1. 审核前置：范围与不落盘红线检查

- [ ] `git diff --stat` 确认业务代码聚焦于 `web/static/demo-fighter-lab-editor.js`、`web/static/demo-fighter-lab.js`、`web/static/style-fighter-lab.css`、`web/static/shortcut-hints.js`、双 HTML、`internal/feature/feature.go`、`i18n.js`、`i18n-lint.mjs` 及测试与文档。
- [ ] **严格零磁盘改写核查**：确认 `demo-fighter-lab*.js` 全文无任何向 `/api/pet/` 发起的 `POST`/`PUT`/`PATCH`/`DELETE` 修改请求，且后端 `internal/api/pet/` 未新增修改 `pet.json` 的接口。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：全仓零 Phaser 与 `pet-kit` 零耦合最终复检
亲自执行：
```powershell
git grep -ni "phaser" -- ':!docs/archive/*' ':!docs/changelog/*' ':!docs/pet-kit-plan/*' ':!docs/fighter-lab-plan/*' ':!ref/*'
git ls-files games/
Test-Path web/static/vendor/phaser
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/
node web/pet-kit-portable.test.js
```
- **通过标准**：前三条确认零 Phaser 残留且 `games/`、`vendor/phaser`、`Unit01~06` 均已彻底清除；后两条确认 `pet-kit` 严格零宿主耦合且在 `os.tmpdir()` 孤立目录独立运行 PASS。

### P0-2：全变体 Go 编译 + Go `-race` 测试 + 全部 JS 单测 + `i18n-lint` 全绿
亲自执行：
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/api/games/... ./internal/api/editor/... ./internal/api/pet/... ./internal/pet/... ./internal/feature/... ./internal/harness/...
node web/fighter-lab-editor.test.js
node web/fighter-lab-pack.test.js
node web/fighter-lab.test.js
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-portable.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/assistant-demo.test.js
node web/shortcut-hints.test.js
node web/desktop-pet.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
node web/tools/i18n-lint.mjs
```
- **通过标准**：上述全部命令 100% PASS，无跳过、无报错。

### P0-3：坐标数学与画布拖拽交互严密审查
逐行审查 `web/static/demo-fighter-lab-editor.js`、`web/static/demo-fighter-lab.js` 与 `web/fighter-lab-editor.test.js`：
- [ ] **左右朝向对称性**：重点核查 `facing === -1` 时水平镜像（`worldLeft = fx - (x + w)`, `worldRight = fx - x`）在正反换算中严格互逆——用户向右拖动手柄时屏幕上框体右边界向右移动，不会反向乱跳！
- [ ] **Y 轴方向一致性**：PetKit 局部坐标系向上为负（`y = -144, h = 144`），核查拖拽顶边向上移动时 `y` 变得更负且 `h` 增大、底边不变。
- [ ] **最小尺寸与极端输入**：反向拖过对边或输入非法数值（空串、`NaN`、负数宽高）时，框体安全夹紧至 `w >= 8, h >= 8` 且绝不破坏战斗循环。
- [ ] **热更新同步**：画布拖拽或修改数值后即时调 `match.updateProfile('p1', ...)`（并在镜像 Dummy 模式下同步更新 P2），且修改 `frameData` 后帧态时间轴实时重绘。
- [ ] **静态/暂停态编辑体验**：确认选择某技能 Hitbox 时，即使角色不在 Active 帧也能预览/拖改该招 Hitbox，无需苦等 3 帧 Active 窗口。

### P0-4：脏追踪、还原与三粒度 JSON 导出保真审查
- [ ] **不可变基线**：编辑全程不污染原始 `baselineProfile` 与 `baselineManifest`。
- [ ] **分粒度还原**：`resetSkill` / `resetCombat` / `resetAll` 互不串扰，还原后脏标准确归零。
- [ ] **三粒度导出**：
  - 「复制当前技能 JSON」产出合法单招 JSON 对象；
  - 「复制 Combat JSON」产出合法 `combat` JSON 对象；
  - 「复制 / 下载完整 `pet.json`」完整保留原包未修改字段（`sheets`/`animations`/`triggers`/`persona`/`stats`/`puzzle`/`rpg`），下载临时 Blob URL 立即释放。
- [ ] **切换角色脏提示**：有未导出修改时切换 P1 Pet 触发项目统一 `confirmModal` 确认（绝不使用原生阻塞 `window.confirm`）。

---

## 3. P1 质量、快捷键与文档终态核对项

- [ ] **快捷键无冲突**：`Space` / `.` / `R` / `Esc` 在输入框聚焦时全部放行，在 `shortcut-hints.js` 按 `Q` 时准确显示 Fighter Lab 专属提示。
- [ ] **资源清理闭环**：`cleanupFighterLab()` 额外清理 Phase 4 新增的指针事件监听与编辑态句柄。
- [ ] **文档与代码终态 100% 同步**：
  - `PROJECT_MAP.md` 顶部单行“最后核对”准确，§10.26 / §18.2 / §18.4 / §19 / §23 / §24 全部对齐终态；
  - `docs/gamedemo-progress.md` 与 `AGENTS.md` 无任何陈旧 Phaser / `Unit01~06` 描述；
  - `docs/changelog/PROJECT_MAP.md` 与 `docs/changelog/gamedemo-progress.md` 均已追加本轮流水。
- [ ] **人工实机走查清单（建议在浏览器/WebView2 中逐项确认）**：
  1. `Demo → Games` 启动 `PetFighter` 与 `PetBeatEmUp`，导入带 `sheets.combat` 的 v3 Pet 包，确认战斗动作正确切换多图集；
  2. `Demo → GameMaker` 新建空白项目点击 `Run` 正常预览 Canvas 2D；删除一个内置 Demo 后点「恢复内置示例」成功补回；
  3. `Demo → Map Editor` 正常绘制并导出 Tiled JSON，页面无 Phaser 文案；
  4. `Demo → Fighter Lab`：
     - 独立开关 Hitbox / Hurtbox / Pushbox / 锚点 / 帧框生效；
     - 本地拖入 `.codex-pet`（或选未打包文件夹）零落盘加载并显示 Pack QA 体检；
     - 点击技能「施放」与「动画预览」、开启「循环施放」、暂停并 `+1f` 单步观察时间轴；
     - 切换 Dummy 6 种防御 / 站蹲跳 / 固定血 KO / Reversal / AI 对练，核对打击效果与帧差读数；
     - 在画布直接拖拽/缩放 Hitbox & Hurtbox，检查数值联动、一键还原与三粒度 JSON 复制/下载。

---

## 4. 独立终审报告输出模板

```markdown
# Phase 4（M4）独立终审报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 全系统实跑命令与终审汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| 全仓零 Phaser 残留 + 根目录 `games/` 清零 | PASS/FAIL | |
| `pet-kit` 零耦合 + `pet-kit-portable.test.js` 孤立运行 | PASS/FAIL | |
| 全变体 Go 编译 + Go `-race` 测试 | PASS/FAIL | |
| 全部 16 组 JS 测试 + `i18n-lint` | PASS/FAIL | |
| 坐标双朝向换算 / 8 手柄 / 三粒度导出 / 零落盘审查 | PASS/FAIL | |
| 文档终态同步（`PROJECT_MAP` / `gamedemo-progress` / `AGENTS`） | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 最终放行裁决
- `PASS` → 全 4 阶段圆满收官！更新 `docs/fighter-lab-plan/README.md` 全部阶段状态为 `PASS`，并在 `PROJECT_MAP.md` §23 移除占位条目归入正文。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
