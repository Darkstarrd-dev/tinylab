## 2026-12-31 — 启动自动补种非 `UnitNN` 内嵌 Demo 并修复 Games 下拉首载空白

- `internal/api/games/register.go` 抽出 `SeedMissingGames` 并新增 `SeedAutoDemosFromEmbedded`：启动时自动将 `web/games/` 中非 `Unit01..Unit99` 的缺失内嵌 Demo（含 `PetFighter` 与 `PetBeatEmUp`）补种进已有/新建 `gamesDir`（不覆盖用户已修改目录）；`Unit01~06` 维持 Designer `Example Unit` 按需 `POST /api/games/seed`。
- `internal/app/app.go` 在 `games.SetEmbeddedGames(sub)` 后调用 `games.SeedAutoDemosFromEmbedded`，同步更新 `internal/api/router_demo.go` 注释与 `internal/api/games/register_test.go`（`TestSeedAutoDemosFromEmbedded_ExistingDir`）。
- `web/static/demo-games.js::dgRenderSelect` 修复初始空 `<select>`（`value === ''`）导致 `renderCustomSelectHtml` 触发器首载空白的缺陷，并在重绘与 `Reload` 后同步调用 `syncCustomSelect`；`web/static/style-demo.css` 恢复 `.dg-select-wrap .custom-select-menu` 细滚动条以提示可滚动。
- 同步 `web/demo-games.test.js`（新增 `dgRenderSelect` 首载默认与选中保持用例）与 `docs/gamedemo-progress.md`。

- **独立终审 `PASS` 收口**：`web/games/PetBeatEmUp/main.js::hydrateFromHost` 为 `host.loadState`/`getPetState`/`getPetManifest` 包裹 `Promise.resolve().then(...)` 防御同步抛错，并在 `rosterSignature` 未变更时跳过二次 `startRun()` 避免重置玩家刚开局进度。

## 2026-12-30 — `pet-kit` Phase 5：`PetBeatEmUp` 2.5D 清版横版闯关 Demo 登记

- 新增内嵌无 Phaser 插件 `web/games/PetBeatEmUp/{game.json,main.js}`（`phaser: false`），完整复用 `host.petKit` 六模块实现 3 区域锁屏波次卷轴、双阶段 Boss、纵深拾取、快捷必杀/搓招、手柄热插拔、高分持久化（失败静默降级）与 `dispose()` 释放。
- `internal/api/games/register_test.go` 新增 `TestSeedEmbeddedPetBeatEmUp` 校验嵌入 manifest 与播种列表。
- 同步更新 `docs/gamedemo-progress.md` §1/§8 登记 `PetBeatEmUp`。

## 2026-12-30 — `pet-kit` Phase 4 独立审核 `PASS` 与 P1/P2 收口

- `web/static/demo-games.js`：`host.llmChat` 支持透传可选 `req.signal`（同步更新 `web/demo-games.test.js`）。
- `web/games/PetFighter/main.js`：`maybeSpeakLine` 改经 `host.llmChat` 调用（不再绕过适配器直接 `fetch`）；`openRemapModal` 新增 `Gamepad` 按键重映射分区（`rAF` 捕获按键索引、`Esc` 取消、恢复默认与清理防泄漏）；程序化兜底绘制蹲防判定改为 `fighter.displayAnim === 'block-low'`。
- `docs/gamedemo-progress.md`：补全 API 与 Game Designer 栏中的 `PetFighter` 说明。

## 2026-12-30 — `pet-kit` Phase 4：`host.petKit`、`phaser: false` 免加载直启与 `PetFighter` 内嵌演示插件

- **`internal/api/games/register.go`**：`gameManifest` 与 `gameSummary` 新增可选 `Phaser *bool`（`json:"phaser,omitempty"`），缺省省略保持既有游戏兼容；新增 `TestListGames_PhaserFlagPassthrough` 与 `TestSeedEmbeddedPetFighter`。
- **`web/static/demo-games.js` 与 `web/static/demo-designer.js`**：`dgMakeHost` 透传 `petKit: window.PetKit || null`、`getPetManifest(petId)` → `/api/pet/manifest/{id}`、`getPetInstances()` → `getPetState()`；`dgLaunch` 与 `dgnPreviewRun` 在 `game.json` 声明 `phaser: false` 时跳过 `loadPhaser()`，其余游戏保持默认加载 Phaser。
- **`web/games/PetFighter/{game.json,main.js}`**：新增无 Phaser 街机格斗演示插件（PvAI/PvP/AIvAI/Training、动态聚合内置/自定义/场上 Pet、键盘双区与多手柄热插拔识别及按键重映射持久化、输入历史 HUD/判定框调试/出招表弹窗、默认关闭且 `textContent` 防 XSS 的可选 LLM 性格台词气泡、`dispose()` 全量释放与 `window.__trgame` 调试缝）。
