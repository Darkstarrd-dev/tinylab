## 2027-01-01 — Phase 5 独立终审 `PASS` 封板

- 确认终审 `PASS`（0 P0 / 0 P1），收口 3 条纯指南/Pages 侧 P2 后整套 5 阶段工程正式封板，游戏插件与 `Fighter Lab` 未改动。

## 2026-12-31 — Phase 5 全仓封板核对

- 未改动 `web/games/*` 或 `Fighter Lab` 源码；新增的 `docs/pet-creation-guide/` 与 `.github/workflows/pages.yml` 为纯外部离线文档/Pages 站点，不进入 `//go:embed`；全量 `demo-games`/`demo-designer`/`fighter-lab*` 回归测试均绿灯通过。

## 2026-12-31 — Phase 3 独立审核整改（P0-5a / P0-5b 与 P2-1）

- **P0-5a 修复**：在 `web/games/PetFighter/main.js`、`web/games/PetBeatEmUp/main.js` 与 `web/static/demo-fighter-lab-pack.js` 的 `makePaletteVariant` / `makePaletteVariantEntry` 中新增 `stripBaseArchetypeDefaults`，跨原型派生 `Noir (rushdown)` / `Crimson (heavy)` 时自动剥离基座 `stats`、`skills` 与 `combat.aiStyle`（同步剥离 Fighter Lab 的 `rawManifest`），保留 `sprite`/`animations`/`triggers`/`pushbox`/`hurtbox*`/`locomotion`/`persona`，彻底消除双原型技能堆叠（26 招→干净 13 招）与属性/AI 风格失效。
- **P0-5b 修复**：在 `web/games/PetFighter/main.js` 新增 `pickInitialP2Choice`，默认单实例开局时优先选择与 P1 外观不同（`petId` 或 `paletteFilter`）且原型不同的条目（自动选中 `Noir Ojousama (Rushdown)`，不再与 `inst:default` 撞车为原色双打）。
- **P2-1 优化**：`web/static/demo-fighter-lab.js` 绘制镜像 P2 Dummy 且原资产无滤镜时临时叠加微冷色滤镜，方便调试重叠帧判定框时区分 P1/P2。
- 在 `web/fighter-lab-pack.test.js`（新增用例 12）与 `web/demo-games.test.js` 补齐使用真实 `neko-ojousama/pet.json` 驱动的端到端回归断言。

## 2026-12-31 — Phase 3 默认内置宠升级与多角色异色镜像变体适配

- `web/static/demo-fighter-lab-pack.js`、`web/static/demo-fighter-lab.js`、`web/games/PetFighter/main.js`、`web/games/PetBeatEmUp/main.js` 彻底移除旧 `builtin-tinylab`/`builtin-neko`/`.svg` 引用，默认加载内嵌 4 图集 `builtin-neko-ojousama`（保留完整 `sprite.sheets` 与 `manifest` 技能表）。
- 仅存在默认内置宠时自动派生同素材异色镜像变体（`Noir Ojousama` `rushdown` + `Crimson Ojousama` `heavy`，通过 Canvas `ctx.filter` 安全着色与独立状态恢复区分 P1/P2 及敌兵，保证三原型完整可玩）。
- 同步更新 `web/fighter-lab-pack.test.js`、`web/fighter-lab.test.js` 与 `web/demo-games.test.js` 验证绿灯。

## 2026-12-31 — Fighter Lab Phase 4：画布直拖判定框、内存调参导出与快捷键体系封板

- **独立终审复审 `PASS` 收口（0 P0 / 0 P1）**：Phase 1–4 全部通过独立终审 `PASS`，同步 `docs/fighter-lab-plan/README.md` Phase 4 为 `PASS` 并移除 `PROJECT_MAP.md` §23 占位条目。

- **独立终审 `FAIL` 整改（2 P0 + 4 P1 + 2 P2 全收口）**：`appendBoxEditor` 改实时 `readCurrentBox()` 消除过期闭包覆盖；`rebuildMatch` 支持 `preserveEditSession`，切换 Dummy P2 保留 P1 编辑态（回切 `__mirror__` 同步镜像）、`Refresh` 脏态先弹窗确认、移除非 P1 临时包不丢编辑；`minScreenSize` 按 `effZoom` 缩放消除极值锚边跳动；拾框/悬停遵守图层显隐开关且 `setEditTarget` 自动开启对应图层；`change`/非法帧窗强制回滚聚焦输入框显示值；`syncTuneInputsInPlace` 实时同步 `.flab-box-card.is-dirty` 与 `<summary>` `*`；同步更新 `docs/fighter-lab-plan/README.md` Phase 3 为 `PASS`、`docs/assistant-architecture.md` `pet-kit` 为 `v0.5.0`、`docs/gamedemo-progress.md` 补列 `./internal/harness/...`。回归 `web/fighter-lab.test.js` 扩至 9/9。

- 新增 `web/static/demo-fighter-lab-editor.js`（双环境纯数学/编辑会话/脏 Diff/三档还原/三粒度 JSON 导出引擎），严格匹配 `pet-kit/combat-core.js::worldBoxFromLocal` 左右镜像与 Y 向上为负约定，严守零后端写接口。
- 升级 `web/static/demo-fighter-lab.js` 与 `web/static/style-fighter-lab.css`：画布指针直拖/8 手柄缩放（含常驻幽灵 Hitbox 与坐标浮标）、内置第 5 标签页 `调参导出（Tune & Export）`（脏高亮、三档还原、`combat`+`frameData`+`hit`+`hitbox`+`projectile` 表单、三粒度复制与临时 Blob 下载即时释放）及切换角色 `confirmModal` 脏保护。
- 全链路接线 `index*.html`、`internal/feature/feature.go`、`web/static/shortcut-hints.js`（`fighterLab` 上下文 + `flab.*` 注册）与 `web/static/i18n.js` 配对中英文词条。
- 新增 `web/fighter-lab-editor.test.js`（5/5）并扩展 `web/fighter-lab.test.js`（8/8）、`web/shortcut-hints.test.js`；全量 JS 测试与 `i18n-lint` 绿灯。

## 2026-12-31 — Fighter Lab Phase 3：`Fighter Lab / 格斗调试台` 主工作台与纯前端内存解包器

- **独立审核 `FAIL` 整改（2 P0 + 3 P1 + 3 P2 全收口）**：修复 `selectDemoTool` 提前覆写 `demoActiveTool` 导致的 `cleanupFighterLab()` 漏调（`app-demo.js`/`app-router.js`）；为 `.flab-modal` 与 `flab-stage-fullscreen` 增加 capture 阶段 `Escape` 拦截防止穿透至 `shutdownServer()`；`resolveSheetMeta` 对齐后端 `buildSheetPlan` 补建隐式默认图集；`loadHostPetCatalog` 兼容空 `sheets: {}` 且 `renderQaTab` 对单图宠物零误报；`Full HP`/`Reset Round` 修复 KO 与 `match_end` 状态恢复；暂停态施放即时同步首帧精灵；`normalizeEntryPath`/`stripCommonTopDir`/`hasOwn`/`totalDeclared` 安全加固及 `crouchOnly`/`airOnly` 指令前缀；回归测试扩至 `fighter-lab-pack.test.js` 17/17 与 `fighter-lab.test.js` 7/7。

- 新增纯前端内存解包与 v3 规范体检模块 `web/static/demo-fighter-lab-pack.js`（Store + `DecompressionStream('deflate-raw')` 流式解压、`webkitdirectory` 文件夹加载、Blob URL 集中回收、安全护栏、`validatePetBundle` 与 `loadHostPetCatalog`）。
- 新增多栏格斗调试主工作台 `web/static/demo-fighter-lab.js` 与严格 `.flab-root` 作用域样式 `web/static/style-fighter-lab.css`：实战/纯动画双模式、8 项独立图层开关、暂停/`+1f`/慢放、帧时间轴与 Fallback 高亮、三格式指令表与一键施放/动画预览/循环施放、Dummy 6 态防御/姿态/距离/固定血 KO/Reversal/AI 对练、打击效果与帧差读数/120 条事件流、包体检 QA、作用域键鼠/手柄改键弹窗及 Phase 4 `tune` 扩展挂载槽；全程 `createElement`/`textContent` 防 XSS，零后端写接口。
- 全链路接线 `index.html`/`index-nopg.html`/`app-demo.js`/`app-router.js`/`app-ui-bridge.js`/`internal/harness/ui_control.go`/`internal/feature/feature.go`/`i18n.js`；新增 `web/fighter-lab-pack.test.js` 与 `web/fighter-lab.test.js`（共 18 项测试通过）。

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
