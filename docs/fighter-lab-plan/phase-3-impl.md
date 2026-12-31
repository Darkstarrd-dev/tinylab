# Phase 3（M3）详细实施文档：`Fighter Lab / 格斗调试台` 主工作台与纯前端内存解包器

> **阶段定位**：在顶部 **Demo 下拉菜单**新增独立工具页 **`Fighter Lab / 格斗调试台`**（全宽多栏布局）；交付纯浏览器内存 `.codex-pet`/`.zip`（`DecompressionStream('deflate-raw')`）与本地未打包文件夹加载器 + v3 规范体检器；构建完整的格斗调试主工作台——含分层判定框开关、暂停/`+1f`/慢放、帧态时间轴与 Fallback 高亮、常驻技能指令表（一键施放 / 纯动画预览 / 循环施放 / 键鼠与手柄实操）、Dummy 全套配置（姿态 / 6 态防御 / 距离预设 / 训练态与固定血 KO / Reversal / AI 对练）以及打击效果与帧差实时读数/事件流面板。
>
> **前置条件**：**Phase 1–2 独立审核均已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. `[NEW] web/static/demo-fighter-lab-pack.js`：纯前端内存 ZIP（Store + `deflate-raw`）与本地文件夹（`webkitdirectory`）解包器、Blob URL 集中回收管理、v3 规范前端校验器（对齐 `pet-authoring-skill.js` 规则）、以及宿主 Pet 目录聚合（内置 + 自定义多图集 + 场上实例）。
2. `[NEW] web/static/demo-fighter-lab.js`：多栏调试工作台主体（`window.FighterLab = { render, cleanup }`、`renderFighterLab`、`cleanupFighterLab`、`window.__flab` 测试缝），实现舞台仿真 + 纯动画预览双模式、图层开关、时间轴、技能指令表、Dummy 配置面板、打击效果与事件日志、包体检面板，并预留 Phase 4 编辑器的干净扩展挂载点（`Tune & Export` Tab 位与画布指针事件钩子）。
3. `[NEW] web/static/style-fighter-lab.css`：严格 `.flab-root` 作用域布局与主题样式（适配深色/浅色模式与舞台全屏）。
4. **全链路导航与宿主接线**：
   - `web/static/app-demo.js`、`web/static/app-router.js`、`web/static/index.html`、`web/static/index-nopg.html`
   - `web/static/app-ui-bridge.js`、`internal/harness/ui_control.go`（`DEMO_SUBPAGES` / `uiPageSpecs` 加入 `'fighterLab'`）
   - `internal/feature/feature.go`（`Core.StaticFiles` 登记新增脚本与样式）
   - `web/static/i18n.js`（双语 `fighterLab` + `flab*` 全量配对）与 `web/tools/i18n-lint.mjs`
5. **新增自动化测试**：`web/fighter-lab-pack.test.js` 与 `web/fighter-lab.test.js`。

### Out of Scope（本阶段严禁越界）
- **不要**在后端新增任何临时上传或磁盘写回接口（本地加载 100% 走浏览器内存）。
- **不要**在本阶段实现画布直接拖拽/缩放判定框、内存参数修改表单与三粒度 JSON 导出（全部留待 Phase 4 的 `demo-fighter-lab-editor.js`）。
- **不要**修改 `web/static/pet-kit/` 业务代码（除非发现确凿阻断缺陷并同步记录回归测试）。

---

## 2. 任务 1：`web/static/demo-fighter-lab-pack.js`（纯前端内存解包 + 体检 + 宿主目录聚合）

> **模块设计**：采用 UMD/双环境模式（挂 `window.FighterLabPack` 且支持 `module.exports`），使 ZIP 解包器与 v3 校验器可以在 Node 中直接运行单元测试！

### 2.1 纯前端 ZIP 解析器 `parseZipBuffer(arrayBuffer)`
1. **标准 ZIP 结构解析（零外部依赖）**：
   - 从末尾反向搜索 End of Central Directory 签名 `0x06054b50`（支持末尾 0~65557 字节注释扫描）；
   - 读取 Central Directory 偏移、条目数，逐条解析 `0x02014b50` 条目头（文件名 UTF-8 `TextDecoder`、压缩方式 `method`、压缩大小、解压后大小、本地头偏移）；
   - 按本地文件头 `0x04034b50` 定位压缩字节切片：
     - `method === 0`（Stored）：直接返回 `Uint8Array` 切片；
     - `method === 8`（Deflate）：在支持原生 `DecompressionStream` 的环境（现代浏览器、WebView2、Node 18+）通过 `new DecompressionStream('deflate-raw')` 异步解压；
     - 其他不支持的压缩算法返回可读错误提示（说明仅支持 Store/Deflate ZIP）。
2. **安全与鲁棒性护栏（必做！）**：
   - 路径规范化与穿越拒绝：将 `\` 转为 `/`，剥离前导 `./`，拒绝任何含 `..` 段、绝对路径（以 `/` 或盘符开头）或含 `\0` 的条目；
   - 压缩炸弹与体量上限（对齐后端 `pet-authoring-skill.js` §5 规则）：最多 `256` 个条目、单文件解压上限 `64 MiB`、总解压上限 `128 MiB`、`pet.json` 上限 `256 KiB`；
   - 支持单顶层包装目录自动剥离（例如 ZIP 内为 `my-pet/pet.json` + `my-pet/spritesheet.webp`，自动识别唯一根目录并归一化为 `pet.json` 与 `spritesheet.webp`）。

### 2.2 本地临时包构建器
1. **`loadZipFile(fileOrBuffer, name)`**：解包 `.codex-pet` / `.zip` → 解析 `pet.json` → 查找主图集与 `sheets.*` 指向的图片条目 → 通过 `URL.createObjectURL(new Blob(...))` 加载 `Image` 并校验真实像素尺寸 → 产出标准临时 `LabRosterEntry`（`source: 'temp-zip'`，保留 `rawManifest` 与 `rawJsonBytes` 供校验器与 Phase 4 导出使用）。
2. **`loadFolderFiles(fileList)`**：接收 `<input type="file" webkitdirectory multiple>` 或拖入的散落文件列表（`pet.json` + `.webp`/`.png`/`.gif`/`.jpg`）→ 归一化相对路径（剥离顶层目录名）→ 按与 `loadZipFile` 完全相同的管道加载图集与体检，产出 `LabRosterEntry`（`source: 'temp-folder'`）。
3. **ObjectURL 集中生命周期**：每个临时包记录其创建的 `objectUrls[]`，替换/移除临时包或 `FighterLab.cleanup()` 时统一调用 `revokeEntry(entry)` / `revokeAll()`，严防内存泄漏。

### 2.3 前端 v3 规范体检校验器 `validatePetBundle(manifest, sheetDimensionsMap, rawJsonBytes)`
对齐 `web/static/pet/pet-authoring-skill.js` §5–§6 全部关键检查点，返回 `{ ok, errors: [{code, message}], warnings: [{code, message}], info: [{code, message}], animAudit: [...] }`：
- **Error 级（会阻止正式导入或必然渲染错位）**：
  - `pet.json` 超 `256 KiB` 或 JSON 解析失败；
  - 图集声明引用的文件缺失；
  - 任一图集真实像素宽高不可被 `frameWidth` / `frameHeight` 整除（`sheetWidth % fw !== 0 || sheetHeight % fh !== 0`）或单帧尺寸越界（`1..1024`）；
  - 任一 `animation` 的 `sheet` 未定义、或 `row >= rows`、或 `col + frames > columns`、或 `frameDurationsMs.length !== frames`、或 `next` 指向不存在的动画名；
  - 任一 `skill` 缺少 `id`、`startup + active + recovery <= 0`、或 `hitbox` 宽高 `<= 0`；`combat.pushbox` / `hurtboxStand/Crouch/Air` 宽高 `<= 0`。
- **Warning 级（可运行但会触发兜底/影响观感）**：
  - 缺失 `schemaVersion: 3` 或未声明 `combat` / `skills`（提示正使用原型默认兜底）；
  - 逐条扫描所有技能引用的 `skill.animation` 及推荐格斗动作轨（`fight-idle`/`crouch`/`walk-forward`/`block-high`/`block-low`/`hit-light`/`hit-heavy`/`knockdown`/`wakeup`/`ko`/`victory`），明确列出哪些动画触发了 Fallback 及实际回退目标！
  - `sheets.combat` 缺失（提示宽幅战斗动作正复用 `base` 图集）。
- **Info 级**：图集尺寸摘要、总技能数、当前原型与有效动画轨数。

### 2.4 宿主 Pet 目录聚合 `loadHostPetCatalog(deps)`
- 调用 `/api/pet/state` + 对每个 built-in / custom pet 调用 `/api/pet/manifest/{id}`；
- 聚合三类正式来源（与内存中已加载的 `tempPacks[]` 合并展示）：
  1. **临时加载包（Temporary）**：优先置顶，支持移除按钮；
  2. **自定义包（Custom `.codex-pet`）**：完整保留 `sprite.sheets` 映射（按 `sh.fileName` 经 `/api/pet/assets/{id}/{sh.fileName}` 加载所有扩展图集如 `sheets.combat`），同时保留原始合并后的 `rawManifest`；
  3. **场上实例（Instances）**：带独立昵称、人格/性格覆盖与 `combatArchetype` 覆盖；
  4. **内置宠物（Built-in）**：`builtin-tinylab`、`builtin-neko` 及 `heavy` 原型兜底。

---

## 3. 任务 2：`web/static/demo-fighter-lab.js`（多栏格斗调试主工作台）

### 3.1 页面骨架与区域划分（`.flab-root`）
采用全宽响应式双列（窄屏自动上下折叠）布局：

1. **顶部全局栏（`.flab-topbar`）**：
   - **P1 Pet 选择器**（按分组展示 Temporary / Custom / Instances / Built-in）+ **刷新 Pet 列表**按钮（热拉最新 `/api/pet/state` & `/api/pet/manifest/{id}`）；
   - **加载本地包**：`打开 .codex-pet / .zip` 按钮 + `打开本地文件夹` 按钮（同时支持直接将 `.codex-pet`/`.zip` 拖放到舞台区触发加载，并显示清晰拖拽高亮遮罩）；
   - **模式切换**：`实战调试（Combat）` / `纯动画检视（Anim Preview）`；
   - **工具操作**：`键位映射`（P1 键盘 + 手柄重映射弹窗，持久化至 `localStorage.flabKeyMaps`）、已连接手柄徽标、`全屏舞台` 按钮。

2. **主左/中区：舞台 + 控制条 + 帧时间轴（`.flab-stage-col`）**：
   - **图层开关条（`.flab-layer-bar`）**：
     - 独立切换胶囊（均有对应色点标识）：`Hitbox`（红，默认开）、`Hurtbox`（绿，默认开）、`Pushbox`（黄，默认开）、`飞行道具`（橙红，默认开）、`脚底锚点`（青，默认开）、`精灵帧框`（虚线蓝，默认关）、`输入 HUD`（默认开）、`帧态徽标`（默认开）。
   - **播放与复位条（`.flab-playback-bar`）**：
     - `暂停 / 继续`（`Space`）、`+1f 单步`（`.`，点击时若在运行态则先暂停再推进精确 1 逻辑帧）、速度选择（`0.25x` / `0.5x` / `1x`）、`重置站位`（`R`）、`重置回合`。
   - **主 Canvas 舞台（`.flab-stage-wrap` + `canvas.flab-canvas`）**：
     - 60Hz 固定步长确定性主循环（按 `speedScale` 缩放时间累加器，暂停时不自动步进但继续响应单步、图层切换与窗口缩放重绘）；
     - **Combat 模式**：驱动 `PetKit.CombatCore.createFighterMatch`（P1 接受实时键盘/手柄输入 + 一键 `forceSkill` + 循环施放调度；P2 由 `PetKit.AiBrain.createDummyController` 驱动），使用多图集映射 `asset.sheets[frame.sheet] || asset.primary` 渲染真实角色帧，叠加地面阴影、飞行道具、特效、HUD、输入历史与细粒度 `Render2D.drawDebugBoxes(...)`（传入各角色实际渲染帧矩形 `spriteRects` 供 `showFrameBorder` 绘制）；
     - **Pure Animation Preview 模式**：在舞台中央独立播放选定的单个动画轨（来自任意技能的 `skill.animation` 或全轨下拉中的 `hit-heavy`/`knockdown`/`wakeup`/`ko`/`victory` 等），支持播放/暂停/单步/慢放、左右翻转预览、脚底锚点与精灵帧边框叠画、且实时显示当前帧的 `sheet / row / col / frameIdx / durationMs`！
   - **帧态时间轴条（`.flab-timeline`）**：
     - Combat 模式下，一旦 P1 正在出招或选中了某招，按格/按比例色块渲染 `Startup`（琥珀黄）、`Active`（亮红）、`Recovery`（蓝），上方叠加 `Invuln`（青细条）与 `Armor`（橙细条）标注，并实时移动播放头指针至当前 `moveFrame`；
     - 底部状态行实时显示：`当前状态 | 技能名 | 帧进度 f/total (阶段) | 请求动画 → 实际动画 | 图集 key [row, col] | Fallback 警告徽标`（当 `isFallback === true` 时醒目橙黄高亮提示缺失专用动作！）。

3. **右侧多标签检查器面板（`.flab-side-col`）**：
   四个清晰 Tab（并为 Phase 4 预留第 5 个 `调参导出` Tab 挂载槽）：
   - **Tab 1：`技能与指令`（默认展开）**：
     - 分类过滤胶囊：`全部 / Normal / Command / Throw / Special / Super` + 关键词搜索；
     - **循环演练控制条**：`循环施放当前选中招式` 开关 + 间隔帧数输入（默认 `60f`，范围 `15..300f`）；
     - 技能卡片/列表项（点击选中为当前聚焦技能，同步驱动时间轴显示）：
       - 技能名 + `id` + 分类徽标 + 动画名（若该动画在当前包中会 Fallback，直接标出 `FALLBACK → <resolved>` 警告徽标！）；
       - **三格式指令展示**：
         1. 数字记法（如 `236 + P`、`[4]6 + P`、`LP+LK`）
         2. 方向箭头记法（如 `↓ ↘ → + P`、`蓄[←]→ + P`）
         3. **当前实际映射的键盘键位**（根据 P1 当前 `keyMap` 动态渲染，例如 `S D + U / I`，改键后实时刷新！）；
       - 核心数值一行摘要：`S/A/R (Total)`、`伤害/削血`、`高/中/低/投`、`气耗`、`取消链`；
       - 双操作按钮：**`施放`**（切回 Combat 模式并立即 `match.forceSkill('p1', sk.id, { ignoreMeter: true })`）、**`预览动画`**（切至 Pure Animation Preview 播放 `sk.animation`）；
     - 底部附带 **「全部动作轨快速浏览」** 折叠/下拉选择器（调用 `Runtime.listAnimations(p1Profile)` + 推荐格斗动作列表），一键预览非技能动作（受击/防御/倒地/起身/KO/胜利）。
   - **Tab 2：`Dummy 配置`**：
     - **Dummy 角色**：下拉选择（首项为 `镜像当前 P1 包`，其后列出所有已加载/临时 Pet）+ `显示 Dummy` 开关（联动 `match.setOpponentEnabled(bool)`）；
     - **姿态与距离**：姿态单选（`站立 / 下蹲 / 持续跳跃`）、一键距离预设按钮组（`近距 / 中距 / 远距 / 左角落 / 右角落` → `match.setDistancePreset`）；
     - **防御策略**：6 选 1（`不防御 / 全程防御 / 首击后防御 / 仅防高段 / 仅防低段 / 随机防御`）；
     - **血量与气槽**：`训练自动回血 + 无限满气` 开关；关闭自动回血时显示 `固定血量` 输入（如 `300` / `500` / `1000`）与 `一键满血` / `重置回合` 按钮，方便直接打死测试 KO/倒地/起身动画；
     - **反击与 AI 对练**：
       - Reversal 开关 + 触发时机（`起身时 / 防御后 / 受击后`）+ 反击招式下拉（自动填充 Dummy 当前角色的全部技能）；
       - 模式切换：`木桩模式（Dummy）` vs `AI 实战对练（Easy / Normal / Hard）`。
   - **Tab 3：`打击效果与日志`**：
     - 实时指标卡片（每次命中/被防/霸体/投技即时更新）：
       - `结果`（`HIT / BLOCK / ARMOR / THROW / TECH / KO` 彩色徽标）
       - `单次伤害 / 削血`
       - `当前连段 / 连段总伤`
       - `Hitstun / Blockstun（帧）`
       - `帧差优势`（大号醒目展示：`+3f` 绿 / `0f` 灰 / `-5f` 红）
     - 实时事件流列表（最多保留 120 条，最新在上或自动滚动到底部，附 `清空` 按钮；全部使用 `textContent` 防 XSS），记录时间戳帧号、技能名、命中/格挡/霸体/飞行道具互消/超杀闪光/KO 与数值摘要。
   - **Tab 4：`包体检（QA）`**：
     - 展示当前 P1 Pet 包的 `validatePetBundle` 校验结果：汇总徽标（`Errors / Warnings / Info`）、所有图集清单（`sheetKey / fileName / 像素宽高 / 帧尺寸`）、逐条错误/警告卡片与动画 Fallback 对照表。

### 3.2 生命周期与防泄漏契约
- `cleanupFighterLab()`（同 `FighterLab.cleanup()`）必须完整执行：
  1. `cancelAnimationFrame` 停止主循环；
  2. 销毁 P1 `InputCore` 键盘/手柄设备与 `attachGamepadListeners`；
  3. 解绑所有 `window`/`document` 级 `keydown`/`resize` 监听器；
  4. 释放所有临时包的 Blob ObjectURL（`FighterLabPack.revokeAll()`）与 `AssetLoader.clear()`；
  5. 退出舞台全屏（若由本页开启）并关闭改键弹窗、清空容器 DOM。
- 键位隔离：当焦点位于 `<input>` / `<textarea>` / `<select>` 内时，键盘快捷键（`Space`/`.`/`R`）与格斗方向/攻击键一律放行不拦截。

---

## 4. 任务 3：全链路导航、UI Bridge、Harness、i18n 与样式接线

### 4.1 `[MODIFY]` 前端与 Go 接线文件清单
1. `web/static/index.html` 与 `web/static/index-nopg.html`：
   - `<head>` 引入 `<link rel="stylesheet" href="/style-fighter-lab.css">`；
   - `#demo-menu` 下拉增加 `<button type="button" role="menuitem" data-demo-tool="fighterLab">Fighter Lab</button>`；
   - `<body>` 末尾在 `<script src="/pet-kit/index.js"></script>` **之后**引入：
     ```html
     <script src="/demo-fighter-lab-pack.js"></script>
     <script src="/demo-fighter-lab.js"></script>
     ```
2. `web/static/app-demo.js`：
   - `DEMO_TOOLS` 加入 `{ id: 'fighterLab', labelKey: 'fighterLab' }`；
   - `demoHasTool` 增加 `if (id === 'fighterLab') return typeof FighterLab !== 'undefined' && typeof FighterLab.render === 'function';`；
   - `demoToolLifecycle` 增加 `fighterLab: { suspend: 'cleanupFighterLab' }`；
   - `renderDemoWithMenu` 增加 `if (demoActiveTool === 'fighterLab' && ...)` 分支调用 `FighterLab.render(container)`（含 `try/catch` 兜底提示）。
3. `web/static/app-router.js`：
   - `navigateTo` 离开 Demo 清理处增加 `if (!isDemoTool(page) && page !== 'demo' && typeof cleanupFighterLab === 'function') { try{ cleanupFighterLab(); }catch(e0){} }`；
   - `switch (page)` 增加 `case 'fighterLab': return renderDemoWithMenu(container);`；
   - `isFullHeight` 与 `container.style.height = '100%'` 确保 `fighterLab` 填满工作区高度不出现双滚动条。
4. `web/static/app-ui-bridge.js` 与 `internal/harness/ui_control.go`：
   - `DEMO_SUBPAGES` 与 `uiPageSpecs`（`demo` 行）均补充 `'fighterLab'`，使 AI Harness 的 `ui_navigate` 可直接跳转至格斗调试台！
5. `internal/feature/feature.go`：
   - `Core.StaticFiles` 补充 `"style-fighter-lab.css"`, `"demo-fighter-lab-pack.js"`, `"demo-fighter-lab.js"`（确保满足 init 契约检查）。
6. `web/static/i18n.js` & `web/tools/i18n-lint.mjs`：
   - 在 `en` 和 `zh` 两段中新增完整配对键：`fighterLab: 'Fighter Lab'` / `'格斗调试台'`，以及所有 `flab*` UI 文案键；
   - `web/tools/i18n-lint.mjs` 加入 `'demo-fighter-lab.js'`、`'demo-fighter-lab-pack.js'`，确保无孤儿 key 或缺失翻译。

---

## 5. 必须编写的测试与验证命令

### 5.1 `[NEW]` `web/fighter-lab-pack.test.js`（纯 Node 单元测试）
使用 Node 内置 `zlib.deflateRawSync` 现场构造真实合规与恶意 ZIP 二进制缓冲区，验证：
1. Stored（method 0）与 Deflate（method 8）压缩的 `.codex-pet` ZIP 均可准确解出 `pet.json` 与二进制图片字节；
2. 单顶层包装目录（`my-pet/pet.json` + `my-pet/sheets/combat.webp`）正确自动剥离归一化；
3. 拒绝路径穿越条目（`../evil.json`、`/abs/path`、`a\..\b`）；
4. 拒绝超出 `256 KiB` 的 `pet.json` 或超出文件数上限的压缩包；
5. `validatePetBundle` 准确报告：① 合规 v3 包零 Error；② 图集宽高无法被帧尺寸整除报 Error；③ `col + frames > columns` 越界报 Error；④ 技能动画缺失报 Warning 并指明 Fallback 目标；⑤ `startup+active+recovery <= 0` 报 Error。

### 5.2 `[NEW]` `web/fighter-lab.test.js`（接线契约 + 生命周期测试）
1. 校验 `index.html` 与 `index-nopg.html` 均包含 `data-demo-tool="fighterLab"`、`style-fighter-lab.css` 及脚本顺序（`demo-fighter-lab-pack.js`、`demo-fighter-lab.js` 位于 `pet-kit/index.js` 之后）；
2. 校验 `app-demo.js`、`app-router.js`、`app-ui-bridge.js`、`internal/harness/ui_control.go`、`internal/feature/feature.go` 全部接入 `fighterLab`；
3. 校验 `i18n.js` 中 `fighterLab` 及所有核心 `flab*` 键在 `en`/`zh` 成对存在；
4. 在 VM 沙箱内加载 `demo-fighter-lab-pack.js` 与 `demo-fighter-lab.js`，验证 `FighterLab.render` / `cleanup`、`__flab` 导出、按键格式化（数字记法/箭头/自定义键位映射实时同步）以及 `cleanup()` 正确取消 rAF、解绑监听器、释放 Blob URL。

### 5.3 必须全部通过的验证命令
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/feature/... ./internal/harness/... ./internal/api/games/... ./internal/api/pet/...
node web/fighter-lab-pack.test.js
node web/fighter-lab.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-portable.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/assistant-demo.test.js
node web/desktop-pet.test.js
node web/tools/i18n-lint.mjs
```

---

## 6. 强制文档同步与交接自检表

- 更新 `PROJECT_MAP.md`（顶部替换单行“最后核对”；§18.2 新增 `demo-fighter-lab-pack.js`/`demo-fighter-lab.js`/`style-fighter-lab.css`；§13s/§24 更新 Demo 子页列表）并追加流水到 `docs/changelog/PROJECT_MAP.md`。
- 更新 `docs/gamedemo-progress.md`（新增 `Fighter Lab` 节与维护清单条目）并追加流水到 `docs/changelog/gamedemo-progress.md`。
- 更新 `docs/fighter-lab-plan/README.md` Phase 3 实施状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] Demo 下拉可直达 `Fighter Lab / 格斗调试台`，切出页面无残留 `rAF` / 监听 / ObjectURL。
  - [ ] 纯前端 `.codex-pet`/`.zip` 与本地文件夹加载零后端落盘，且体检器能检出真实格式错误与动画 Fallback。
  - [ ] 7 项独立图层开关、暂停/`+1f`/慢放、帧时间轴、三格式指令显示、一键施放/动画预览/循环施放、Dummy 全部 6 态防御/姿态/距离/血量/Reversal/AI 与帧差读数全部可用。
  - [ ] 所有动态文本严格 `textContent` / `escapeHtml`，无 XSS 注入点。
  - [ ] 未提前编写 Phase 4 的画布拖拽判定框或 JSON 导出模块。
