## 2026-12-30 — `pet-kit` Phase 4 独立审核 `PASS` 与 P1/P2 收口

- `web/static/demo-games.js`：`host.llmChat` 支持透传可选 `req.signal`（同步更新 `web/demo-games.test.js`）。
- `web/games/PetFighter/main.js`：`maybeSpeakLine` 改经 `host.llmChat` 调用（不再绕过适配器直接 `fetch`）；`openRemapModal` 新增 `Gamepad` 按键重映射分区（`rAF` 捕获按键索引、`Esc` 取消、恢复默认与清理防泄漏）；程序化兜底绘制蹲防判定改为 `fighter.displayAnim === 'block-low'`。
- `docs/gamedemo-progress.md`：补全 API 与 Game Designer 栏中的 `PetFighter` 说明。

## 2026-12-30 — `pet-kit` Phase 4：`host.petKit`、`phaser: false` 免加载直启与 `PetFighter` 内嵌演示插件

- **`internal/api/games/register.go`**：`gameManifest` 与 `gameSummary` 新增可选 `Phaser *bool`（`json:"phaser,omitempty"`），缺省省略保持既有游戏兼容；新增 `TestListGames_PhaserFlagPassthrough` 与 `TestSeedEmbeddedPetFighter`。
- **`web/static/demo-games.js` 与 `web/static/demo-designer.js`**：`dgMakeHost` 透传 `petKit: window.PetKit || null`、`getPetManifest(petId)` → `/api/pet/manifest/{id}`、`getPetInstances()` → `getPetState()`；`dgLaunch` 与 `dgnPreviewRun` 在 `game.json` 声明 `phaser: false` 时跳过 `loadPhaser()`，其余游戏保持默认加载 Phaser。
- **`web/games/PetFighter/{game.json,main.js}`**：新增无 Phaser 街机格斗演示插件（PvAI/PvP/AIvAI/Training、动态聚合内置/自定义/场上 Pet、键盘双区与多手柄热插拔识别及按键重映射持久化、输入历史 HUD/判定框调试/出招表弹窗、默认关闭且 `textContent` 防 XSS 的可选 LLM 性格台词气泡、`dispose()` 全量释放与 `window.__trgame` 调试缝）。
