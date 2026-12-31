# Game Demo 进度文档

> Demo 页游戏插件架构的单一事实来源：游戏作为**磁盘插件**按需加载，改游戏代码不重编译、不重启进程。
> Demo 2D 精灵测试台（`web/static/assistant-demo.js`，现由 Desktop Pet 资产驱动）见 [`assistant-architecture.md`](assistant-architecture.md) §7，本文不重复；两者仅在暂停缝（§5）与 Demo 页共存布局上相交。
> 最后核对：2026-12-31（Phase 3 默认内置宠切换与多角色异色镜像变体适配：`PetFighter`、`PetBeatEmUp` 与 `Fighter Lab` 移除全部旧 SVG 硬编码，默认加载 4 图集 `builtin-neko-ojousama`，并在仅有默认宠时自动派生 `Noir Ojousama`（`rushdown`）与 `Crimson Ojousama`（`heavy`）同素材异色镜像变体。过程叙述见 docs/changelog/gamedemo-progress.md）。

## 1. 功能面总览

| 层 | 位置 | 职责 |
|---|---|---|
| 配置 | `internal/config/types.go`（`GamesDir` 根字段，`yaml/json:"gamesDir,omitempty"`）、`internal/config/paths.go`（`ResolveGamesDir` 三段式：空→`{configDir}/games`、相对→拼 configDir、绝对→原样） | 游戏插件根目录解析；存档目录恒为 `{configDir}/gamedata`（无配置项） |
| API | `internal/api/games/register.go`（`SeedGames/SeedMissingGames/SeedAutoDemosFromEmbedded/CtxWithSrcFS/SetEmbeddedGames`）、`internal/api/settings/register.go`（GamesDir 搬移 + 迁移后按需 SeedFromEmbedded）、`internal/app/app.go`（启动时 `fs.Sub(web.Games,"games")`→`games.SetEmbeddedGames` 并调用 `SeedAutoDemosFromEmbedded` 自动补种缺失内置 Demo） | `GET /api/games` 列表（扫目录+manifest 校验+entry mtime；自动忽略旧磁盘 `game.json` 未知字段）、`POST /api/games/seed` 补种（复制内嵌集 `PetFighter` 与 `PetBeatEmUp` 到磁盘，已存在跳过，返回 `{seeded,skipped}`）、`GET/PUT /api/games/{id}/state` 存档 KV（`fsutil.AtomicWrite`）；`GET /api/settings` 暴露 `gamesDir`/`configDir`，`PATCH /api/settings` 的 `gamesDir` 变更触发目录创建→顶层条目移动（`os.Rename` 失败回退递归拷贝）→已存在目标跳过不覆盖→空旧目录移除→空新目录 `SeedFromEmbedded` |
| 路由 | `internal/api/router.go` + `internal/api/router_demo.go` + `web/games.go` | `/api` 组内 `r.Route("/games", ...)`（继承鉴权+1MB cap，含 `POST /seed`）；`r.Get("/games/*")` 磁盘静态（`StripPrefix`+`http.Dir`，no-store，**不鉴权**，注册在 `serveUI` 通配之前）；`registerDemoStatic` 仅 `MkdirAll`+挂载静态；内置 Demo（`PetFighter`/`PetBeatEmUp`）启动时由 `app.go` 自动补种（不覆盖已有目录），亦可经 GameMaker「恢复内置示例」按钮调 `POST /api/games/seed` 按需找回 |
| Path Settings | `web/static/download.js`（`openPathSettingsModal` 的 `gamesDir` 行）、`web/static/settings/settings_modal.js`（`openPathModal` 全量 sections 含 `gamesDir`）、`web/static/i18n.js`（`gamesDir/gamesDirDesc/gamesDirMoved` en+cn） | 统一 Path Settings 弹窗：Default Games Dir 行（placeholder `configDir/games`），PATCH 后自动迁移磁盘内容 |
| 内嵌默认集 | `web/games.go`（无 build tag，`//go:embed all:games` → `web.Games`）、`web/games/PetFighter/`、`web/games/PetBeatEmUp/` | 编译期内嵌的两个原生 `pet-kit` / Canvas 2D Demo（`PetFighter` 街机格斗、`PetBeatEmUp` 2.5D 清版闯关），均支持 `.codex-pet` v3 多图集按 `frame.sheet`/`fr.sheet` 动态切图，默认使用 4 图集 `builtin-neko-ojousama` 并自动派生 `Noir Ojousama`/`Crimson Ojousama` 异色镜像变体区分对手与三原型 |
| 前端宿主 | `web/static/demo-games.js` | `window.TRGames` 注册表、游戏脚本直启注入（mtime 缓存击穿）、WebAudio 上下文追踪清理、host adapter、Demo 页游戏区 UI（选择/启动/停止/重载）、`__dgames` 测试缝 |
| Demo 页集成 | `web/static/app-demo.js`（`DEMO_TOOLS=[ademo,tilemap,design,fighterLab]` 下拉：`demoActiveTool/demoMenuOpen` 状态机、`renderDemoWithMenu` 按需渲染（ademo=Assistant Demo、tilemap=TileMap Editor、design=GameMaker、fighterLab=Fighter Lab）、`F6→toggleDemoMenu`）、`web/static/app-router.js`（`case ademo/tilemap/design/fighterLab→renderDemoWithMenu`、离开清理 `cleanupGameDesigner`/`cleanupFighterLab`）、`web/static/app-ui-bridge.js`+`internal/harness/ui_control.go`（`DEMO_SUBPAGES`/`uiPageSpecs` 含 `fighterLab`）、`web/static/auth.js`（`#demo-menu` 三件套：click/mousemove/keydown）、`web/static/style-editor.css`（`.dgn-root` 作用域）、`web/static/style-fighter-lab.css`（`.flab-root` 作用域）、`web/static/i18n.js`（`design/designer*` + `fighterLab/flab*` en+cn）、两个 index 变体 `.demo-nav-wrap#demo-menu`+`demo-designer.js`+`demo-fighter-lab-pack.js`+`demo-fighter-lab-editor.js`+`demo-fighter-lab.js` 脚本 | Demo 导航与 Utility/Gallery 同构：点击 toggle + 外部点击关闭 + Esc 关闭 + 页内再次触发 toggle；`localStorage.demoActiveTool` 记忆工具选择 |
| Fighter Lab（格斗调试台） | `web/static/demo-fighter-lab-pack.js`（UMD 内存解包器与 v3 体检器）、`web/static/demo-fighter-lab-editor.js`（UMD 坐标双向换算/8 手柄拖拽/脏 Diff/三档还原/三粒度 JSON 导出引擎）、`web/static/demo-fighter-lab.js`（多栏调试主工作台）、`web/static/style-fighter-lab.css`（`.flab-root` 作用域样式）、`web/static/shortcut-hints.js`（`fighterLab` 上下文）、`web/fighter-lab-pack.test.js`+`web/fighter-lab-editor.test.js`+`web/fighter-lab.test.js` | 纯浏览器内存加载 `.codex-pet`/`.zip`/文件夹（零后端落盘）、v3 规范与 Fallback 体检、双模式舞台（Combat / Anim Preview）、8 项独立图层开关、暂停/`+1f`/慢放、帧态时间轴、三格式技能指令表、Dummy 全配置与实时帧差/事件流、画布直拖/8 手柄缩放判定框与常驻幽灵 Hitbox、内置 `Tune & Export` 面板（脏标/三档还原/单招·`combat`·完整 `pet.json` 复制与 Blob 下载）、切换 P1 `confirmModal` 脏保护及 `ShortcutHints` 专属提示 |
| GameMaker | `web/static/demo-designer.js`（独立 Demo 工具 `GameDesigner.render/cleanup`：复用 `EditorLayout` 工厂（tree/input/gutter/status）+ `?root=games` 的 editor 后端（tree/open/save/delete 均 scope 到 games 目录）+ Canvas 2D / `PetKit` 预览（Blob 注入 `TRGames.register` 的 entry → `__dgames.injectScript/makeHost` → `launch`）+ 右侧 Preview/Console 切换（`.dgn-preview-toolbar`+`.dgn-console[role=log]`+`.dgn-stage.is-hidden/.dgn-console.is-visible`，`localStorage.designerConsoleVisible`，`console.*`/`onerror`/`unhandledrejection`/`launch` 抛错含 stack，`DGN_CONSOLE_MAX=500/TRUNCATE=4000`）；经 Demo 下拉 `design` 项渲染；**与 collapse explorer 同列**的「恢复内置示例」按钮（`.dgn-example-unit`，svg+tooltip `designerExampleUnits`，按需 `POST /api/games/seed` 后 `dgnLoadTree`）） | games 作用域的文件编辑（新建项目=`game.json{id=目录名, title, version, entry: "main.js"}` + 纯 Canvas 2D/`PetKit` `main.js` 模板→`TRGames.register` + `rAF` + DPR 适配 + `WASD`/方向键移动 + `{ getState, dispose }`、`Ctrl+S`、新建文件、删除项目/文件）+ 右侧实时预览（`Run/Reload` Blob 热注入，`Stop` 销毁）+ Console 排障通道；藏 markdown 控件（`.dgn-root`）、显 `JS`/`Saved/Preview error` 状态；工具内增删改经 `GET /api/games` 立即出现在 `Demo→Games` 下拉 |
| TileMap Editor | `web/static/utility/editor/tilemap_editor.js`（独立 Demo 工具：画布+调色板+图层面板；标准 Tiled JSON (TMJ) 正交瓦片地图直出；经 Demo 下拉 `tilemap` 项渲染） | 通用 Tiled TMJ 编辑器，参考 Godot TileSet/TileMapLayer + Tiled TMJ，保留图层顺序、spacing、margin 与 firstgid |
| 运行时目录 | `{configDir}/games/`（插件）、`{configDir}/gamedata/{id}.json`（存档） | gitignored 运行时数据，首次运行生成（类比 config.yaml）；仓库不再追踪根目录 `games/` 旧示例 |

## 2. 插件结构约定（游戏开发契约）

```
{configDir}/games/<id>/
  game.json          # 必需：{"id","title","version","entry"}
  main.js            # entry 指定的入口（默认 main.js），classic script
  ...                # 任意资产，经 /games/<id>/<path> 原样访问（no-store）
```

- **manifest 校验**（`loadManifest`）：`id` 必须等于目录名；`title`、`entry` 必填；entry 不得逃逸游戏目录（`withinDir`）且文件必须存在。任一不满足 → 列表跳过 + Warn 日志。旧磁盘 `game.json` 中若遗留未知字段（如旧 `"phaser"`），Go `encoding/json` 默认忽略，不报错。
- **入口脚本**：classic script（非 module），加载时**同步**调用：
  ```js
  window.TRGames.register({
    id: 'example',            // 必须等于 manifest id，正则 ^[A-Za-z0-9_-]{1,64}$
    title: 'My Game',
    launch: function (host) {  // 在 host.container 内挂载 Canvas 2D 启动游戏
      return { dispose: function () { /* 取消 rAF / 解绑事件 / 清空容器 */ } };
    }
  });
  ```
- **launch 返回值**：统一契约 `{ dispose() }`（或返回 Promise 解析出该句柄）；宿主亦保留 `destroy(true)` 兜底以兼容旧自定义句柄。销毁异常被吞掉（不得阻断页面导航）。重复 register 同 id / 缺 launch / 非法 id → throw。
- **host adapter**（宿主提供给游戏的唯一接口面）：
  | 字段 | 类型 | 说明 |
  |---|---|---|
  | `container` | HTMLElement | 空舞台元素，canvas 挂载于此 |
  | `width`/`height` | number | 启动时舞台 CSS px（游戏可监听 resize 自适应） |
  | `petKit` | window.PetKit \| null | 零依赖解耦内核（`Runtime`/`ActorWorld`/`Render2D`/`AiBrain`/`InputCore`/`CombatCore`） |
  | `saveState(obj)` | Promise | `PUT /api/games/<id>/state`，任意 JSON ≤1MB |
  | `loadState()` | Promise\<obj\|null\> | 无存档 → null（404 映射） |
  | `petAssetUrl(petId, fileName)` | string | `/api/pet/assets/{id}/{fileName}`，复用 Desktop Pet 资产服务 |
  | `getPetState()` | Promise\<obj\> | `GET /api/pet/state`，读取当前活跃 Desktop Pet 与动画元数据 |
  | `getPetManifest(petId)` | Promise\<obj\> | `GET /api/pet/manifest/{id}`，读取白名单 v3 角色扩展表 |
  | `getPetInstances()` | Promise\<obj\> | 等价于 `getPetState()`，供游戏读取场上实例列表 |
  | `llmChat({model,messages,signal?})` | Promise\<parsed\> | `POST /v1/chat/completions`（stream:false）透传代理解析后 JSON，可选透传 `AbortSignal` |
  | `getAssistantConfig()` | Promise\<obj\|null\> | `GET /api/settings` 中 `assistant` 配置段 |
- **多图集资产约定（`.codex-pet` v3）**：`PetFighter` 与 `PetBeatEmUp` 经 `PetKit.Runtime.resolveSheetFileName(profile, sheetKey)` 解析主图集及 `sprite.sheets[*].fileName`，通过 `assetLoader.load(petId, fileName)` 去重并行加载并在渲染时依据 `SpriteClock.getCurrentFrame().sheet` 动态切换图集（单张扩展图集加载失败时自动降级到 `primary`）。
- **测试缝**：游戏应暴露 `window.__trgame = { getState(), dispose() }` 供自动化测试断言。
- **不得依赖**宿主 UI 全局（`t`/`escapeHtml`/DOM 结构）；`saveState` 失败不得破坏游戏流程。

## 3. HTTP 契约

| 端点 | 鉴权 | 说明 |
|---|---|---|
| `GET /api/games` | 是（/api 组） | `{"games":[{id,title,version,entry,v}]}`；`v` = entry 文件 mtime UnixMilli（前端缓存击穿用）；games 目录不存在 → `{"games":[]}` |
| `POST /api/games/seed` | 是（/api 组） | 将内嵌内置 Demo（`PetFighter`、`PetBeatEmUp`）补种到 `gamesDir`，已存在目录跳过不覆盖，返回 `{"seeded":[...],"skipped":[...]}` |
| `GET /api/games/{id}/state` | 是 | 200 + 原样 JSON 字节；无文件 → 404；id 非法（正则外/路径分隔符）→ 400 |
| `PUT /api/games/{id}/state` | 是（1MB cap） | body 必须 `json.Valid`；原子写 `{configDir}/gamedata/{id}.json` → `{"ok":true}` |
| `GET /games/<id>/*` | **否**（与主静态同惯例） | 磁盘原样服务 + `no-store`；`http.StripPrefix("/games/")`（**必须**，否则 FileServer 按完整 URL.Path 找 `{gamesDir}/games/...` → 404） |
| `GET /api/editor/tree?root=games` 等 `POST /api/editor/{open,save,delete}?root=games` | 是（/api 组，+1MB cap 同 doc） | games 作用域：`?root=games` 时复用同一 editor 后端走 `{gamesDir}/` 根（`baseDir/resolveFileIn`）；`tree` 列 games 树、`open/save` 读写文件（含 `fileId` 含斜杠的嵌套文件）、`delete` 递归删顶层游戏目录（仅 `top-level`+`root=games`） |

## 4. 热更新工作流

1. 改 `{configDir}/games/<id>/main.js` → 保存。
2. Demo 页游戏区点**重载**（`dg-reload`）：停当前游戏 → 删注册表条目 → 重拉 `/api/games` 拿新 mtime → 按 `?v=<新mtime>` 重新注入脚本 → 自动重启同一游戏。或手动 F5（no-store 头 + mtime query 双保险）。
3. **无 Go 编译、无进程重启**。

新增游戏 = 在 games 目录新建子目录放 manifest+入口，点重载即出现在下拉。**repo 内 `web/games/` 为内嵌默认集**：启动时由 `SeedAutoDemosFromEmbedded`（委托 `SeedFromEmbedded`）自动补种缺失目录，永不覆盖磁盘已有目录；若误删可在 GameMaker 点「恢复内置示例」触发 `POST /api/games/seed` 找回。

## 5. 前端宿主（demo-games.js）

- **注册表**：`dgRegistry[id] = {def, src}`；`dgLoadGame` 直接注入 `/games/<id>/<entry>?v=<mtime>`，onload 后校验 `TRGames.register` 已被调用（未调用 → "did not call TRGames.register" 错误入状态行）；同 id 在途注入去重（`dgLoadPromises`）。
- **启动/停止**：`dgLaunch` = `dgLoadGame` → stop 旧局 → 清舞台 → `def.launch(host)`（兼容同步与 Promise 句柄）；`dgStopGame` = WebAudio 上下文关闭（`dgKillAudio`）→ 优先 `dispose()`（兜底 `destroy(true)`）→ 清舞台 DOM → 解除测试台暂停 → 同步按钮态。
- **测试台暂停缝**：游戏运行时经 `window.__ademo.setPaused(true)` 冻结测试台物理/SM（`ademoLoop` 跳过 step，画面定格）。停止/切页恢复。避免 WASD 同时驱动游戏与测试台实体。
- **布局**：`:has(.dg-root)` 门控——有游戏区时 `#page-content` 变滚动 flex 列（测试台 `flex:1 1 0; min-height:340px`，游戏区 `46vh` 舞台）；无游戏区时测试台独占，CSS 零影响。
- **UI**：游戏下拉（title+version；`dgRenderSelect` 首载自动选中首项并调 `syncCustomSelect`）/启动/停止/重载按钮 + 状态行；空列表显示占位 option。i18n 键 `demoGames*`（en+zh）。
- **测试缝**：`window.__dgames = {registry, current(), makeHost, fetchList, loadGame, launch, stop, idRe, injectScript, setCurrent, setGames, setUi, renderSelect, isFullscreen, setFullscreen, toggleFullscreen}`。
- **GameMaker 缝**：`GameDesigner` 仅经 `EditorLayout`/editor 后端 games 作用域 + 该宿主缝（`injectScript`/`makeHost`/`registry`/`idRe`）实现预览，不复制宿主逻辑；失败（未 register/加载失败）进 `.dgn-status` 与 Console。
- **GameMaker Console**：`#ed-main-preview` 内 `.dgn-preview-toolbar`（两枚 `role=tab .dgn-tab[data-tab=preview|console]` + `Clear`）与 `.dgn-console[role=log]`；可见性由 `.dgn-stage.is-hidden` / `.dgn-console.is-visible` 控制，`dgnSetConsoleVisible` 读写 `localStorage.designerConsoleVisible` 并切 `is-active/has-error`。管线覆写 `console.log/info/warn/error/debug` + 监听 `error`/`unhandledrejection`（`DGN_CONSOLE_MAX=500/TRUNCATE=4000`），`cleanup` 时还原。

## 6. 边界与代价

- **插件 = 同域可信 JS**，非沙箱：游戏脚本可调用全部 `/api`（本地单机信任模型，与主静态一致）；插件面向自己/可信作者。
- **分发形态**：游戏在磁盘，运行期允许用户直接改写 `{configDir}/games/`；Go 运行时永不自动删除用户已有磁盘游戏目录。
- **测试边界**：VM 测试（`web/demo-games.test.js`、`web/demo-designer.test.js`）守护宿主机制、接线、无 Phaser 残留、纯 Canvas 2D 模板与双 Demo 多图集读取契约；`internal/api/games/register_test.go` 守护 manifest 校验、存档槽、内嵌集无 `Unit01~06` 与自动补种不覆盖策略。
- **重编译边界**：host adapter、`pet-kit` 与内嵌默认集在 embed 内；磁盘游戏脚本修改免重编译。
- **存档边界**：`/api/games/{id}/state` 是每游戏单 JSON 槽（≤1MB），无版本/分片。
- **webview DevTools 边界**：独立窗口 `webview2.NewWithOptions{Debug:false}` 默认关闭 DevTools 且不开放 F11（见 `host_webview_windows.go`）；GameMaker 右侧 Console 为唯一排障通道。

## 7. 验证

- Go 全变体构建与竞态测试：`go build ./...`、`go build -tags "tray webview" ./...`、`go build -tags "tray webview playground" ./...`、`go test -race ./internal/api/games/... ./internal/api/editor/... ./internal/feature/... ./internal/pet/... ./internal/api/pet/... ./internal/harness/...`。
- JS 回归测试：`web/fighter-lab-editor.test.js`、`web/fighter-lab-pack.test.js`、`web/fighter-lab.test.js`、`web/demo-games.test.js`、`web/demo-designer.test.js`、`web/assistant-demo.test.js`、`web/shortcut-hints.test.js`、`web/pet-kit-core.test.js`（含 `resolveSheetFileName`）、`web/pet-kit-social.test.js`、`web/pet-kit-fighter.test.js`、`web/pet-kit-brawler.test.js`、`web/pet-kit-debug.test.js`、`web/pet-kit-portable.test.js`、`web/desktop-pet.test.js`、`node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js`、`node web/tools/i18n-lint.mjs`。

## 8. 变更维护清单（改这些必须同步本文）

| 变更 | 同步位置 |
|---|---|
| `GamesDir` 配置 / `ResolveGamesDir` / Path Settings 行 | §1 配置/Path Settings 行、`config/types.go`+`paths.go`、`internal/api/settings/register.go`、`web/static/download.js`+`settings_modal.js`+`i18n.js`、PROJECT_MAP §3 |
| 插件契约（manifest 字段、TRGames.register、host adapter 面） | §2/§5、`demo-games.js` 头注释、`internal/api/games/register.go` 包注释 |
| `/api/games*` 端点 / `/games/*` 静态 / seed 语义 | §3/§4、`register.go`+`register_test.go`、`router_demo.go`、PROJECT_MAP §10.26 |
| Demo 页游戏区 UI / 布局门 / 暂停缝 | §5、`demo-games.js`、`style-demo.css`、`i18n.js`、`assistant-demo.js` |
| seed 游戏增删 / 默认集内容 / 多图集解析 | §1/§2、`web/games/`、`web/static/pet-kit/pet-runtime.js`、§7 验证行、PROJECT_MAP §18.4 |
| GameMaker / Console（`design`） | §1/§5/§6、本表、`internal/api/editor/register.go`（`?root=games`）、`web/static/demo-designer.js`/`app-demo.js`/`app-router.js`/`i18n.js`/`style-editor.css`、两个 index 变体 |
| Fighter Lab / 格斗调试台（`fighterLab`） | §1/§10、`web/static/demo-fighter-lab-pack.js`+`demo-fighter-lab-editor.js`+`demo-fighter-lab.js`+`style-fighter-lab.css`、`web/static/shortcut-hints.js`、`app-demo.js`/`app-router.js`/`app-ui-bridge.js`/`internal/harness/ui_control.go`/`internal/feature/feature.go`/`i18n.js`、两个 index 变体、`web/fighter-lab-pack.test.js`+`web/fighter-lab-editor.test.js`+`web/fighter-lab.test.js`+`web/shortcut-hints.test.js` |
| 运行时目录约定（games/gamedata） | §1、PROJECT_MAP §21 |

## 9. 决策记录

- **2026-12-31 去 Phaser 重构（Fighter Lab Phase 1）**：彻底移除 Phaser 4.2.1 vendor、`web/games/Unit01~06/` 与仓库追踪的 26 个旧 Phaser 游戏目录，统一收敛至零依赖 `pet-kit` / 原生 Canvas 2D 插件体系；`GameMaker` 与 `TileMap Editor` 保留并去 Phaser 化；`PetFighter`/`PetBeatEmUp` 升级支持 `.codex-pet` v3 多图集按 `frame.sheet` 动态切图。
- **插件化决策**：游戏=磁盘插件（§2），不为游戏内容重编译；Desktop Pet / LLM 联动经 `host.petKit` / `petAssetUrl` / `getPetState` / `getPetManifest` / `getPetInstances` / `llmChat` 提供。

## 10. Fighter Lab / 格斗调试台（Phase 3 + Phase 4 终态）

- **内存解包与体检（`web/static/demo-fighter-lab-pack.js`）**：UMD 模块（`window.FighterLabPack` / CommonJS），零外部依赖；`parseZipBuffer` 支持 Store（0）与 Deflate（8，`DecompressionStream('deflate-raw')` 实际解压字节流限额防伪造头部炸弹），强制路径穿越/盘符/NUL/符号链接拒绝、单顶层包装目录自动剥离及 `256` 条目 / `64 MiB` 单文件 / `128 MiB` 总量 / `256 KiB` `pet.json` 上限；`loadZipFile` / `loadFolderFiles` 共享加载管道并集中追踪 Blob ObjectURL（`revokeEntry` / `revokeAll`）；`validatePetBundle` 对齐 `pet-authoring-skill.js` §5–§6 检查项与动画 Fallback 审计；`loadHostPetCatalog` 聚合临时内存包、自定义多图集包（保留 `sprite.sheets`）、场上实例与内置宠物（含 `heavy` 兜底）。
- **坐标编辑与导出引擎（`web/static/demo-fighter-lab-editor.js`）**：UMD 双环境模块（`window.FighterLabEditor` / CommonJS）；`localBoxToScreenRect` / `screenRectToLocalBox` 经 `toScreenFn(0,0)` 与 `toScreenFn(100,100)` 反推动态镜头原点与缩放，完整支持 `facing = +1/-1` 镜像与 Y 向上为负约定（与 `pet-kit/combat-core.js::worldBoxFromLocal` 严格互逆）、`pushbox` 对称 `{w,h}` 模式、最小宽高 `>= 8` 夹紧与整数取整；`getBoxHandles` / `hitTestBox` / `applyScreenDrag` 实现 8 方向手柄与框体平移；`createEditSession(baseManifest, baseProfile)` 深拷贝不可变基准、精确脏 Diff、原型污染防护与三档无残留还原（`resetSkill`/`resetCombat`/`resetAll`）；`buildSkillExportJSON` / `buildCombatExportJSON` / `buildFullManifestJSON` 产出合法格式化 JSON（完整保留原包未改字段，缺失 `schemaVersion` 且有修改时自动补 `3`）。
- **主工作台与快捷键（`web/static/demo-fighter-lab.js` + `style-fighter-lab.css` + `shortcut-hints.js`）**：`window.FighterLab = { render, cleanup }`、`renderFighterLab`、`cleanupFighterLab` 与 `window.__flab` 测试缝；支持实战调试 / 纯动画检视双模式 60Hz 舞台、8 项独立图层开关（Hitbox / Hurtbox / Pushbox / 飞行道具 / 脚底锚点 / 精灵帧框 / 输入 HUD / 帧态徽标）、暂停/`+1f`/慢放（`0.25x`/`0.5x`/`1x`）、帧态时间轴与 Fallback 高亮、编辑目标选择（无/Hitbox/站蹲空 Hurtbox/Pushbox）与常驻幽灵 Hitbox 虚线预览、画布指针捕获直拖/8 手柄缩放（实时光标与坐标浮标 + `match.updateProfile('p1', next)` 及镜像 Dummy 同步热更新，跳过当前聚焦输入框防光标跳动）、5 个侧栏 Tab（技能三格式指令表与循环施放、Dummy 6 态防御/姿态/距离/血量/Reversal/AI 对练、打击效果与帧差读数/120 条事件流、包体检 QA、内置 **`调参导出（Tune & Export）`** 含脏计数/三档还原/`combat`+`frameData`+`hit`+`hitbox`+`projectile` 表单与底部三粒度复制/临时 Blob 下载即刻释放）、切换 P1 脏保护（项目统一 `confirmModal`）及 `ShortcutHints` 注册（`shCtxFighterLab`，`Space`/`.`/`R`/`Esc`）。严守“仅内存编辑 + 复制/下载 JSON”，绝无任何后端磁盘改写请求。
- **验证**：`node web/fighter-lab-editor.test.js`（5 项）、`node web/fighter-lab-pack.test.js`（17 项）、`node web/fighter-lab.test.js`（9 项）、`node web/shortcut-hints.test.js`、`node web/tools/i18n-lint.mjs`（0 失败）及全部 `pet-kit`/Demo 回归测试。
