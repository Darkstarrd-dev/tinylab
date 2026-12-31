# Phase 1（M1）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 1（移除 Phaser 引擎与旧示例 + 宿主/GameMaker/MapEditor 改造 + 双 Demo 多图集补齐）。重点把关：**全仓零 Phaser 残留、26 个旧 `games/` 目录与 `Unit01~06` 彻底移除且不影响用户运行时目录安全、`GameMaker` 新模板与预览闭环、`Map Editor` 零功能退化、`PetFighter`/`PetBeatEmUp` 多图集加载正确性、以及 `pet-kit` 零耦合铁律**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 2。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git status` 与 `git diff --stat` 确认修改聚焦于 Phase 1 规定范围：删除 `web/static/vendor/phaser/`、`web/games/Unit01~06/`、根目录 `games/`；修改 `internal/api/games/`、`internal/api/router_demo.go`、`internal/app/app.go`、`web/static/demo-games.js`、`web/static/demo-designer.js`、`web/static/utility/editor/tilemap_editor.js`、`web/static/pet-kit/pet-runtime.js`、`web/games/{PetFighter,PetBeatEmUp}/`、`web/static/style-editor.css`、`web/static/i18n.js` 及对应测试与文档。
- [ ] 未提前引入 Phase 2 的 `combat-core.js`/`ai-brain.js`/`render2d.js` 调试扩展，未提前引入 Phase 3 的 `Fighter Lab` 页面或路由。
- [ ] `web/static/assistant-demo.js` 未被误删或破坏。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：全仓零 Phaser 与旧示例彻底清除扫描
亲自执行以下命令：
```powershell
git grep -ni "phaser" -- ':!docs/archive/*' ':!docs/changelog/*' ':!docs/pet-kit-plan/*' ':!docs/fighter-lab-plan/*' ':!ref/*'
git grep -n "Unit0[1-6]\|exampleUnitRe" -- ':!docs/archive/*' ':!docs/changelog/*' ':!docs/pet-kit-plan/*' ':!docs/fighter-lab-plan/*' ':!ref/*'
git ls-files games/
Test-Path web/static/vendor/phaser
Get-ChildItem web/games | Select-Object Name
```
- **通过标准**：
  - 第一、二条 `git grep` 均**严格零命中**（不含业务源码、测试或活跃架构文档的残留引用）。
  - `git ls-files games/` 输出为 **空**，且 `.gitignore` 仍保留 `/games/`。
  - `Test-Path web/static/vendor/phaser` 返回 `False`。
  - `web/games` 下仅包含 `PetFighter` 与 `PetBeatEmUp`。

### P0-2：全变体编译与全量 Go / JS 测试全绿
亲自执行以下命令：
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/api/games/... ./internal/api/editor/... ./internal/feature/... ./internal/pet/... ./internal/api/pet/...
node web/demo-games.test.js
node web/demo-designer.test.js
node web/assistant-demo.test.js
node web/shortcut-hints.test.js
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-portable.test.js
node web/desktop-pet.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
node web/tools/i18n-lint.mjs
```
- **通过标准**：全部编译、测试与 i18n lint 100% PASS。

### P0-3：`GameMaker` 与 `demo-games.js` 无 Phaser 运行闭环核查
逐行审查 `web/static/demo-games.js` 与 `web/static/demo-designer.js`：
- [ ] `demo-games.js` 不再请求 `/vendor/phaser/phaser.min.js`，`dgLaunch` 直接注入目标游戏脚本，`dgStopGame` 干净调用 `dispose()`、关闭追踪到的 `AudioContext`、解除测试台暂停。
- [ ] `demo-designer.js::mainTemplate(id)` 生成的是合法无语法错误的纯 Canvas 2D / `PetKit` 插件脚本，同步调用 `TRGames.register`，返回 `{ dispose() }` 且清理所有 `rAF` 与键盘监听（防预览重启后泄漏监听）。
- [ ] `demo-designer.js::dgnPreviewRun()` 在未加载 Phaser 时可正常走磁盘 URL 与内存 Blob URL 两条预览路径。
- [ ] 「恢复内置示例」按钮调用 `POST /api/games/seed` 后不会覆盖用户已修改的磁盘游戏目录。
- [ ] 后端 `internal/api/games/register.go` 不会删除磁盘上任何已有目录，且对旧磁盘中可能残留 `"phaser": false` 字段的 `game.json` 仍能容错加载。

### P0-4：`PetFighter` 与 `PetBeatEmUp` 多图集（`sheets.combat`）加载真实性核查
逐行审查 `web/static/pet-kit/pet-runtime.js`、`web/games/PetFighter/main.js`、`web/games/PetBeatEmUp/main.js`：
- [ ] `pet-runtime.js::resolveSheetFileName` 不含任何 `/api/` 或宿主硬编码（`web/pet-kit-portable.test.js` 必须 PASS）。
- [ ] `PetFighter` 与 `PetBeatEmUp` 在加载自定义多图集 Pet 时，确实遍历 `sprite.sheets` 并通过 `host.petAssetUrl(petId, sh.fileName)`（而非 raw `sh.path`）加载每个扩展图集（防止触发后端 `400 invalid asset path`）。
- [ ] 绘制角色帧时确实依据 `clock.getCurrentFrame().sheet` 选取对应的已加载图集图像，且在扩展图集尚未加载完毕或加载失败时优雅回退至主图集而不抛异常。

---

## 3. P1 质量与同步核对项

- [ ] **Map Editor（`tilemap_editor.js`）完整性**：仅移除了 Phaser 4 文案和代码片段，画布绘制、图层、调色板、Tiled JSON 导入导出、缩放隔离（`#tilemap-canvas`）未受任何破坏。
- [ ] **i18n 双语完整性**：修改后的 `designerExample*` 键在 `en` / `zh` 中语义准确且无未闭合符号。
- [ ] **文档同步**：`AGENTS.md`、`PROJECT_MAP.md`、`docs/gamedemo-progress.md` 已按“单行替换最后核对 + 追加 changelog”规则更新；`docs/fighter-lab-plan/README.md` 状态准确。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 1（M1）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| 零 Phaser / `Unit01~06` / 根目录 `games/` 扫描 | PASS/FAIL | |
| 全变体 Go 编译与 `-race` 测试 | PASS/FAIL | |
| 全量 JS 单测 + `pet-kit-portable` + `i18n-lint` | PASS/FAIL | |
| `GameMaker` / `Map Editor` / `demo-games` 代码审查 | PASS/FAIL | |
| `PetFighter` & `PetBeatEmUp` 多图集加载审查 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M1 闭环！更新 `docs/fighter-lab-plan/README.md` Phase 1 为 `PASS` 后允许开启 Phase 2（`pet-kit` 调试与 Dummy 内核）实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
