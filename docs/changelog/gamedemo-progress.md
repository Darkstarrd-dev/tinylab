## 2026-12-31 — Fighter Lab Phase 1：移除 Phaser 与旧示例、改造 GameMaker/Map Editor、双 Demo 多图集补齐

- 移除 `web/static/vendor/phaser/`、`web/games/Unit01~06/` 与根目录追踪的 `games/`（26 目录）；保留 `.gitignore` `/games/`，Go 运行时不自动删除用户本地磁盘目录。
- `internal/api/games/register.go` 删除 `Phaser *bool` 与 `exampleUnitRe`，`SeedAutoDemosFromEmbedded` 直接委托 `SeedFromEmbedded`；同步 `router_demo.go`、`app.go` 注释及 `register_test.go`。
- `web/static/demo-games.js` 移除 Phaser 懒加载、`host.phaser`、`meta.phaser === false` 与 Phaser `SoundManager` 分支，保留 WebAudio `AudioContext` 追踪与 `dispose()` 优先销毁契约。
- `web/static/demo-designer.js` 将新建项目模板改为纯 Canvas 2D/`PetKit`（DPR 自适应、`rAF`、`WASD`/方向键、`{ getState, dispose }`），预览移除 `loadPhaser`，原「Example Unit」按钮与 `i18n.js` 词条改为「恢复内置示例 / Restore built-in demos」。
- `web/static/utility/editor/tilemap_editor.js` 移除 Phaser 4 副标题与代码片段，保留全部 Tiled TMJ JSON 编辑与导出能力。
- `web/static/pet-kit/pet-runtime.js` 新增零依赖 `resolveSheetFileName(profile, sheetKey)`；`web/games/PetFighter` 与 `web/games/PetBeatEmUp` 移除 `"phaser": false` 与 Phaser 注释，按 `sprite.sheets` 去重并行加载全部图集并在渲染时依据 `frame.sheet`/`fr.sheet` 切图（单张失败安全降级 `primary`）。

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
