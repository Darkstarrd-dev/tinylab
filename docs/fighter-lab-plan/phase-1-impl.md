# Phase 1（M1）详细实施文档：移除 Phaser 引擎与旧示例 + 既有游戏系统改造 + 双 Demo 多图集补齐

> **阶段定位**：彻底清除仓库内的 Phaser 引擎 vendor、内嵌 Phaser 教学示例（`Unit01~06`）与仓库根目录追踪的 26 个旧 Phaser 游戏目录；收口后端 `internal/api/games` 与前端 `demo-games.js` 插件宿主；改造保留的 `GameMaker`（纯 `PetKit`/Canvas 2D 模板 + 恢复内置示例按钮）与 `Map Editor`（去除 Phaser 文案与代码片段，保留通用 Tiled JSON 导出）；并同步修补 `PetFighter` 与 `PetBeatEmUp` 仅加载主图集而未切换 `sheets.combat` 的多图集缺陷。
>
> **前置条件**：无前置阶段（本阶段为首轮实施）。开工前须先阅读 [`README.md`](README.md) 与 `AGENTS.md`。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. **删除 Phaser 引擎与全部旧 Phaser Demo**：
   - 删除 `web/static/vendor/phaser/`（`phaser.min.js`、`README.md`、`LICENSE`）
   - 删除 `web/games/Unit01/` ~ `web/games/Unit06/`（6 个目录共 12 个文件）
   - 删除仓库根目录 git 追踪的 26 个旧 Phaser 游戏目录：`games/`（167 个文件，保持 `.gitignore` 中 `/games/` 规则不动）
2. **清理后端 `internal/api/games` 与启动注释**：
   - `internal/api/games/register.go` 移除 `Phaser *bool` 字段与 `exampleUnitRe` 过滤逻辑
   - `internal/api/router_demo.go`、`internal/app/app.go` 清理陈旧的 `Unit01~06` 注释
   - 更新 `internal/api/games/register_test.go`
3. **清理前端游戏插件宿主 `web/static/demo-games.js`**：
   - 移除 Phaser 懒加载、Phaser 音频销毁兼容、`host.phaser` 与 `meta.phaser === false` 分支
   - 更新 `web/demo-games.test.js`
4. **改造 `GameMaker`（`web/static/demo-designer.js`）与 `Map Editor`（`web/static/utility/editor/tilemap_editor.js`）**：
   - `GameMaker` 新建项目模板改为纯 `PetKit`/Canvas 2D（无 Phaser，返回 `{ dispose() }`）；预览管线去除 `loadPhaser`；顶部「Example Unit」按钮改为「恢复内置示例（PetFighter / PetBeatEmUp）」
   - `Map Editor` 移除 Phaser 4 副标题与代码片段，保留全部 Tiled TMJ JSON 编辑与导出功能
   - 更新 `web/static/style-editor.css`、`web/static/i18n.js` 与 `web/demo-designer.test.js`
5. **补齐 `PetFighter` 与 `PetBeatEmUp` 的 `.codex-pet` v3 多图集加载**：
   - 在 `web/static/pet-kit/pet-runtime.js` 新增零依赖辅助函数 `resolveSheetFileName(profile, sheetKey)`
   - 清理 `web/games/PetFighter/{game.json,main.js}` 与 `web/games/PetBeatEmUp/{game.json,main.js}` 中的 `"phaser": false` 与 Phaser 注释，并将两者升级为按 `sprite.sheets` 完整加载所有图集文件并依据 `clock.getCurrentFrame().sheet` 动态取图绘制

### Out of Scope（本阶段严禁越界）
- **不要**在 `combat-core.js` / `ai-brain.js` / `render2d.js` 中提前添加 Phase 2 的 `forceSkill`、`createDummyController`、帧差优势或分层 `drawDebugBoxes` 开关。
- **不要**提前创建 `Fighter Lab` 页面、导航入口、ZIP 解包器或判定框编辑器（留待 Phase 3–4）。
- **不要**修改 `web/static/assistant-demo.js`（Demo 2D 精灵测试台保持零回归原样运行）。
- **不要**在 Go 运行时自动删除用户本地 `{configDir}/games/` 目录中已有文件。

---

## 2. 任务 1：彻底删除 Phaser vendor 与旧 Phaser Demo 目录

### 2.1 `[DELETE]` 以下路径全部从仓库移除
1. `web/static/vendor/phaser/`（整个目录：`phaser.min.js`、`README.md`、`LICENSE`）
2. `web/games/Unit01/`、`web/games/Unit02/`、`web/games/Unit03/`、`web/games/Unit04/`、`web/games/Unit05/`、`web/games/Unit06/`
3. 仓库根目录追踪的 `games/` 下的全部 26 个旧 Phaser 游戏目录（`arpg-zelda`、`avg-visual-novel`、`breakout`、`command-quest`、`farm-story`、`fighter-kof`、`fighter-sf`、`metalslug`、`monopoly`、`pinball`、`platformer-mario`、`puzzle-bubble`、`puzzle-match3`、`puzzle-puyo`、`puzzle-tetris`、`racing-pseudo3d`、`racing-topdown`、`roguelike-shiren`、`rpg-dq`、`rts-battle`、`srpg-campaign`、`srpg-fe`、`stg-horizontal`、`stg-vertical`、`survivor`、`tower-defense`）：
   - 确认删除后 `git ls-files games/` 输出为 **0 行**。
   - 确认 `.gitignore` 第 86 行 `/games/` 仍保留（确保开发机运行时创建的 `{configDir}/games/` 不会被误追踪）。
   - 确认 `web/games/` 下仅剩 `PetFighter/` 与 `PetBeatEmUp/` 两个目录（`web/games.go` 的 `//go:embed all:games` 继续自动内嵌这两个目录）。

---

## 3. 任务 2：后端 `internal/api/games/` 清理与测试更新

### 3.1 `[MODIFY]` `internal/api/games/register.go`
1. **移除 `Phaser` 字段**：
   - `gameManifest`（当前 L70-76）删除 `Phaser *bool` 字段；
   - `gameSummary`（当前 L79-86）删除 `Phaser *bool` 字段；
   - `loadManifest`（当前 L208-216）不再填充 `Phaser`。
   - *(注：Go `encoding/json` 默认忽略未知字段，因此即使旧磁盘游戏目录的 `game.json` 中还留有 `"phaser": false` 或 `"phaser": true`，反序列化仍保持完全兼容不报错。)*
2. **清理 `exampleUnitRe` 与播种函数注释**：
   - 删除 `exampleUnitRe`（当前 L338）；
   - `SeedAutoDemosFromEmbedded(gamesDir, warnf)` 保留导出函数签名（兼容 `internal/app/app.go` 调用点），内部直接委托 `SeedFromEmbedded(gamesDir, warnf)`（因为内嵌集 `web/games/` 现已全部为内置原生 Pet Demo：`PetFighter`、`PetBeatEmUp`），更新函数注释说明“将内嵌内置 Demo 补种至 `gamesDir`，已存在目录永不覆盖”；
   - `POST /api/games/seed`（`seedExamples`）行为不变：复制缺失的内嵌 Demo 到 `gamesDir`、跳过已有目录并返回 `{"seeded":[...],"skipped":[...]}`，供 GameMaker 的「恢复内置示例」按钮按需找回误删的 `PetFighter`/`PetBeatEmUp`。

### 3.2 `[MODIFY]` `internal/api/router_demo.go` 与 `internal/app/app.go`
- 更新 `router_demo.go:24` 与 `app.go:435-437` 中提及 `Unit01~06` / `Unit01..Unit99` 的注释为当前态（内嵌内置 Demo 为 `PetFighter` 与 `PetBeatEmUp`，启动时自动补种缺失目录，GameMaker 按钮可按需恢复）。

### 3.3 `[MODIFY]` `internal/api/games/register_test.go`
- 删除 `TestListGames_PhaserFlagPassthrough`（当前 L349-371）；
- 更新 `TestSeedEmbeddedPetFighter`（当前 L373-419）与 `TestSeedEmbeddedPetBeatEmUp`（当前 L421-457）：移除对 `m.Phaser` 和列表项 `g["phaser"]` 的断言，**新增断言**：`web.Games` 内不再包含 `Unit01`~`Unit06`（`games/Unit01/game.json` 不存在），且 `PetFighter` / `PetBeatEmUp` 均正常内嵌并列出；
- 更新 `TestSeedAutoDemosFromEmbedded_ExistingDir`（当前 L459-510）：不再测试 `Unit01` 过滤，聚焦验证内嵌集全部自动补种且已存在的用户目录（如 `legacy`）绝不被覆盖。

---

## 4. 任务 3：前端游戏宿主 `web/static/demo-games.js` 去 Phaser 收口

### 4.1 `[MODIFY]` `web/static/demo-games.js`
1. **文件头注释**（L1-47）：移除 `Phaser.Game` / `host.phaser` 描述，明确游戏插件为原生 Canvas 2D / `host.petKit` 驱动，`launch(host)` 返回 `{ dispose() }`（或其 Promise）。
2. **移除 Phaser 全局状态与加载器**：
   - 删除 `dgPhaserPromise`（L132）；
   - 删除 `dgLoadPhaser()`（L193-200）；
   - 删除 `window.__dgames.loadPhaser`（L593）。
3. **清理 `dgMakeHost(id, stageEl)`**（L231-288）：
   - 移除 `phaser: window.Phaser || null` 属性；
   - 保留全部其余宿主接口：`container`, `width`, `height`, `petKit`, `saveState`, `loadState`, `petAssetUrl`, `getPetState`, `getPetManifest`, `getPetInstances`, `llmChat`, `getAssistantConfig`。
4. **简化 `dgLaunch(id)`**（L298-334）：
   - 删除 `meta.phaser === false ? Promise.resolve() : dgLoadPhaser()` 分支，直接调用 `dgLoadGame(meta.id, meta.entry, meta.v)` 启动游戏；
   - 保留同步/Promise `launch(host)` 返回值兼容、暂停测试台 `__ademo.setPaused(true)` 与错误状态栏展示。
5. **简化 `dgStopGame()` 与 `dgKillAudio()`**（L50-127, L336-364）：
   - 保留 `dgPatchAudio` 与 `dgAudioContexts` WebAudio 上下文自动追踪与清理（原生游戏也可能使用 `AudioContext`）；
   - 移除 `dgKillAudio` 和 `dgStopGame` 中针对 Phaser `SoundManager`（`handle.sound.stopAll()` / `handle.game.sound`）的兼容代码；
   - 句柄销毁优先调用 `if (h && typeof h.dispose === 'function') h.dispose();`（并保留安全兜底 `else if (h && typeof h.destroy === 'function') h.destroy(true);` 以兼容任何自定义实现 `destroy` 的第三方脚本，或仅当 `typeof h.dispose === 'function'` 时调用；**要求**：文档和模板统一契约 `{ dispose() }`，测试断言 `dispose()` 必被调用）。

### 4.2 `[MODIFY]` `web/demo-games.test.js`
- 移除 `vendored Phaser bundle + README + LICENSE exist` 用例（L70-76），替换为 **`vendored Phaser directory is removed`** 断言（`assert.strictEqual(fs.existsSync(path.join(STATIC, 'vendor/phaser')), false)`）；
- 更新 `__dgames` 缝断言：确认 `dg.injectScript` 存在且 `dg.loadPhaser === undefined`；
- 更新 `makeHost` 断言：确认 `host.phaser === undefined` 且 `host.petKit` 正常暴露；
- 更新 `launch` 测试：验证启动游戏直接注入 `/games/<id>/<entry>?v=...`，绝不注入 `phaser.min.js`，且停止时正常调用 `dispose()` 并恢复 `__ademo.setPaused(false)`。

---

## 5. 任务 4：改造 `GameMaker`（`demo-designer.js`）与 `Map Editor`（`tilemap_editor.js`）

### 5.1 `[MODIFY]` `web/static/demo-designer.js`
1. **文件头注释与预览区注释**（L1-7, L830, L1132）：去除 Phaser 描述，改为“Canvas 2D / PetKit 游戏插件预览”。
2. **重写 `mainTemplate(id)`（当前 L223-263）为纯 `PetKit` / Canvas 2D 模板**：
   - 不引用 `host.phaser` 或 `Phaser`；
   - 在 `host.container` 内创建 `<canvas>`（带 DPR 适配），使用 `requestAnimationFrame` 实现一个可立即运行、支持 `WASD`/方向键移动小方块（或借助 `host.petKit` 渲染）的最小示例；
   - 严格暴露 `window.__trgame = { getState, dispose }`，并在 `launch(host)` 中返回 `{ dispose() }`（取消 `rAF`、解绑 `keydown`/`keyup`、清空 `host.container`）。
3. **清理 `dgnNewProject()`（当前 L763-786）**：
   - 生成的 `game.json` 保持 `{"id": id, "title": id, "version": "0.1.0", "entry": "main.js"}`（无需 `"phaser"` 字段）。
4. **清理 `dgnPreviewRun()`（当前 L864-974）**：
   - 入口前置检查改为 `if (!seam || typeof seam.injectScript !== 'function' || typeof seam.makeHost !== 'function')`（移除 `seam.loadPhaser` 检查）；
   - 移除所有 `usePhaser`、`j.phaser === false`、`seam.loadPhaser()` 相关逻辑；
   - 保留内存编辑 Blob URL 注入（含回退）与磁盘 `?v=Date.now()` 重载语义，保留 Console 捕获与 `dgnPreviewStop()` 清理。
5. **清理 `dgnKillPreviewAudio()`（当前 L838-853）**：移除 Phaser `handle.sound` 分支，保留 `dgKillAudio(handle)` 调用。
6. **改造原「Example Unit」按钮（当前 L1194-1248）**：
   - 按钮类名 `.dgn-example-unit` 与位置（与 collapse explorer 同列）保留，点击仍调用 `POST /api/games/seed`；
   - 文案与默认回退文案改为「Restore built-in demos / 恢复内置示例」（种子完成后刷新左侧树并提示恢复了 `PetFighter` / `PetBeatEmUp`，若均已存在提示「Built-in demos already exist / 内置示例已存在」）。

### 5.2 `[MODIFY]` `web/static/style-editor.css`、`web/static/i18n.js`、`web/demo-designer.test.js`
- `web/static/style-editor.css:745`：更新注释去除 `Phaser` 字样。
- `web/static/i18n.js`：更新 `en` 与 `zh` 两套词条：
  - `designerExampleUnits`: `'Restore built-in demos'` / `'恢复内置示例'`
  - `designerExampleSeeding`: `'Restoring built-in demos…'` / `'正在恢复内置示例…'`
  - `designerExampleSeeded`: `'Restored {0} built-in demo(s)'` / `'已恢复 {0} 个内置示例'`
  - `designerExampleExists`: `'Built-in demos already exist'` / `'内置示例已存在'`
  - 保留原有 key 名，确保无断链且 `en`/`zh` 100% 配对。
- `web/demo-designer.test.js`：
  - 移除 `__dgames` 对 `loadPhaser` 的断言，保留 `injectScript`；
  - `main.js` 模板断言改为验证不含 `Phaser.Game`，包含 `TRGames.register`、`launch: function (host)`、`canvas`、`requestAnimationFrame`、`dispose`、`window.__trgame`；
  - 预览管线断言改为验证不含 `loadPhaser`，保留 `URL.createObjectURL`、`injectScript`、`makeHost`、`did not call TRGames.register`。

### 5.3 `[MODIFY]` `web/static/utility/editor/tilemap_editor.js`
- 文件头注释（L1-8）：改为通用 Tiled JSON（TMJ）正交瓦片地图编辑器说明，移除 `this.load.tilemapTiledJSON` / `Phaser` 注释。
- 顶部副标题（L472）：将 `Tiled JSON → Phaser` 改为 `Tiled JSON (TMJ)`。
- 侧栏提示区（L516-535）：移除 `Phaser 4 snippet` 代码框；保留简明的 Tiled TMJ 导出结构说明（正交网格、图层顺序、spacing/margin 保留、标准 Tiled JSON 兼容）。
- **保持 100% 功能不变**：画布绘制、调色板、图层增删隐藏排序、导入/导出 JSON、localStorage 恢复、缩放隔离（`#tilemap-canvas`）与 `TilemapEditor.renderTilemap/cleanupTilemap` 均不受影响。

---

## 6. 任务 5：补齐 `PetFighter` 与 `PetBeatEmUp` 的 `.codex-pet` v3 多图集加载

### 6.1 背景与根因（已审计确认）
- 后端 `internal/pet/store.go` 在导入多图集 `.codex-pet` 包时，会将扩展图集平铺落盘为 `{petsDir}/custom/{id}/sheet-<idx>-<sanitizedKey>.<ext>`，并在 `GET /api/pet/state` 返回的 `config.customPets[].sprite.sheets[sheetKey].fileName` 中给出精确文件名；`GET /api/pet/assets/{id}/{fileName}` 严格校验仅允许访问主 `fileName` 或 `sprite.sheets[*].fileName`。
- 此前 `PetFighter/main.js` 与 `PetBeatEmUp/main.js` 仅加载了主图集 `cp.fileName`，渲染时忽略了 `SpriteClock.getCurrentFrame().sheet`，导致带有独立 `sheets.combat`（例如 `256×256` 战斗图集）的 v3 Pet 包在两款游戏中会错误地从 `192×208` 主图集裁切战斗帧！

### 6.2 `[MODIFY]` `web/static/pet-kit/pet-runtime.js`（零依赖新增辅助函数）
新增并导出 `resolveSheetFileName(profile, sheetKey)`：
```js
function resolveSheetFileName(profile, sheetKey) {
  if (!profile || typeof profile !== 'object') return '';
  var sheets = profile.sheets || (profile.sprite && profile.sprite.sheets) || {};
  var key = sheetKey || profile.defaultSheet || (profile.sprite && profile.sprite.defaultSheet) || '';
  if (key && sheets[key]) {
    return String(sheets[key].fileName || sheets[key].path || '');
  }
  var keys = Object.keys(sheets);
  if (keys.length > 0 && sheets[keys[0]]) {
    return String(sheets[keys[0]].fileName || sheets[keys[0]].path || '');
  }
  return '';
}
```
*(注意：`pet-runtime.js` 不拼接 `/api/pet/assets/` URL，只返回纯文件名，严格守住 `pet-kit` 零宿主耦合铁律！)*

### 6.3 `[MODIFY]` `web/games/PetFighter/{game.json,main.js}`
1. `game.json`：移除 `"phaser": false` 字段。
2. `main.js`：
   - 清理头部注释中的 `（无需 Phaser）` 字样；
   - 在 `hydrateFromHost` 组装 `customs` 与 `instances` 时保留 `sheets: (cp.sprite && cp.sprite.sheets) || null`；
   - 改造 `loadRosterAsset(item)`：
     - 若 `item.isSingleImage`（内置 SVG 或单图），保持原单图返回 `{ isSingleImage: true, primary: { source, width, height }, sheets: {} }`；
     - 若为 spritesheet / multi-sheet 包：收集需要加载的去重图集集合（主图集 `item.fileName` + `item.sheets` 中每个 `sheetKey -> sh.fileName`），并行通过 `assetLoader.load(item.petId, fileName)` 加载，返回 `{ isSingleImage: false, primary: primaryEntry, sheets: { [sheetKey]: loadedEntry, ... } }`（单张扩展图集加载失败时安全降级到 `primary`，不阻塞其他图集）；
   - 改造 `renderFighter(...)`：获取 `var frame = clock.getCurrentFrame()` 后，按 `var sheetEntry = (frame.sheet && asset.sheets && asset.sheets[frame.sheet]) || asset.primary` 选图，并用 `sheetEntry.source` 传给 `Render2D.drawPetFrame(...)`！

### 6.4 `[MODIFY]` `web/games/PetBeatEmUp/{game.json,main.js}`
1. `game.json`：移除 `"phaser": false` 字段。
2. `main.js`：
   - 清理头部注释中的 Phaser 字样；
   - 与 `PetFighter` 采用完全一致的多图集加载与绘制策略：`hydrateFromHost` 保留 `sheets`、`ensureActorVisual` 加载主图集 + 全部 `sheets[sheetKey].fileName`、`drawSpriteActor` 根据 `fr.sheet` 选用 `(asset.sheets && fr.sheet && asset.sheets[fr.sheet]) || asset.primary`。

---

## 7. 必须编写的测试与验证命令

### 7.1 新增/更新测试
- `internal/api/games/register_test.go`：验证移除 `Phaser` 字段、`Unit01~06` 不在内嵌集内、`PetFighter` & `PetBeatEmUp` 自动补种与已有目录不覆盖。
- `web/demo-games.test.js`：验证 `vendor/phaser` 已删除、`__dgames.loadPhaser` 不存在、`host.phaser` 不存在、直接加载原生插件、`dispose()` 正常清理。
- `web/demo-designer.test.js`：验证新模板为纯 Canvas 2D / `PetKit`（无 `Phaser.Game`）、预览无 `loadPhaser`、按钮接线完好。
- `web/pet-kit-core.test.js`：补充 `Runtime.resolveSheetFileName` 多图集命中/默认图集/空对象降级断言。
- 额外静态验证（可并入 `web/demo-games.test.js` 或专项断言）：验证 `PetFighter/main.js` 与 `PetBeatEmUp/main.js` 均读取 `frame.sheet`/`fr.sheet` 切换多图集且不含 `Phaser`。

### 7.2 必须全部通过的验证命令
```powershell
# 1. 零 Phaser 源码残留扫描（排除归档/变更日志/计划文档/只读参考与无关词 fileTransferPhaseRemote）
git grep -ni "phaser" -- ':!docs/archive/*' ':!docs/changelog/*' ':!docs/pet-kit-plan/*' ':!docs/fighter-lab-plan/*' ':!ref/*'
git ls-files games/
Test-Path web/static/vendor/phaser
Test-Path web/games/Unit01

# 2. Go 全变体编译与测试
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/api/games/... ./internal/api/editor/... ./internal/feature/... ./internal/pet/... ./internal/api/pet/...

# 3. JS 全量回归测试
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

---

## 8. 强制文档同步与交接自检表

- 更新 `AGENTS.md`（§架构文档清单 `gamedemo-progress.md` 行移除“Phaser v4 注意事项”）。
- 更新 `PROJECT_MAP.md`（顶部替换单行“最后核对”；更新 §10.26 `internal/api/games/`、§18.1 `web/games.go`、§18.2/§18.4 vendor 与 games 列表、§24 速查表）并追加流水到 `docs/changelog/PROJECT_MAP.md` 顶部。
- 更新 `docs/gamedemo-progress.md`（顶部替换单行“最后核对”；移除 Phaser vendor/Unit01~06/§6 Phaser v4 陷阱，更新为纯原生 Canvas 2D / `pet-kit` 插件体系与多图集支持）并追加流水到 `docs/changelog/gamedemo-progress.md` 顶部。
- 更新 `docs/fighter-lab-plan/README.md` Phase 1 实施状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] `web/static/vendor/phaser/`、`web/games/Unit01~06/`、根目录 `games/` 已彻底清除。
  - [ ] 全仓代码零 Phaser 残留引用。
  - [ ] `GameMaker` 可新建并预览纯 Canvas 2D 模板项目，「恢复内置示例」可补回 `PetFighter`/`PetBeatEmUp`。
  - [ ] `Map Editor` 保留完整 Tiled TMJ 导出且无 Phaser 残留。
  - [ ] `PetFighter` 与 `PetBeatEmUp` 均正确按 `frame.sheet` 加载并渲染多图集（含 `sheets.combat`）。
  - [ ] 未提前编写任何 Phase 2–4 代码。
