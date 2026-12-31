# TinyLab 游戏系统去 Phaser 重构与格斗 Pet 包调试平台（`Fighter Lab`）分阶段实施总纲

> **目标**：彻底移除 TinyLab 中的 Phaser 引擎及所有 Phaser 演示内容，保留并强化基于零依赖 `pet-kit` 内核的 Desktop Pet 原生 Demo（`PetFighter` / `PetBeatEmUp` / `Assistant Demo`）与改造后的 `GameMaker` / `Map Editor`，并新增独立的 **Fighter Lab / 格斗调试台**（Demo 下拉独立工具页），用于多图集格斗 Pet 包的可视化判定框调试、技能指令验证、Dummy 受击与帧差测试、画布直拖调参及 JSON 片段导出。
>
> **制定日期**：2026-12-31（基于当前仓库真实源码锚点与三轮需求澄清定稿）

---

## 1. 架构分层与全局红线（全阶段不可违背）

### 1.1 三层严格边界

| 层级 | 路径 | 职责与铁律 |
|---|---|---|
| **解耦可复用内核（`pet-kit` v0.5.0）** | `web/static/pet-kit/` | **零外部依赖、零构建步骤、UMD + CommonJS 兼容、纯原生 JS + Canvas 2D**。整目录可直接复制至任意 Web / Electron / WebView 项目或在 Node/Bun 中无头运行确定性帧测试。<br>**铁律**：目录内**严禁**出现 TinyLab 专属全局或 API（禁止 `apiGet`/`apiPost`/`apiPatch`/`apiDelete`/`apiFetch`/`TinyLabSSEHub`/`openPetChatModal`/`openPetModelPicker`/`/api/`/`/v1/`/`#modal-overlay`/`localStorage`）。所有调试能力（`forceSkill`、站位与训练开关、帧差优势、`createDummyController`、分层 `drawDebugBoxes`、多图集文件解析与 Fallback 标记）必须保持 100% 宿主无关。 |
| **TinyLab 宿主与插件层** | `internal/api/games/`、`internal/feature/feature.go`、`internal/harness/ui_control.go`、`web/static/demo-games.js`、`web/static/demo-designer.js`、`web/static/utility/editor/tilemap_editor.js`、`web/games/{PetFighter,PetBeatEmUp}/` | 彻底清零 Phaser 引擎与旧示例；`TRGames` 插件宿主仅透传 `host.petKit` 与原生 Canvas 2D 能力；`GameMaker` 新建模板切换为纯 `PetKit`/Canvas 2D，按钮改为「恢复内置示例（PetFighter / PetBeatEmUp）」；`Map Editor` 保持通用 Tiled TMJ JSON 导出；`PetFighter`/`PetBeatEmUp` 补齐 v3 多图集（`sheets.combat` 等）切换加载。 |
| **格斗 Pet 包调试平台（`Fighter Lab`）** | `web/static/demo-fighter-lab-pack.js`、`web/static/demo-fighter-lab-editor.js`、`web/static/demo-fighter-lab.js`、`web/static/style-fighter-lab.css`（及导航/i18n/快捷键接线） | Demo 下拉菜单独立工具页（`id: 'fighterLab'`），全宽多栏布局。读取已导入 Desktop Pet（内置 + 自定义 v1/v2/v3 多图集 + 场上实例），并支持**纯浏览器内存临时加载** `.codex-pet`/`.zip`（`DecompressionStream('deflate-raw')`）及本地未打包文件夹（`webkitdirectory`）预览与规范体检。<br>**铁律**：调试台所有参数微调仅存在于内存，**严禁改写磁盘 Pet 包**；通过三粒度 JSON 复制/下载回填作者源文件。 |

### 1.2 阶段依赖与独立审核流水线

```mermaid
flowchart LR
    P1I["Phase 1 实施<br/>去 Phaser 与既有游戏收口"] --> P1R["Phase 1 独立审核<br/>(新对话 · PASS)"]
    P1R --> P2I["Phase 2 实施<br/>pet-kit 调试与 Dummy 内核"]
    P2I --> P2R["Phase 2 独立审核<br/>(新对话 · PASS)"]
    P2R --> P3I["Phase 3 实施<br/>Fighter Lab 主工作台与内存解包"]
    P3I --> P3R["Phase 3 独立审核<br/>(新对话 · PASS)"]
    P3R --> P4I["Phase 4 实施<br/>画布直拖调参导出与终审封板"]
    P4I --> P4R["Phase 4 独立终审<br/>(新对话 · PASS)"]
```

### 1.3 `Fighter Lab` 模块切分设计

| 模块文件 | 落地阶段 | 职责 |
|---|---|---|
| `web/static/pet-kit/pet-runtime.js` | Phase 1 + 2 | 多图集文件名解析 `resolveSheetFileName`、动画 Fallback 诊断（`requestedAnimation`/`resolvedAnimation`/`isFallback`）、全轨列表 `listAnimations`、不可变基准与内存覆盖合并 `applyProfileEdits` |
| `web/static/pet-kit/combat-core.js` | Phase 2 | 快照补充 `stateTimer`/`moveActive`/`moveRecovery`/`crouching`/`armorActive`/`invulnActive`；事件补充 `hitstun`/`blockstun`/`attackerRecoveryLeft`/`frameAdvantage`；`createFighterMatch` 增加 `forceSkill` / `setPositions` / `setDistancePreset` / `setTrainingOptions` / `setOpponentEnabled` / `updateProfile` |
| `web/static/pet-kit/ai-brain.js` | Phase 2 | 新增零依赖 `createDummyController(opts)`（站/蹲/跳姿态、6 种防御策略、起身/防后 Reversal 反击、一键切换 `createFighterAI` 对练） |
| `web/static/pet-kit/render2d.js` | Phase 2 | 升级 `drawDebugBoxes(ctx, matchState, toScreenFn, boxOpts)` 支持独立图层开关（Hitbox / Hurtbox / Pushbox / 飞行道具 / 脚底锚点 / 精灵帧边框 / 帧态徽标 / 选中框与 8 手柄），向后兼容 `showBoxes: boolean` |
| `web/static/demo-fighter-lab-pack.js` | Phase 3 | 纯前端内存 ZIP 解包器（Store + `DecompressionStream('deflate-raw')`）、`webkitdirectory` 文件夹加载器、Blob URL 生命周期管理、v3 规范体检校验器、宿主 Pet 目录聚合与多图集加载 |
| `web/static/demo-fighter-lab.js` | Phase 3（Phase 4 接入编辑态） | `FighterLab.render/cleanup` 多栏工作台主体：舞台 60Hz 仿真与纯动画预览双模式、暂停/`+1f`/慢放、分层开关、帧态时间轴条、技能与指令表（一键施放/动画预览/循环施放/键鼠手柄搓招）、Dummy 全配置面板、打击效果与帧差读数/事件流 |
| `web/static/demo-fighter-lab-editor.js` | Phase 4 | 屏幕↔PetKit 局部坐标双向换算（支持左右朝向与动态镜头缩放）、8 手柄命中与拖拽缩放引擎、脏字段 Diff 与分粒度重置、三粒度 JSON 导出（单招 / `combat` / 完整 `pet.json` 复制与下载） |
| `web/static/style-fighter-lab.css` | Phase 3 + 4 | 严格 `.flab-root` 作用域样式，复用 TinyLab 主题变量，兼容深色/浅色模式与全屏舞台 |

---

## 2. 分阶段执行与独立审核工作流

> **强制铁律**：
> 1. **一阶段一对话**：每个 Phase 的实施在独立对话中完成，严格按 `phase-N-impl.md` 范围边界执行，严禁越界提前编写后续阶段代码。
> 2. **独立新对话审核**：每阶段实施完成后，**必须开启全新独立对话**读取对应 `phase-N-review.md` 做零信任审核（亲自执行编译、测试、静态扫描、diff 与逻辑审查）。
> 3. **未 PASS 禁推进**：审核报告明确裁决 `PASS`（且 P0 阻塞项为 0）并更新下表状态后，才允许开启下一阶段实施对话。

### 2.1 文档清单与阶段进度追踪表

| 阶段 | 对应里程碑 | 核心目标 | 实施文档 | 独立审核文档 | 实施状态 | 审核结论 | Commit / 备注 |
|---|---|---|---|---|---|---|---|
| **Phase 1** | M1: 去 Phaser 与既有游戏收口 | 移除 `vendor/phaser/`、`web/games/Unit01~06/`、根目录 `games/`（26 目录）；清理 `internal/api/games` 与 `demo-games.js`；改造 `GameMaker` 与 `Map Editor`；修齐 `PetFighter`/`PetBeatEmUp` v3 多图集加载 | [`phase-1-impl.md`](phase-1-impl.md) | [`phase-1-review.md`](phase-1-review.md) | `[x] 已完成` | `PASS` | 独立复审 PASS（0 P0 / 0 P1） |
| **Phase 2** | M2: `pet-kit` 调试与 Dummy 内核 | 零依赖升级 `pet-kit` 至 `v0.5.0`：多图集与 Fallback 标记、`forceSkill`/站位/训练选项/热更新档案、帧差优势与完整快照、`createDummyController`、分层 `drawDebugBoxes` + 无头测试与移植证明 | [`phase-2-impl.md`](phase-2-impl.md) | [`phase-2-review.md`](phase-2-review.md) | `[x] 已完成` | `PASS` | 独立复审 PASS（0 P0 / 0 P1） |
| **Phase 3** | M3: `Fighter Lab` 主工作台与内存解包 | Demo 下拉新增 `Fighter Lab` 工具页；纯前端内存 `.codex-pet`/`.zip` 与文件夹加载 + v3 体检；舞台分层开关 + 暂停/`+1f`/慢放 + 帧态时间轴 + 技能指令表（一键施放/纯动画/循环/实操）+ Dummy 全配置与打击效果读数 | [`phase-3-impl.md`](phase-3-impl.md) | [`phase-3-review.md`](phase-3-review.md) | `[x] 已完成` | `PASS` | 独立审核整改完成（`db0070c`，0 P0 / 0 P1） |
| **Phase 4** | M4: 画布直拖调参、导出与终审封板 | 画布直接鼠标拖拽/手柄缩放 `hitbox`/`hurtbox`/`pushbox` + 侧栏数值双绑编辑 + 脏字段高亮与分粒度重置 + 三粒度 JSON 复制/下载 + 快捷键提示/UI Bridge/Harness 验收 + 全量回归与文档封板 | [`phase-4-impl.md`](phase-4-impl.md) | [`phase-4-review.md`](phase-4-review.md) | `[x] 已完成` | `PASS` | 独立终审复审 PASS（0 P0 / 0 P1） |

---

## 3. 新对话标准启动提示词模板

### 3.1 开启某阶段「实施对话」模板

```text
请先阅读以下文档再动手写代码：
1. AGENTS.md 与 PROJECT_MAP.md（了解项目规范、编码规范与文档同步铁律）
2. docs/fighter-lab-plan/README.md（确认前置阶段审核已 PASS 与全局红线）
3. docs/fighter-lab-plan/phase-<N>-impl.md（本阶段唯一实施规范）
（若涉及 .codex-pet v3 协议细节，同时参考 docs/pet-kit-plan/pet-bundle-authoring-guide.md 与 web/static/pet/pet-authoring-skill.js）

严格按 phase-<N>-impl.md 的范围边界逐项实施，不要提前编写后续阶段代码。完成后运行文档要求的所有构建、测试与静态扫描命令，同步更新受影响架构文档与 README 进度表，并逐条对照交接自检表汇报变更摘要。
```

### 3.2 开启某阶段「独立审核对话」模板

```text
你现在担任本阶段的独立代码审核员（零信任视角）。请不要修改任何业务代码（除非我明确要求修复）。
请读取以下文档并执行完整核验：
1. docs/fighter-lab-plan/README.md
2. docs/fighter-lab-plan/phase-<N>-impl.md（核对范围与契约是否完整实现且无越界）
3. docs/fighter-lab-plan/phase-<N>-review.md（严格按 P0/P1/P2 清单亲自实跑全部命令与检查）

请基于当前工作区实际 git diff 与亲自实跑的编译/测试/静态扫描结果，按 phase-<N>-review.md 文末的标准化审核报告模板给出明确裁决（PASS 或 FAIL）以及具体文件行号级问题清单。
```

---

## 4. 全阶段通用红线备忘

1. **零数据库、零前端框架、零第三方 JS 运行时依赖**：后端仅使用 Go 标准库与既有依赖；前端与 `pet-kit` 严禁引入任何 npm 运行时依赖或外部 CDN。
2. **绝不触碰非游戏系统模块**：`internal/proxy/`、`internal/rotation/`、`internal/jethub/`、`internal/approval/`、`web/static/pet/pet-chat.js`、`web/static/pet/pet-overlay.js` 等非相关模块严禁误改。
3. **XSS 防线**：所有来自 Pet 包名称、技能名、ID、校验信息、日志文本的 DOM 渲染一律使用 `textContent` 或项目统一的 `escapeHtml(...)`（绝不直接拼接未经转义的 `innerHTML`）。
4. **文档同步铁律（AGENTS.md）**：每阶段完成后同一次改动中更新 `PROJECT_MAP.md` 与 `docs/gamedemo-progress.md`（顶部单行“最后核对”替换更新，过程叙述追加至 `docs/changelog/<同名文档>.md` 顶部）。
5. **不自动删除用户运行时磁盘文件**：删除仓库内追踪的 `games/`、`web/games/Unit01~06/` 与 `web/static/vendor/phaser/` 仅清理项目仓库资产，**绝不在 Go 运行时自动删除用户本地 `{configDir}/games/` 目录中已有内容**。
6. **测试基线**：`web/sprite-dock-drag.test.js` 为历史遗留文件（指向已删除的 `sprite.js`），不纳入基线；其余所有 Go 测试与 JS 测试均须保持 100% 绿灯。
