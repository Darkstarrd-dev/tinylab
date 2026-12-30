# TinyLab Desktop Pet 生态升级与解耦动作引擎（`pet-kit`）分阶段实施总纲

> **目标**：将 TinyLab 现有单装饰型桌面宠物全面升级为**窗内多 Pet 智能体社交生态**，并抽离一套**零外部依赖、纯原生 JS + Canvas 2D 的跨项目游戏/桌宠内核 `web/static/pet-kit/`**，在此基座上交付 **SF/KOF 指令搓招格斗 Demo（`PetFighter`）** 与 **2.5D 街机清版横版闯关 Demo（`PetBeatEmUp`）**，同时为后续「街霸方块 / Top-down ARPG / Top-down SRPG」预留统一角色插件协议与无修改复用能力。
>
> **制定日期**：2026-12-30（基于当前仓库真实源码锚点审计生成）

---

## 1. 架构分层与解耦铁律（全阶段不可违背）

### 1.1 两层严格边界

| 层级 | 路径 | 职责与铁律 |
|---|---|---|
| **解耦可复用内核 (`pet-kit`)** | `web/static/pet-kit/` | **零外部依赖、零构建步骤、UMD + ESM 兼容、纯原生 JS + Canvas 2D**。整目录可直接复制至任意 Web / Electron / WebView 项目或在 Node/Bun 中无头运行确定性帧测试。<br>**铁律**：目录内**严禁**出现 TinyLab 专属全局或 API（禁止 `apiGet`/`apiPost`/`apiPatch`/`TinyLabSSEHub`/`/api/pet/`/`/v1/`/`window.t`/`#modal-overlay` 等硬编码耦合）。所有资产加载、记忆存储、LLM 推理、存档均通过显式 Adapter 注入。 |
| **TinyLab 强耦合宿主层** | `internal/config/`、`internal/pet/`、`internal/assistant/`、`internal/anysearch/`、`internal/api/`、`web/static/pet/`、`web/static/settings/settings_pet.js`、`web/static/demo-games.js`、`web/games/` | 负责 YAML 持久化与迁移、本地文件存储、HTTP/SSE 路由鉴权、Per-Pet Assistant 权限与 AnySearch 工具桥接、窗内多 Pet DOM 承载、多悬浮 Dialogue 窗口管理、Settings UI，以及通过 `host.petKit` 将内核透传给 `TRGames` 磁盘游戏插件。 |

### 1.2 `pet-kit` 6 大正交能力模块

| 模块文件 | 落地阶段 | 职责 | 复用场景矩阵 |
|---|---|---|---|
| `pet-runtime.js` | Phase 1 | `.codex-pet` v1/v2/v3 资产加载、洋红抠图缓存、**JS 时钟驱动逐帧播放器**、扩展表解析（`persona`/`stats`/`combat`/`skills`）、3 套内置默认原型兜底 | 桌面多 Pet、格斗、横版闯关、街霸方块、ARPG、SRPG |
| `actor-world.js` | Phase 1（Phase 5 强化 `belt25d`） | 统一 `(x, y, z)` 轻量三轴物理与防穿透碰撞引擎；通过配置切换 `ground`（底部地平线）/ `free2d`（全视口 Top-down）/ `side2d`（格斗重力+推箱）/ `belt25d`（2.5D 清版纵深） | 桌面多 Pet、格斗、横版闯关、ARPG |
| `render2d.js` | Phase 1（Phase 4 扩充舞台 HUD） | 单角色 Canvas 2D 帧绘制（供桌面浮层小 Canvas 与游戏大舞台共用）、动态镜头缩放/震屏、程序化技能特效、训练 HUD（输入历史、血/气条、Hitbox/Hurtbox/Pushbox 调试层） | 桌面多 Pet、格斗、横版闯关、街霸方块、ARPG、SRPG |
| `ai-brain.js` | Phase 3（社交记忆轨）+ Phase 4（实时格斗轨）+ Phase 5（清版杂兵/Boss 轨） | 双轨大脑：① 毫秒级 60Hz 性格驱动 Utility 动作 AI；② 异步节流 LLM 社交调度器 + 精简关系/回忆归并引擎（经 `MemoryStoreAdapter` 持久化） | 桌面社交、格斗、横版闯关、ARPG、SRPG |
| `input-core.js` | Phase 4 | Keyboard 多键区 + 原生 `Gamepad` 多手柄抽象与重映射、60Hz 环形输入缓冲、默认 KOF 4 键（可扩展 SF 6 键）、完整数字记法搓招（`236`/`623`/`214`/`41236`/`632146`/`236236`/`[4]6` 蓄力、朝向翻转、宽容窗、负边沿可选）、输入历史队列 | 格斗、横版闯关、ARPG、街霸方块 |
| `combat-core.js` | Phase 4（Phase 5 增加 `zDepth` 多目标命中） | 60Hz 确定性标准街机格斗状态机（站/蹲/走/跑/跳/站防与蹲防高下段/普攻/投技/必杀/超杀/气槽）、前摇/判定/后摇帧、Pushbox/Hurtbox/Hitbox、顿帧 Hitstop、取消链、飞行道具 | 格斗、横版闯关、ARPG、**街霸方块战斗演出与攻击结算** |

---

## 2. 分阶段执行与独立审核工作流

> **强制铁律**：
> 1. **一阶段一对话**：每个 Phase 的实施在独立对话中完成，严格按 `phase-N-impl.md` 执行，严禁越界提前编写下一阶段业务代码。
> 2. **独立新对话审核**：每阶段实施完成后，**必须开启全新独立对话**读取对应 `phase-N-review.md` 做零信任审核（亲自执行编译、测试、静态扫描、diff 审查）。
> 3. **未 PASS 禁推进**：审核报告给出 `PASS`（且 P0 阻塞项为 0）并更新下表状态后，才允许开启下一阶段实施对话。

### 2.1 文档清单与阶段进度追踪表

| 阶段 | 对应里程碑 | 核心目标 | 实施文档 | 独立审核文档 | 实施状态 | 审核结论 | Commit / 备注 |
|---|---|---|---|---|---|---|---|
| **Phase 1** | M1-A | 彻底退役窗外 WebView2 + 建立 `pet-kit` 基础三模块 + 多 Pet 配置/平滑迁移 + 扩展 `pet.json` 透传 + 记忆原子落盘 + 升级 Authoring Skill | [`phase-1-impl.md`](phase-1-impl.md) | [`phase-1-review.md`](phase-1-review.md) | `[x] 已完成` | `PASS` | M1-A 交付（P1/P2 已收口，见 git log） |
| **Phase 2** | M1-B | `anysearch` 上下文支持与 `WebSearchToolProvider` + `assistant` Per-Pet 会话/人设/权限隔离 + `pet-chat.js` 重构为多悬浮对话窗（10 项能力零回归） | [`phase-2-impl.md`](phase-2-impl.md) | [`phase-2-review.md`](phase-2-review.md) | `[x] 已完成` | `PASS` | M1-B 交付（独立审核 PASS，2 项 P2 已收口） |
| **Phase 3** | M1-C | `ai-brain` 社交记忆轨 + 窗内多 Pet 统一碰撞舞台（地平线/全 2D 切换）+ 高自治 LLM 社交循环与回忆压缩 + `settings_pet.js` 多实例与记忆重置 UI | [`phase-3-impl.md`](phase-3-impl.md) | [`phase-3-review.md`](phase-3-review.md) | `[x] 已完成` | `PASS` | M1-C 交付（独立复审 PASS，2 P0 + 3 P1 + 2 P2 已收口） |
| **Phase 4** | M2 | `input-core` 搓招与多手柄 + `combat-core` 标准街机格斗核心 + 60Hz 实时 AI + `host.petKit` 透传 + `web/games/PetFighter/` 格斗 Demo | [`phase-4-impl.md`](phase-4-impl.md) | [`phase-4-review.md`](phase-4-review.md) | `[x] 已完成` | `PASS` | M2 交付（独立审核 PASS，3 P1 + 3 P2 已收口） |
| **Phase 5** | M3 | 2.5D 清版 `zDepth` 多目标薄扩展 + `web/games/PetBeatEmUp/` 横版闯关 Demo + `pet-kit` 独立移植审计与跨品类契约文档封板 | [`phase-5-impl.md`](phase-5-impl.md) | [`phase-5-review.md`](phase-5-review.md) | `[x] 已完成` | `PASS` | M3 交付（终审 PASS，1 P1 + 3 P2 已收口） |

### 2.2 配套跨阶段资产规范（供智能体直接读取造包）

- **智能体 Pet 扩展资产包制作与打包指导文档**：[`pet-bundle-authoring-guide.md`](pet-bundle-authoring-guide.md)
  - 既可直接喂给任意 AI Agent 用来绘制、切帧、定义性格/属性/格斗招式与判定盒并打包成 `.codex-pet` / `.zip` 导入 TinyLab；
  - 也是 Phase 1 同步升级 [`web/static/pet/pet-authoring-skill.js`](../../web/static/pet/pet-authoring-skill.js) 至 `schemaVersion: 3` 的单一事实源。

---

## 3. 新对话标准启动提示词模板

### 3.1 开启某阶段「实施对话」模板

```text
请先阅读以下文档再动手写代码：
1. AGENTS.md 与 PROJECT_MAP.md（了解项目规范与文档同步铁律）
2. docs/pet-kit-plan/README.md（确认前置阶段已 PASS 与全局解耦铁律）
3. docs/pet-kit-plan/phase-<N>-impl.md（本阶段唯一实施规范）
（若涉及 Pet 扩展协议或 authoring skill，同时阅读 docs/pet-kit-plan/pet-bundle-authoring-guide.md）

严格按 phase-<N>-impl.md 的范围边界逐项实施，不要提前编写后续阶段代码。完成后运行文档要求的所有构建与测试命令、同步受影响架构文档，并逐条对照交接自检表汇报变更摘要。
```

### 3.2 开启某阶段「独立审核对话」模板

```text
你现在担任本阶段的独立代码审核员（零信任视角）。请不要修改任何业务代码（除非我明确要求修复）。
请读取以下文档并执行完整核验：
1. docs/pet-kit-plan/README.md
2. docs/pet-kit-plan/phase-<N>-impl.md（核对需求与边界是否完整实现且无越界）
3. docs/pet-kit-plan/phase-<N>-review.md（严格按 P0/P1/P2 清单逐项实跑所有命令与检查）

请基于当前工作区实际 git diff 与亲自实跑的构建/测试/扫描结果，按 phase-<N>-review.md 文末的标准化审核报告模板给出明确裁决（PASS 或 FAIL）以及具体文件行号级问题清单。
```

---

## 4. 全阶段通用红线备忘

1. **零数据库、零前端框架、零第三方 JS 运行时依赖**：后端仅用 Go 标准库 + 已有 `chi`/`yaml.v3` + `fsutil.AtomicWrite`；前端与 `pet-kit` 仅用原生 JS + Canvas 2D。
2. **保护审批系统的同名符号**：`internal/approval/broker.go`、`host_webview_window.go:294`、`internal/api/approvals/`、`internal/api/sse/mux.go` 等处的 `WindowToken`/`ValidateWindowToken` 属于高危审批系统，**与窗外宠物毫无关系，绝不可误删**。
3. **YAML 严格解码保护**：`internal/config/persistence.go` 的 `KnownFields(true)` 绝不可放宽；废弃字段走 `deprecatedFieldPaths` Pattern B 迁移。
4. **单页文档同步铁律**：每个阶段代码落地时，必须在同一提交/改动中同步更新 `PROJECT_MAP.md` 与相关 `docs/*-architecture.md`（顶部仅保留一条单行“最后核对”替换更新，过程叙述追加至 `docs/changelog/<同名文档>.md` 顶部）。
5. **现有单测兼容基线**：历史遗留的 `web/sprite-dock-drag.test.js` 指向已删除的 `web/static/sprite.js`，不纳入回归基线；其余 10 个相关 JS 测试文件（5 个 `node --test` + 5 个 `node web/*.test.js`）均必须持续保持全绿。
