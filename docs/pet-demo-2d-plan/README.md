# TinyLab 2D 全形态 Demo 扩充、Neko Ojousama v3 默认 Pet 升级与交互式制作指南分阶段实施总纲

> **目标**：
> 1. 扩展 `.codex-pet` v3 协议（新增 `locomotion` 顶层节、统一连字符 2D 全形态标准命名与回退链）并完善 **Copy Pet Creation Skill**；
> 2. 以现役 Tier 1 **Neko Ojousama** 为蓝本，借助 `image-generator` 子代理制作 **4 图集全形态大满贯包（`Neko Ojousama v3`，哥特大小姐风：蕾丝阳伞 + 玫瑰魔法弹幕）**，并在 Phase 1 设人工视觉检查点；
> 3. 移除旧默认 SVG 内置宠（`builtin-tinylab.svg` / `builtin-neko.svg`），将 `Neko Ojousama v3` 内嵌为唯一默认 Built-in（旧配置自动静默迁移），同时在 `Settings → Desktop Pet` 补齐 **Export `.codex-pet`** 与 **Show Pet Creation Guide** 按钮；
> 4. 将 `Assistant Demo`（2D 精灵测试台）扩充至 **7+1 全形态**（Scroller 4 态 / Topdown 3 态 / Isometric Tactic），支持 `locomotion` 朝向锁定、多图集脚底锚点对齐、双向命名兼容、自动水平镜像与轻量程序化玫瑰弹幕；
> 5. 基于真实生图与抠图过程沉淀，在仓库 `docs/pet-creation-guide/` 构建零依赖离线可开的交互式制作记录网页，并配置 `.github/workflows/pages.yml` 自动发布至 GitHub Pages。
>
> **制定日期**：2026-12-31（基于四轮 `/grill-me` 需求对齐与当前仓库真实源码锚点定稿）

---

## 1. 架构分层与全局红线（全阶段不可违背）

### 1.1 四层边界与契约

| 层级 | 路径 | 职责与铁律 |
|---|---|---|
| **协议与零依赖内核（`pet-kit` / `internal/pet`）** | `internal/pet/{types,store,codex_defaults,builtin}.go`、`web/static/pet-kit/pet-runtime.js`、`web/static/pet/pet-authoring-skill.js` | `pet.json` 新增可选顶层节 `locomotion` 并加入后端只读白名单 `manifestExtraAllowlist`；统一连字符标准动作名与回退链。<br>**铁律**：`web/static/pet-kit/` 保持**零外部依赖、零宿主耦合**（严禁引用 `/api/`、`window.apiGet`、`localStorage` 等 TinyLab 专属全局）；`node web/pet-kit-portable.test.js` 必须始终 PASS。 |
| **Neko Ojousama v3 内置资产与导出面** | `web/static/pet/builtin/neko-ojousama/`、`internal/api/pet/{register,handler}.go`、`internal/config/{types,defaults}.go`、`web/static/settings/settings_pet.js`、`web/static/pet/{pet-engine,pet-overlay,pet-chat}.js`、`web/games/{PetFighter,PetBeatEmUp}/`、`web/static/demo-fighter-lab*.js` | 唯一默认 Built-in ID 为 `builtin-neko-ojousama`（4 图集 WebP 合理压缩，总内嵌增量控制约 2–4 MiB）。彻底移除 `builtin-tinylab.svg` 与 `builtin-neko.svg`；加载旧 `config.yaml` 中废弃 ID 时静默回退到 `builtin-neko-ojousama`。<br>**铁律**：`GET /api/pet/export/{id}` 严禁路径穿越、严禁泄露宿主机绝对路径；`POST /api/pet/open-guide` 仅允许打开硬编码白名单 GitHub Pages URL，绝不接受客户端任意 URL 参数。 |
| **Assistant Demo 7+1 精灵测试台** | `web/static/assistant-demo.js`、`web/static/style-demo.css`、`web/static/i18n.js`、`web/static/shortcut-hints.js`、`web/assistant-demo.test.js` | 实现 `Scroller`（Platformer / Run & Gun / Beat 'Em Up / Side STG）、`Topdown`（ARPG 8-Dir / Vert STG / Survivor）、`Isometric`（Tactic 网格寻路）共 8 种形态，保持 Demo 页局部隔离，不侵入全局 Desktop Pet 悬浮窗行为；保留 `window.__ademo` 测试缝供 VM 回归测试。 |
| **制作过程记录网页与 GitHub Pages** | `docs/pet-creation-guide/`、`.github/workflows/pages.yml` | **严禁 `//go:embed` 进 TinyLab 二进制**。纯原生 HTML/CSS/JS + 相对路径过程资产，支持本地离线双击打开与 GitHub Pages（`https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`）访问。<br>**铁律**：所有 Prompt、模型参数、生成原稿、抠图前后对比、失败重试与修复记录必须 100% 源自 Phase 1–2 的真实执行日志，严禁伪造或补拍假数据。 |

### 1.2 阶段依赖与独立审核流水线

```mermaid
flowchart LR
    P1I["Phase 1 实施<br/>协议升级 + 基准参考图<br/>与首批样本(视觉检查点)"] --> P1R["Phase 1 独立审核<br/>(新对话 · PASS + 人工目视)"]
    P1R --> P2I["Phase 2 实施<br/>Neko Ojousama v3<br/>全形态 4 图集完结与打包"]
    P2I --> P2R["Phase 2 独立审核<br/>(新对话 · PASS)"]
    P2R --> P3I["Phase 3 实施<br/>内置替换 + Export/Guide/Skill<br/>+ 多角色游戏适配"]
    P3I --> P3R["Phase 3 独立审核<br/>(新对话 · PASS)"]
    P3R --> P4I["Phase 4 实施<br/>Assistant Demo 7+1 全形态<br/>与玫瑰弹幕演示"]
    P4I --> P4R["Phase 4 独立审核<br/>(新对话 · PASS)"]
    P4R --> P5I["Phase 5 实施<br/>交互式制作记录页<br/>+ GitHub Pages + 封板"]
    P5I --> P5R["Phase 5 独立终审<br/>(新对话 · PASS)"]
```

---

## 2. 资产与协议设计总表（跨阶段单一事实源）

### 2.1 `Neko Ojousama v3` 四图集规划（哥特大小姐风：蕾丝阳伞 + 玫瑰魔法弹幕）

| Sheet Key | 文件路径 | 单格尺寸 | 网格（列×行） | 覆盖形态与动作内容 |
|---|---|---|---|---|
| `base` | `spritesheet.webp` | `192×208` | `8×9`（原图零改动） | Codex 经典 9 态：`idle` / `running-right` / `running-left` / `waving` / `jumping` / `failed` / `waiting` / `running` / `review` |
| `locomotion` | `sheets/locomotion.webp` | `192×208` | `8×12`（或按实际定稿行数整除） | 2D 全形态补齐：下蹲 `crouch`、蹲走 `crouch-walk`、魂斗罗式瞄准射击（`aim-right` / `aim-up` / `aim-diag-up` / `aim-diag-down` / `crouch-shoot`）、8 向 ARPG（`walk-up` 背影 / `walk-down` 正面 / `walk-up-right` / `walk-down-right` / `atk-up` / `atk-down`）、横版 STG 撑阳伞浮空（`stg-side-idle` / `stg-side-up` / `stg-side-down`）、竖版 STG 背影浮空（`stg-vert-idle` / `stg-vert-left` / `stg-vert-right`）；水平对称左向由引擎镜像 |
| `social` | `sheets/social.webp` | `192×208` | `8×5` | 社交与表情扩展：`talk`、`happy`、`angry`、`shy`、`sleep` |
| `combat` | `sheets/combat.webp` | `256×256` | `8×N`（宽格全朝右） | 完整 Tier 3 格斗与 2.5D 清版 20+ 动作：`fight-idle`、`walk-forward`、`walk-back`、`dash`、`backdash`、`jump-rise`、`jump-fall`、`block-high`、`block-low`、`hit-light`、`hit-heavy`、`knockdown`、`wakeup`、`ko`、`atk-lp`、`atk-hp`（阳伞横挥）、`atk-lk`、`atk-hk`、`atk-crouch-lk`、`atk-crouch-hk`、`atk-air-p`、`atk-air-k`、`throw-start`、`throw-exec`、`sp-projectile`（玫瑰魔法波）、`sp-anti-air`（旋转阳伞升龙）、`sp-rush`（优雅突进）、`super-art`（绯红玫瑰风暴）、`victory` |

### 2.2 `pet.json` v3 `locomotion` 顶层节契约（Phase 1 落定，Phase 2 填充，Phase 4 消费）

```json
"locomotion": {
  "supportedModes": [
    "platformer", "run-and-gun", "beat-em-up", "side-stg",
    "arpg-8dir", "vert-stg", "survivor", "iso-tactic"
  ],
  "defaultMode": "platformer",
  "facingPolicies": {
    "platformer": "auto-lr",
    "run-and-gun": "auto-lr",
    "beat-em-up": "lock-lr-on-z",
    "side-stg": "lock-right",
    "arpg-8dir": "8dir",
    "vert-stg": "lock-up",
    "survivor": "aim-lr",
    "iso-tactic": "8dir"
  },
  "symmetricMirror": {
    "horizontalMirrorRightToLeft": true,
    "leftNativeAnimations": ["running-left"]
  },
  "projectileStyle": {
    "color": "#f43f5e",
    "accentColor": "#fda4af",
    "shape": "rose-orb"
  }
}
```

### 2.3 Assistant Demo 7+1 形态矩阵（Phase 4 落地）

| `type1` | `type2` | 重力 | 移动轴 | 朝向规则 | 特色动作/演示行为 |
|---|---|---|---|---|---|
| `scroller` | `Platformer` | 有 | X + 跳 | `auto-lr` | 左右走/跑、跳跃、**地面 `↓` 下蹲（`crouch` + 矮化碰撞盒）**、攻击、冲刺（`K`/双击方向）与站/蹲防御（`L`）、矩形平台碰撞 |
| `scroller` | `RunAndGun` | 有 | X + 跳 | `auto-lr` | 左右跑/跳/下蹲/蹲走、**8 向瞄准（上/斜上/斜下/水平/蹲射）**、按键发射玫瑰魔法弹道 |
| `scroller` | `BeatEmUp` | 有（Y 跳） | X + Z 纵深 + Y 跳 | **`lock-lr-on-z`**（纯上下移动锁当前左右朝向） | 2.5D 纵深带移动、地面动态高度椭圆影、跳跃、攻击、冲刺（`K`）与防御（`L`）及矩形障碍 |
| `scroller` | `SideSTG` | 无 | X + Y 全向 | **`lock-right`**（恒朝右，后退不转身） | 上升/下降倾侧动画（`stg-side-up`/`down`）、按键/按住连发向右玫瑰弹幕 |
| `topdown` | `ARPG` | 无 | X + Y 8 向 | **`8dir`**（按移动向量切 8 向，停步保持末朝向） | 8 方向自由走跑（对称方向自动水平镜像，停步优先 `idle-*` 否则定格末向首帧）、多向攻击、冲刺（`K`）与防御（`L`）、碰撞阻挡 |
| `topdown` | `VertSTG` | 无 | X + Y 全向 | **`lock-up`**（恒朝上背影，左右不转向） | 左右倾侧动画（`stg-vert-left`/`right`）、向上连发玫瑰弹幕 |
| `topdown` | `Survivor` | 无 | X + Y 8 向 | `aim-lr`（鼠标悬停覆盖左右朝向） | 修复自动镜像与连字符别名，左键/Space 朝光标发射攻击 |
| `isometric` | `Tactic` | 无 | 等距菱形网格 | `8dir`（按路径步进切向，停步保持末朝向） | 绘制等距菱形棋盘地板、左键/右键点击目标格 A*/BFS 寻路移动 + 方向键逐格移动 |

---

## 3. 分阶段执行与独立审核工作流

> **强制铁律**：
> 1. **一阶段一对话**：每个 Phase 严格按对应 `phase-N-impl.md` 边界实施，严禁越界提前写后续阶段代码。
> 2. **独立新对话审核**：每阶段完成后，**必须开启全新独立对话**读取 `phase-N-review.md` 做零信任审核（亲自执行全部命令、校验图像/代码/测试与 diff）。
> 3. **Phase 1 额外视觉门禁**：Phase 1 除了代码/测试审核 `PASS`，还需用户目视确认基准参考图与首批样本 Contact Sheet 风格达标，方允许进入 Phase 2 批量生图。
> 4. **未 PASS 禁推进**：审核报告裁决 `PASS`（且 P0 为 0）并更新下表状态后，才允许开启下一阶段实施对话。

### 3.1 文档清单与进度追踪表

| 阶段 | 里程碑 | 核心目标 | 实施文档 | 独立审核文档 | 实施状态 | 审核结论 | Commit / 备注 |
|---|---|---|---|---|---|---|---|
| **Phase 1** | M1: 协议升级 + 视觉检查点 | 新增 `locomotion` 白名单与 `pet-runtime`/`authoring-skill` v3.1；产出 Neko Ojousama 多视角基准参考图 + 首批 `locomotion` 样本与 Contact Sheet + 过程日志基座 | [`phase-1-impl.md`](phase-1-impl.md) | [`phase-1-review.md`](phase-1-review.md) | `[x] 已完成` | `PASS` | `cba54a3`；0 P0、P1/P2 收口；视觉检查点已确认（`stg-vert-idle` Phase 2 加强浮空感，侧向统一 90° 纯侧面单眼风格），已放行 Phase 2 |
| **Phase 2** | M2: 全形态 4 图集资产完结与打包 | 批量生图+抠图+质检修复完成 `locomotion`/`social`/`combat` 全部图集；编写完整 v3 `pet.json`；WebP 合理压缩落盘内置目录与标准 `.codex-pet` 包；沉淀完整 `log.json` | [`phase-2-impl.md`](phase-2-impl.md) / [`phase-2-imagegen-handoff.md`](phase-2-imagegen-handoff.md) | [`phase-2-review.md`](phase-2-review.md) | `[x] 已完成` | `PASS` | 0 P0、P1/P2 收口完毕：`.gitignore` 改 `/dist/` 放行 `.codex-pet` 入库、`PROJECT_MAP.md` 同步、`stg-vert-idle` 重制对比补全、`aim-diag-up` 迁至 `256×256` 宽格、`sp-rush` 时长校准 `680ms`；总计 `3.36 MiB` 无损精确 WebP 零 RGB 残影，已放行 Phase 3 |
| **Phase 3** | M3: 内置替换 + Export/Guide/Skill | 移除旧 2 SVG；`Neko Ojousama v3` 成为唯一默认 built-in（旧 ID 静默迁移）；新增 `GET /api/pet/export/{id}`、`POST /api/pet/open-guide` 与 Settings 按钮；适配全站与多角色游戏异色镜像变体 | [`phase-3-impl.md`](phase-3-impl.md) | [`phase-3-review.md`](phase-3-review.md) | `[x] 已完成` | `PASS` | 0 P0（P0-5a/P0-5b 及 P2-1 整改复审通过）：旧 SVG 清零、旧 ID 静默迁移、三类导出→再导入闭环、`open-guide` 硬编码白名单、`Noir`/`Crimson` 异色变体干净 13 招与 `PetFighter` 默认区分 P1/P2，已放行 Phase 4 |
| **Phase 4** | M4: Assistant Demo 7+1 全形态升级 | 升级 `assistant-demo.js` 落地 7+1 形态、`locomotion` 消费、多图集/连字符兼容/自动镜像、轻量玫瑰弹幕、等距 Tactic 寻路与全套 VM 单元测试 | [`phase-4-impl.md`](phase-4-impl.md) | [`phase-4-review.md`](phase-4-review.md) | `[x] 已完成` | `PASS` | 0 P0，3 P1 / 4 P2 全部收口（离台退出下蹲、Survivor 鼠标瞄准移动同步、测试盲区补齐、`RunAndGun` 禁误冲刺、等距斜向防穿角、闭包改挂 `ademoRt`、ShortcutHints 对齐），已放行 Phase 5 |
| **Phase 5** | M5: 交互式制作记录页 + Pages + 封板 | 构建 `docs/pet-creation-guide/` 6 段式离线交互页 + 内置 Canvas 预览器；配置 `.github/workflows/pages.yml`；全变体编译体积检查与全仓文档同步封板 | [`phase-5-impl.md`](phase-5-impl.md) | [`phase-5-review.md`](phase-5-review.md) | `[x] 已完成` | `PASS` | 终审 `PASS`（0 P0 / 0 P1 / 3 P2 全部收口：源码摘录行号闭合、`arpg-8dir` 停步 `frameTimerMs` 防闪帧、`pages.yml` 按引用精简立省 ~81 MiB）；实测 `webview+pg+stripped` = `42.82 MB`（未 embed 指南目录），全套计划正式封板 |

---

## 4. 新对话标准启动提示词模板

### 4.1 开启某阶段「实施对话」模板

```text
请先阅读以下文档再动手实施：
1. AGENTS.md 与 PROJECT_MAP.md（遵守项目编码规范与文档同步铁律）
2. docs/pet-demo-2d-plan/README.md（确认前置阶段审核已 PASS 与全局红线）
3. docs/pet-demo-2d-plan/phase-<N>-impl.md（本阶段唯一实施规范）

请严格按 phase-<N>-impl.md 的范围边界逐项实施，禁止提前编写后续阶段代码。涉及图像生成时使用内置 image-generator 子代理，并如实记录每步完整 Prompt、参数、原稿、抠图结果与失败重试日志。完成后运行文档要求的全部编译、测试与静态校验命令，同步更新受影响文档与 README 进度表，并逐条对照交接自检表汇报。
```

### 4.2 开启某阶段「独立审核对话」模板

```text
你现在担任本阶段的独立审核员（零信任视角）。请不要修改任何业务代码或资产（除非我明确要求修复）。
请读取以下文档并执行完整核验：
1. docs/pet-demo-2d-plan/README.md
2. docs/pet-demo-2d-plan/phase-<N>-impl.md（核对范围与契约是否完整实现且无越界）
3. docs/pet-demo-2d-plan/phase-<N>-review.md（严格按 P0/P1/P2 清单亲自实跑命令、查看图像/Contact Sheet 与审查 diff）

请基于当前工作区实际状态与亲自实跑结果，按 phase-<N>-review.md 文末的标准化审核报告模板给出明确裁决（PASS 或 FAIL）以及文件行号级问题清单。
```

---

## 5. 全阶段通用红线备忘

1. **零数据库、零前端框架、零第三方 JS 运行时依赖**：Go 仅用标准库与既有依赖；前端、`pet-kit` 与 `docs/pet-creation-guide/` 均严禁引入外部 CDN 或 npm 运行时包。
2. **绝不触碰非相关模块**：`internal/proxy/`、`internal/rotation/`、`internal/jethub/`、`internal/approval/`、`internal/download/` 等非 Pet/Demo 模块严禁误改。
3. **XSS 与路径安全防线**：所有来自 `pet.json`（名称、描述、动作标签、技能名）的文本渲染一律使用 `textContent` 或 `escapeHtml`；所有 ZIP 打包与文件读取严禁路径穿越、符号链接与宿主机路径泄露。
4. **体积红线**：`web/static/pet/builtin/neko-ojousama/` 内嵌增量控制在 **≤ 4.5 MiB**（目标 2–4 MiB）；`docs/pet-creation-guide/` 严禁进入任何 `//go:embed` 指令。
5. **真实记录红线**：制作记录页中的 Prompt、参数、失败重试与修复对比必须全部来自真实 `image-generator` 调用与 Python 质检输出，禁止事后编造。
6. **文档同步铁律（AGENTS.md）**：每阶段完成后在同一次改动中更新 `PROJECT_MAP.md` 与对应 `docs/*-architecture.md`（单行替换“最后核对”，过程叙述追加至 `docs/changelog/<同名文档>.md` 顶部）。
