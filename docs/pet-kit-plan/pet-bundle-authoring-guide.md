# TinyLab Desktop Pet 扩展资产包制作与打包指导规范（Agent Executable Guide · v3.0）

> **用途**：本文档面向 AI 智能体（及创作者）编写，完整定义如何从概念或参考图制作符合 **TinyLab `pet-kit`（`schemaVersion: 3`，100% 向下兼容 OpenAI Codex `.codex-pet` v1 与 TinyLab Multi-Sheet v2）** 的角色插件包。
>
> **跨场景通用原则**：同一份 Pet 包导入 TinyLab 后，可无缝驱动 **桌面多 Pet 社交舞台、Pet Dialogue 独立对话、SF/KOF 风格格斗游戏（`PetFighter`）、2.5D 清版横版闯关（`PetBeatEmUp`）**，并已为后续 **街霸方块（Puzzle Fighter）、Top-down ARPG、Top-down SRPG** 预留标准定义段。
>
> **单一事实源**：Phase 1 同步升级 `web/static/pet/pet-authoring-skill.js` 时，内置 `SKILL_MARKDOWN` 必须与本规范核心字段与校验上限保持一致。

---

## 1. 三档资产包分级（按需选用，向下兼容）

制作前先确认目标档位：

| 档位 | `schemaVersion` | 适用场景 | 必需内容 | 缺失部分如何处理 |
|---|---|---|---|---|
| **Tier 1：标准 Codex 基础包** | 省略或 `1` | 通用桌宠、Codex 与 TinyLab 双兼容 | `pet.json` + 单张 `spritesheet.webp`（`192×208`，8 列 × 9 行，9 基础状态） | 社交/格斗/闯关由 TinyLab 自动套用默认性格与 3 套内置战斗原型之一，**零配置也能参战** |
| **Tier 2：多图集 + 性格社交增强包** | `2` 或 `3` | 桌面多 Pet 自主社交、丰富日常表情、差异化人设对话 | 基础 9 态 + 额外表情/日常 sheet + `pet.json` 中 `persona` 与 `stats` 段 | 格斗/闯关按 `stats` 与 `combat.archetype` 匹配内置招式表，并用动作别名回退播放 |
| **Tier 3：完整动作/格斗/全品类角色插件包** | `3` | 专属招式动画、精准帧数据/判定盒、专属搓招必杀/超杀、飞行道具、横版闯关与 RPG/方块扩展 | 基础 9 态 + 战斗动作 sheet（建议 `256×256` 宽幅格容许拳脚/武器伸展）+ `persona` + `stats` + `combat` + `skills`（+ 可选 `rpg`/`puzzle`） | 全量接管战斗动画、帧数据、判定盒与技能特效 |

> **双兼容最佳实践**：即使是 Tier 3 完整角色包，也强烈建议保留主图集 `sheets.base`（`spritesheet.webp`，`192×208` 8×9 标准 9 状态），并将扩展社交帧、格斗宽幅动作帧放在独立副图集（如 `sheets/social.webp`、`sheets/combat.webp`、`sheets/specials.webp`）。这样该包在标准 Codex 与 TinyLab 基础模式中依然 100% 可用。

---

## 2. 完整动画帧需求表

### 2.1 基础 9 态（必需，`sheets.base`，标准 `192×208`，8 列 × 9 行 = `1536×1872`）

| Row | 规范动画名 | 帧数 | 推荐 `frameDurationsMs` | 语义与动作要求 |
|---|---|---|---|---|
| 0 | `idle` | 6 | `[1680, 660, 660, 840, 840, 1920]` | 站立呼吸/微眨眼/轻晃，**必须有肉眼可见微变化**（不得 6 帧完全重复） |
| 1 | `running-right` | 8 | `[120,120,120,120,120,120,120,220]` | 面向右并向右移动的交替迈步循环 |
| 2 | `running-left` | 8 | `[120,120,120,120,120,120,120,220]` | 面向左并向左移动的交替迈步循环（仅当角色无不对称配饰/文字时可由 `running-right` 确定性水平镜像） |
| 3 | `waving` | 4 | `[140, 140, 140, 280]` | 友好挥手/打招呼（亦作社交相遇打招呼默认帧） |
| 4 | `jumping` | 5 | `[140, 140, 140, 140, 280]` | 起跳/滞空/回落姿态（亦作悬停与轻跳回退帧） |
| 5 | `failed` | 8 | `[140,140,140,140,140,140,140,240]` | 挫败/眩晕/低落姿态（亦作受击/倒地回退帧） |
| 6 | `waiting` | 6 | `[150,150,150,150,150,260]` | 期待等待用户输入或审批姿态 |
| 7 | `running` | 6 | `[120,120,120,120,120,220]` | 专注思考/处理任务/敲字姿态（**不要画成原地跑步**） |
| 8 | `review` | 6 | `[150,150,150,150,150,280]` | 审视/点头确认完成姿态 |

### 2.2 社交与 Top-down 扩展动画（Tier 2 推荐，`sheets.social`，推荐 `192×208`）

| 推荐动画名 | 建议帧数 | `loop` | `next` | 用途与触发场景（`triggers`） |
|---|---|---|---|---|
| `talk` | 4–6 | `true` | — | 屏幕气泡对话讲话中（`social.talk`） |
| `happy` / `celebrate` | 4–6 | `false` | `idle` | 社交关系提升、战斗胜利、任务完成（`social.happy`, `combat.win`） |
| `angry` / `pout` | 4–6 | `false` | `idle` | 社交拌嘴、关系下降、挑衅（`social.angry`, `combat.taunt`） |
| `shy` / `blush` | 4 | `false` | `idle` | 好感度高互动害羞反应（`social.shy`） |
| `sleep` / `doze` | 4 | `true` | — | 长时间空闲打盹（`idle.alt`） |
| `walk-up` / `walk-down` | 6–8 | `true` | — | 可选：Top-down 社交 / ARPG / SRPG 纵深上下行走（未提供时自动复用 `running-left`/`running-right`） |

### 2.3 格斗与 2.5D 横版闯关动作动画（Tier 3 推荐，`sheets.combat`，推荐 `256×256` 宽幅格）

> **朝向统一约定**：所有战斗动画帧统一绘制为**面向右侧（Facing Right, `+X`）**；角色面向左时由 `pet-kit/render2d.js` 实时水平翻转 Canvas，无需在战斗图集里重复画向左版本（可省 50% 帧预算与图集体积）。
>
> **脚底锚点约定**：每格角色双脚底面中心统一对齐到该格底部中央（距底边留 `8–12px` 安全余量，中心线在 `frameWidth / 2`），确保不同宽幅动作切换时不发生左右瞬移或脚底漂移。

| 分类 | 推荐动画名 | 建议帧数 | 推荐 FPS | `loop` | 对应战斗状态 / 缺失时自动回退链 |
|---|---|---|---|---|---|
| **基础姿态** | `fight-idle` | 4–6 | 8–10 | `true` | 格斗待机架势 → 回退 `idle` |
| | `crouch` | 2–4 | 8 | `true` | 蹲姿 → 回退 `fight-idle` / `idle`（渲染器可微压扁提示） |
| | `walk-forward` | 6–8 | 10 | `true` | 向前谨慎推进步 → 回退 `running-right` |
| | `walk-back` | 6–8 | 10 | `true` | 向后退防步 → 回退 `running-right` |
| | `dash` | 4 | 12 | `true` | 前冲疾跑 → 回退 `running-right` |
| | `backdash` | 4 | 12 | `false` | 后撤闪步 → 回退 `jumping` |
| | `jump-rise` / `jump-fall` | 3 / 3 | 10 | `false` | 起跳上升 / 下落 → 回退 `jumping` |
| **防御与受击** | `block-high` | 2 | 8 | `true` | 站立格挡 → 回退 `waiting` |
| | `block-low` | 2 | 8 | `true` | 蹲姿格挡 → 回退 `block-high` / `waiting` |
| | `hit-light` / `hit-heavy` | 3 / 4 | 12 | `false` | 轻/重受击硬直 → 回退 `failed` |
| | `knockdown` | 5 | 10 | `false` | 击飞倒地 → 回退 `failed` |
| | `wakeup` | 4 | 10 | `false` | 倒地起身（`next: "fight-idle"`）→ 回退 `jumping` |
| | `ko` | 6 | 8 | `false` | 战败倒下定格（`loop: false` 无 `next`）→ 回退 `failed` |
| **普通攻击** | `atk-lp` / `atk-hp` | 4 / 6 | 15–18 | `false` | 轻拳（快起手）/ 重拳（大挥击）→ 回退 `waving` / `review` |
| | `atk-lk` / `atk-hk` | 4 / 6 | 15–18 | `false` | 轻脚 / 重脚（远距踢击）→ 回退 `jumping` / `running-right` |
| | `atk-crouch-lk` / `atk-crouch-hk` | 4 / 6 | 15 | `false` | 下段轻脚 / 扫堂腿（需蹲防）→ 回退 `atk-lk` / `atk-hk` |
| | `atk-air-p` / `atk-air-k` | 4 / 4 | 15 | `false` | 空中拳/脚（中段 Overhead，需站防）→ 回退 `jumping` |
| | `throw-start` / `throw-exec` | 3 / 6 | 14 | `false` | 抓投起手与投技动作 → 回退 `waving` |
| **必杀与超杀** | `sp-projectile` | 6 | 15 | `false` | 波动/远程气弹发招动作（如 `236+P`）→ 回退 `atk-hp` |
| | `sp-anti-air` | 7 | 16 | `false` | 升龙/对空上升技动作（如 `623+P`）→ 回退 `jumping` |
| | `sp-rush` | 6–8 | 16 | `false` | 旋风/突进技动作（如 `214+K`）→ 回退 `dash` |
| | `super-art` | 8–12 | 16–20 | `false` | 超必杀技（耗气槽，配暗屏闪光特效）→ 回退 `sp-projectile` / `atk-hp` |
| **胜负演出** | `victory` | 6 | 10 | `false` | 胜利定格姿势 → 回退 `happy` / `waving` |

> **关键同步原则**：`pet-kit/combat-core.js` 按 **60Hz 逻辑帧**驱动技能（`startup` + `active` + `recovery`），`render2d.js` 按当前动作进度 `stateFrame / totalFrames` 映射或按 `frameDurationsMs` 步进播放对应动画帧。若想精确控制“第几张精灵帧对应攻击判定生效”，在动画里保持清晰的三段构图（准备帧 ≈ 30% → 伸展命中帧 ≈ 30% → 收招帧 ≈ 40%）并在 `skills[].frameData` 里填写 60Hz 帧数即可获得极佳打击感！

---

## 3. 美术、透明度与视觉 QA 红线

制作任何图集必须遵守与既有 `tinylab-hatch-pet` 完全一致的画质与扣图铁律：

1. **单一基准图锁一致性**：先生成一张全身基准立绘锁定五官、比例、轮廓线粗细、材质、配色与随身物件；**所有动画行必须基于基准图生成**，绝不脱离基准图纯文本盲画。
2. **背景与透明通道**：
   - 生成阶段使用纯色高对比色键背景（优先纯洋红 `#FF00FF` 或纯绿 `#00FF00`，且角色本体避开洋红近色，因前端引擎会对 bundle 执行 `keyMagenta` 抠边）。
   - 用确定性脚本（如 Python + Pillow）去背景并清洗全部透明像素（`alpha == 0` 时强制 `RGB = (0, 0, 0)`，零色边残留），最终输出带真 Alpha 通道的 **WebP**（或 PNG）。
   - **禁止**用代码手绘/几何拼接冒充精灵图；脚本仅负责抠图、居中脚底对齐、拼图集和生成校验拼图。
3. **禁止元素（发现即局部重做该行）**：
   - 地面阴影、投影圆斑、着地灰尘、漂浮标点（`?`/`!`）、漂浮红叉、脱离身体的气泡/文字/网格线/帧号；
   - 残影、模糊涂抹、大面积半透明光晕（气弹、升龙火焰、超杀闪光等视觉特效由 `pet-kit/render2d.js` 按技能配置动态程序化叠加，**角色本体帧保持干净利落**，允许紧贴拳脚/武器的少量硬边附着特效）；
   - 四肢/武器超出单格边界或侵入相邻格。
4. **Contact Sheet 视觉验收**：打包前必须输出带棋盘格背景、行名标签、格线边框与脚底基准红线的 Contact Sheet 进行目视 QA，不达标只返工单行。

---

## 4. `pet.json`（`schemaVersion: 3`）完整协议规范

### 4.1 后端硬性校验上限（`internal/pet/store.go` 强制拦截）

| 约束项 | 硬上限 / 规则 |
|---|---|
| `pet.json` 文件大小 | `<= 256 KiB`（UTF-8 无 BOM JSON） |
| 单个精灵表文件大小 | `<= 64 MiB` |
| 包内全部精灵表总大小 | `<= 128 MiB` |
| 允许的图像格式（Bundle 内） | `.webp`（首选）、`.png`、`.apng`、`.gif`、`.jpg`/`.jpeg`；**严格禁止 `.svg`**；文件头魔数必须与扩展名一致 |
| 精灵表数量（`sheets`） | `<= 32`（key ≤ 64 字节） |
| 动画数量（`animations`） | `<= 256`（名 ≤ 64 字节） |
| 单动画帧数与索引 | `frames`: `1..512`；`col`: `0..512` 且 `col + frames <= sheet.columns`；`row`: `0..256` 且 `row < sheet.rows` |
| 单格尺寸与整除约束 | `frame.width` / `frame.height` ∈ `[1, 1024]`；实际图集宽高必须**精确整除**格宽与格高（`sheetW % frameW == 0 && sheetH % frameH == 0`） |
| 帧率与每帧时长 | `0 < fps <= 60`；`frameDurationsMs` 若填写，长度必须等于 `frames` 且每值 `0 < ms <= 60000` |
| `next` 与 `triggers` | `next` 必须引用 `animations` 中已存在的 key；`triggers` ≤ 128 键、每键 ≤ 16 目标 |
| 路径安全 | 仅允许相对路径（无前导 `/`、`\`、盘符、`..`、NUL 字节，≤ 255 字符）；**禁止任何符号链接（symlink）** |

### 4.2 顶层结构总览

```jsonc
{
  "schemaVersion": 3,
  "id": "blaze-fox",
  "displayName": "Blaze Fox",
  "description": "热血格斗系狐狸角色，兼容桌面社交与格斗/清版闯关。",
  "spritesheetPath": "spritesheet.webp",
  "frame": { "width": 192, "height": 208 },
  "fps": 8,
  "defaultAnimation": "idle",

  "sheets": { /* 视觉多图集表（沿用 v2） */ },
  "animations": { /* 视觉动作帧表（沿用 v2） */ },
  "triggers": { /* 场景触发别名映射（沿用 v2，新增 social.* / combat.* 约定） */ },

  // ===== v3 扩展角色定义表（全部可选；后端原样留盘并通过 /api/pet/manifest/{id} 安全透传） =====
  "persona": { /* 智能体性格、提示词、性格维度与台词模板 */ },
  "stats":   { /* 跨品类通用基础数值（桌面/格斗/闯关/ARPG/SRPG 共享） */ },
  "combat":  { /* 格斗与动作核心参数（原型、按键方案、物理框、AI 偏好） */ },
  "skills":  [ /* 招式与技能表（搓招指令、60Hz 帧数据、判定盒、取消链、飞行道具、特效） */ ],

  // ===== 未来品类预留扩展段（透传保留，当前阶段可选省略） =====
  "puzzle":  { /* 街霸方块：反击宝石落点模式、蓄力连消触发技能 ID 映射 */ },
  "rpg":     { /* ARPG / SRPG：职业标签、移动力/射程、成长曲线、元素抗性 */ }
}
```

### 4.3 四大核心扩展段精确字段定义

#### (1) `persona`（智能体人设与社交/台词配置）
| 字段 | 类型 | 范围 / 说明 |
|---|---|---|
| `defaultName` | `string` | 实例化为场上 Pet 时的默认昵称（≤ 24 字） |
| `systemPrompt` | `string` | 该角色对话与屏幕社交时的性格提示词（≤ 1500 字，描述语气、价值观、禁忌与口癖） |
| `traits.liveliness` | `number` | `0.0 ~ 1.0`：活泼度（越高越爱主动走动、跳动与主动搭话） |
| `traits.aggression` | `number` | `0.0 ~ 1.0`：进攻倾向（格斗 AI 压制频率 + 社交吐槽犀利度） |
| `traits.sociability` | `number` | `0.0 ~ 1.0`：社交欲（靠近其他 Pet 停留聊天意愿与关系变化灵敏度） |
| `traits.caution` | `number` | `0.0 ~ 1.0`：谨慎度（格斗 AI 防御/立回/对空倾向） |
| `catchphrases` | `string[]` | 最多 8 条标志性短口癖（用于本地无 LLM 时的轻量气泡与格斗开场/胜利台词） |
| `dialogueHooks` | `object` | 可选 `{ intro: string[], victory: string[], defeat: string[], greet: string[] }` |

#### (2) `stats`（全品类通用基础属性）
| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `maxHp` | `number` | `1000` | 格斗/闯关基础生命值（范围 `400..3000`） |
| `maxMeter` | `number` | `100` | 必杀/超杀气槽上限（默认 100，支持 1~3 管气：`meterStocks` 默认 `3`） |
| `walkSpeed` | `number` | `220` | 地面行走速度（px/s） |
| `backWalkSpeed` | `number` | `170` | 格斗后退速度（px/s） |
| `dashSpeed` | `number` | `460` | 前冲/冲刺速度（px/s） |
| `jumpVelocity` | `number` | `780` | 跳跃初速度（px/s） |
| `gravity` | `number` | `2100` | 角色重力加速度（px/s²，轻巧角色可偏低） |
| `weight` | `number` | `1.0` | 受击击飞抗性倍率（`0.7` 轻盈 ~ `1.4` 重装） |
| `attackPower` | `number` | `1.0` | 通用攻击倍率（`0.7 ~ 1.5`） |
| `defensePower` | `number` | `1.0` | 通用减伤倍率（`0.7 ~ 1.5`） |

#### (3) `combat`（格斗与动作体态/碰撞基础）
| 字段 | 类型 | 说明 |
|---|---|---|
| `archetype` | `string` | 兜底原型名：`"shoto"`（均衡波升，默认）/ `"rushdown"`（高速连段）/ `"heavy"`（重击蓄力）。当 `skills` 未写全时自动继承该原型的未覆盖普攻/必杀 |
| `buttonLayout` | `"4btn" \| "6btn"` | 默认 `"4btn"`（`LP/HP/LK/HK`），可选 `"6btn"`（`LP/MP/HP/LK/MK/HK`） |
| `pushbox` | `{ w, h }` | 脚底中心对称推箱尺寸（像素，防止角色互相穿过，典型 `{ "w": 56, "h": 120 }`） |
| `hurtboxStand` | `{ x, y, w, h }` | 站立受击框（相对脚底中心坐标：`x` 为前正后负偏移，`y` 向上为负，如 `{ "x": -34, "y": -144, "w": 68, "h": 144 }`） |
| `hurtboxCrouch` | `{ x, y, w, h }` | 蹲姿受击框（高度约为站姿 65%） |
| `hurtboxAir` | `{ x, y, w, h }` | 空中受击框 |
| `zDepthDefault` | `number` | 2.5D 横版闯关默认攻击纵深半宽（默认 `28` px） |
| `aiStyle` | `object` | `{ preferRange: "close"|"mid"|"far", antiAirSkillId, projectileSkillId, superSkillId }` |

#### (4) `skills[]`（招式与搓招指令定义表）

每条 skill 对象结构如下：

```jsonc
{
  "id": "fireball",                   // 唯一招式 ID
  "name": "Blaze Wave",               // 显示在招式名提示与 HUD 的名称
  "category": "special",              // "normal" | "command" | "throw" | "special" | "super"
  "airOk": false,                     // 是否允许空中释放（默认 false）
  "crouchOnly": false,                // 是否仅蹲姿普攻（如 2LK / 2HK）
  "input": {
    "motion": "236",                  // 数字记法：""(无搓招)/"236"/"623"/"214"/"41236"/"632146"/"236236"/"[4]6"/"[2]8"/"22"
    "buttons": ["HP"],                // 触发按键（任意一个匹配可写 "P" 或具体 ["LP","HP"]，投技双键用 "LP+LK"）
    "chargeFrames": 0,                // 蓄力招式最小蓄力帧数（如 30 帧 = 0.5s）
    "priority": 50                    // 同帧冲突优先级：super>=80 > special>=40 > throw>=30 > command>=20 > normal>=10
  },
  "meterCost": 0,                     // 释放消耗气槽（超杀典型 100）
  "meterGain": { "use": 5, "hit": 12, "block": 4 },
  "animation": "sp-projectile",       // 对应 animations 中的 key
  "frameData": {                      // 全部以 60Hz 逻辑帧为单位
    "startup": 12,                    // 前摇帧（1..startup-1）
    "active": 4,                      // 判定生效帧
    "recovery": 22,                   // 后摇硬直帧
    "invulnFrames": [0, 0],           // 可选无敌帧区间 [startFrame, endFrame]（如升龙 [1, 8]）
    "armorFrames": [0, 0]             // 可选霸体帧区间（重击蓄力技用）
  },
  "hit": {
    "level": "mid",                   // "high"(中段/空中需站防) | "mid"(站蹲皆可防) | "low"(下段需蹲防) | "throw"(不可防)
    "damage": 90,
    "chipDamage": 12,                 // 防御削血（普攻通常 0，必杀/超杀 >0）
    "hitstun": 18,                    // 命中硬直帧
    "blockstun": 14,                  // 防御硬直帧
    "hitstop": 8,                     // 打击顿帧（双方定格帧数，增强打击感）
    "knockback": { "vx": 260, "vy": 0 }, // 命中击退/浮空速度（vy > 0 击飞）
    "knockdown": false,               // 是否击倒（倒地+起身流程）
    "zDepth": 32,                     // 2.5D 清版闯关纵深命中半宽
    "hitbox": { "x": 32, "y": -110, "w": 84, "h": 64 } // 相对脚底中心（面向右），若为纯飞行道具可省略
  },
  "movement": {                       // 可选：招式自带位移（如升龙上升、突进前冲）
    "onFrame": 6,
    "vx": 0,
    "vy": 0
  },
  "projectile": {                     // 可选：若填此字段，在 active 首帧发射飞行道具
    "speed": 520,
    "radius": 26,
    "spawnOffset": { "x": 58, "y": -92 },
    "ttlFrames": 95,
    "hits": 1,                        // 多段飞行道具可设为 3~5（如真空波动）
    "color": "#ff6b35",
    "style": "energy-orb"             // "energy-orb" | "fire-wave" | "slash-arc" | "beam"
  },
  "cancelInto": ["super"],            // 允许取消衔接的 category 或具体 skill id 列表（如普攻 ["special","super"]）
  "fx": {
    "type": "fire-burst",             // "slash" | "impact" | "fire-burst" | "uppercut-flame" | "dash-afterimage" | "super-flash"
    "color": "#ff7a2f"
  }
}
```

---

## 5. 完整范例

### 范例 A：Tier 2 社交增强包 `pet.json`（零额外格斗帧，套用高速连段原型）

```json
{
  "schemaVersion": 3,
  "id": "mint-cat",
  "displayName": "Mint Cat",
  "description": "毒舌但热心的薄荷pixel猫，擅长高速连段与实时吐槽。",
  "spritesheetPath": "spritesheet.webp",
  "frame": { "width": 192, "height": 208 },
  "fps": 8,
  "defaultAnimation": "idle",
  "sheets": {
    "base":   { "path": "spritesheet.webp", "frame": { "width": 192, "height": 208 }, "fps": 8 },
    "social": { "path": "sheets/social.webp", "frame": { "width": 192, "height": 208 }, "fps": 10 }
  },
  "animations": {
    "idle":          { "sheet": "base", "row": 0, "frames": 6, "frameDurationsMs": [1680,660,660,840,840,1920], "label": "Idle", "tags": ["core"] },
    "running-right": { "sheet": "base", "row": 1, "frames": 8, "label": "Run Right", "tags": ["core","move"] },
    "running-left":  { "sheet": "base", "row": 2, "frames": 8, "label": "Run Left", "tags": ["core","move"] },
    "waving":        { "sheet": "base", "row": 3, "frames": 4, "loop": false, "next": "idle", "label": "Wave", "tags": ["core"] },
    "jumping":       { "sheet": "base", "row": 4, "frames": 5, "label": "Jump", "tags": ["core"] },
    "failed":        { "sheet": "base", "row": 5, "frames": 8, "label": "Failed", "tags": ["core"] },
    "waiting":       { "sheet": "base", "row": 6, "frames": 6, "label": "Waiting", "tags": ["core"] },
    "running":       { "sheet": "base", "row": 7, "frames": 6, "label": "Working", "tags": ["core"] },
    "review":        { "sheet": "base", "row": 8, "frames": 6, "label": "Review", "tags": ["core"] },
    "talk":          { "sheet": "social", "row": 0, "col": 0, "frames": 4, "fps": 8, "loop": true, "label": "Talk", "tags": ["social"] },
    "happy":         { "sheet": "social", "row": 0, "col": 4, "frames": 4, "fps": 10, "loop": false, "next": "idle", "label": "Happy", "tags": ["social"] },
    "pout":          { "sheet": "social", "row": 1, "col": 0, "frames": 4, "fps": 8, "loop": false, "next": "idle", "label": "Pout", "tags": ["social"] }
  },
  "triggers": {
    "hover": ["jumping", "waving"],
    "drag.right": "running-right",
    "drag.left": "running-left",
    "social.talk": ["talk", "waving"],
    "social.happy": ["happy", "waving"],
    "social.angry": ["pout", "failed"]
  },
  "persona": {
    "defaultName": "薄荷喵",
    "systemPrompt": "你是薄荷喵，说话简短机灵、略带傲娇吐槽但实际很关心同伴与用户。回复控制在自然口语。",
    "traits": { "liveliness": 0.85, "aggression": 0.65, "sociability": 0.8, "caution": 0.35 },
    "catchphrases": ["喵？这波操作不错嘛", "别挡道，本喵要冲刺了！"]
  },
  "stats": { "maxHp": 920, "walkSpeed": 270, "dashSpeed": 540, "attackPower": 1.05, "weight": 0.85 },
  "combat": { "archetype": "rushdown", "buttonLayout": "4btn" }
}
```

### 范例 B：Tier 3 格斗/横版完整角色包 `pet.json`（核心节选，可直接扩写）

```json
{
  "schemaVersion": 3,
  "id": "blaze-fox",
  "displayName": "Blaze Fox",
  "description": "炎拳狐：经典波升格斗家，支持完整搓招与 2.5D 横版清版闯关。",
  "spritesheetPath": "spritesheet.webp",
  "frame": { "width": 192, "height": 208 },
  "fps": 8,
  "defaultAnimation": "idle",
  "sheets": {
    "base":   { "path": "spritesheet.webp",  "frame": { "width": 192, "height": 208 }, "fps": 8 },
    "combat": { "path": "sheets/combat.webp", "frame": { "width": 256, "height": 256 }, "fps": 16 }
  },
  "animations": {
    "idle":          { "sheet": "base", "row": 0, "frames": 6, "frameDurationsMs": [1680,660,660,840,840,1920] },
    "running-right": { "sheet": "base", "row": 1, "frames": 8 },
    "running-left":  { "sheet": "base", "row": 2, "frames": 8 },
    "waving":        { "sheet": "base", "row": 3, "frames": 4, "loop": false, "next": "idle" },
    "jumping":       { "sheet": "base", "row": 4, "frames": 5 },
    "failed":        { "sheet": "base", "row": 5, "frames": 8 },
    "waiting":       { "sheet": "base", "row": 6, "frames": 6 },
    "running":       { "sheet": "base", "row": 7, "frames": 6 },
    "review":        { "sheet": "base", "row": 8, "frames": 6 },
    "fight-idle":    { "sheet": "combat", "row": 0, "frames": 6, "fps": 10, "loop": true,  "tags": ["combat"] },
    "atk-lp":        { "sheet": "combat", "row": 1, "col": 0, "frames": 4, "fps": 18, "loop": false, "next": "fight-idle", "tags": ["combat"] },
    "atk-hp":        { "sheet": "combat", "row": 1, "col": 4, "frames": 6, "fps": 16, "loop": false, "next": "fight-idle", "tags": ["combat"] },
    "sp-projectile": { "sheet": "combat", "row": 2, "col": 0, "frames": 6, "fps": 16, "loop": false, "next": "fight-idle", "tags": ["combat","special"] },
    "sp-anti-air":   { "sheet": "combat", "row": 3, "col": 0, "frames": 7, "fps": 18, "loop": false, "next": "fight-idle", "tags": ["combat","special"] },
    "super-art":     { "sheet": "combat", "row": 4, "col": 0, "frames": 10, "fps": 18, "loop": false, "next": "fight-idle", "tags": ["combat","super"] }
  },
  "persona": {
    "defaultName": "炎拳狐",
    "systemPrompt": "你是炎拳狐，热血坦率、崇尚切磋与公平对决，喜欢用武道比喻鼓励伙伴。",
    "traits": { "liveliness": 0.75, "aggression": 0.70, "sociability": 0.70, "caution": 0.55 },
    "dialogueHooks": {
      "intro": ["热身完毕，接我一记烈焰波动！"],
      "victory": ["好身手！下次再切磋！"],
      "defeat": ["痛快……是我火候未够。"]
    }
  },
  "stats": {
    "maxHp": 1050, "maxMeter": 100, "walkSpeed": 230, "backWalkSpeed": 180,
    "dashSpeed": 470, "jumpVelocity": 800, "gravity": 2150, "weight": 1.0,
    "attackPower": 1.05, "defensePower": 1.0
  },
  "combat": {
    "archetype": "shoto",
    "buttonLayout": "4btn",
    "pushbox": { "w": 56, "h": 124 },
    "hurtboxStand":  { "x": -34, "y": -146, "w": 68, "h": 146 },
    "hurtboxCrouch": { "x": -36, "y": -98,  "w": 72, "h": 98 },
    "hurtboxAir":    { "x": -34, "y": -132, "w": 68, "h": 110 },
    "zDepthDefault": 30,
    "aiStyle": { "preferRange": "mid", "antiAirSkillId": "rising-flame", "projectileSkillId": "blaze-wave", "superSkillId": "inferno-cannon" }
  },
  "skills": [
    {
      "id": "stand-lp", "name": "Quick Jab", "category": "normal",
      "input": { "motion": "", "buttons": ["LP"], "priority": 10 },
      "animation": "atk-lp",
      "frameData": { "startup": 4, "active": 3, "recovery": 8 },
      "hit": { "level": "mid", "damage": 40, "chipDamage": 0, "hitstun": 13, "blockstun": 10, "hitstop": 5, "knockback": { "vx": 130, "vy": 0 }, "hitbox": { "x": 28, "y": -118, "w": 72, "h": 36 } },
      "cancelInto": ["normal", "special", "super"],
      "fx": { "type": "impact", "color": "#ffd166" }
    },
    {
      "id": "blaze-wave", "name": "烈焰波动", "category": "special",
      "input": { "motion": "236", "buttons": ["LP", "HP"], "priority": 50 },
      "meterGain": { "use": 6, "hit": 12, "block": 4 },
      "animation": "sp-projectile",
      "frameData": { "startup": 13, "active": 4, "recovery": 24 },
      "hit": { "level": "mid", "damage": 85, "chipDamage": 12, "hitstun": 18, "blockstun": 14, "hitstop": 7, "knockback": { "vx": 240, "vy": 0 }, "zDepth": 32 },
      "projectile": { "speed": 520, "radius": 26, "spawnOffset": { "x": 62, "y": -96 }, "ttlFrames": 95, "hits": 1, "color": "#ff6b35", "style": "fire-wave" },
      "cancelInto": ["super"],
      "fx": { "type": "fire-burst", "color": "#ff6b35" }
    },
    {
      "id": "rising-flame", "name": "升龙炎拳", "category": "special",
      "input": { "motion": "623", "buttons": ["LP", "HP"], "priority": 60 },
      "meterGain": { "use": 8, "hit": 14, "block": 5 },
      "animation": "sp-anti-air",
      "frameData": { "startup": 5, "active": 10, "recovery": 28, "invulnFrames": [1, 8] },
      "movement": { "onFrame": 5, "vx": 150, "vy": 680 },
      "hit": { "level": "mid", "damage": 120, "chipDamage": 16, "hitstun": 24, "blockstun": 16, "hitstop": 10, "knockback": { "vx": 210, "vy": 480 }, "knockdown": true, "zDepth": 36, "hitbox": { "x": 16, "y": -176, "w": 80, "h": 144 } },
      "cancelInto": ["super"],
      "fx": { "type": "uppercut-flame", "color": "#ff4d00" }
    },
    {
      "id": "inferno-cannon", "name": "超·爆炎连波", "category": "super",
      "input": { "motion": "236236", "buttons": ["LP", "HP"], "priority": 90 },
      "meterCost": 100,
      "animation": "super-art",
      "frameData": { "startup": 8, "active": 10, "recovery": 30, "invulnFrames": [1, 12] },
      "hit": { "level": "mid", "damage": 260, "chipDamage": 36, "hitstun": 28, "blockstun": 20, "hitstop": 12, "knockback": { "vx": 380, "vy": 320 }, "knockdown": true, "zDepth": 44 },
      "projectile": { "speed": 680, "radius": 40, "spawnOffset": { "x": 66, "y": -100 }, "ttlFrames": 105, "hits": 5, "color": "#ff2e00", "style": "beam" },
      "fx": { "type": "super-flash", "color": "#ff3b00" }
    }
  ]
}
```

---

## 6. 打包结构、打包前自检脚本清单与 TinyLab 验收流程

### 6.1 目录与归档结构（目录导入或 `.codex-pet` / `.zip` 均可）

```text
blaze-fox/
├── pet.json                 # 位于根目录或单层顶层文件夹内，<= 256 KiB
├── spritesheet.webp         # 基础 9 态主表 (1536×1872, 192×208, 8×9)
└── sheets/                  # 可选副图集（扁平或子目录相对路径均可，后端导入后会自动扁平安全落盘）
    ├── social.webp          # 可选社交扩展帧
    └── combat.webp          # 可选战斗宽幅帧 (如 256×256)
```

> **压缩打包注意**：使用标准 ZIP 打包，后缀命名 `<id>.codex-pet` 或 `<id>.zip`；禁止包含 `__MACOSX` 之外的隐藏符号链接、绝对路径或 `..` 路径。

### 6.2 智能体打包前强制自检清单（6 项全过才允许交付）

1. **JSON 合法性与上限**：`pet.json` 为严格 JSON（无尾逗号/注释），字节数 `<= 256 KiB`。
2. **网格整除核验**：对每张 sheet 读取真实图像像素宽高 `(W, H)`，确认 `W % frame.width == 0`、`H % frame.height == 0`、文件 `<= 64 MiB`、全部 sheet 总大小 `<= 128 MiB`。
3. **动画越界核验**：遍历 `animations`，确认 `sheet` 存在、`0 <= row < rows`、`0 <= col`、`col + frames <= columns`、`frameDurationsMs` 若存在长度等于 `frames`、`next` 指向存在的动画名。
4. **动作与技能一致性**：遍历 `skills`，确认 `animation` 引用有效（或明确依赖原型回退）、`startup + active + recovery > 0`、`input.motion` 为受支持数字记法、`hitbox`/`hurtbox` 宽高为正。
5. **透明度与脚底对齐 QA**：检查透明像素 `alpha == 0` 无残留非零 RGB，肉眼审核 Contact Sheet 无裁边/洋红边/禁止元素，战斗动作脚底基准居中一致。
6. **导入与全链路实测（TinyLab 内）**：
   - 打开 **Settings → Desktop Pet**，点击 **Import .codex-pet (ZIP)** 或 **Import .codex-pet Folder** 导入。
   - 在动画预览区检查所有 sheet 与动画播放正常。
   - 在场上多实例中新建该外观实例，验证默认昵称/性格 Prompt 已自动带入，测试桌面碰撞、互动气泡与独立对话。
   - 打开 **Demo → Games → PetFighter**（训练模式开启判定框 HUD），逐一搓出 `skills[]` 中的所有必杀与超杀，核实输入序列显示、Hitbox/Hurtbox 位置与程序化特效准确无漂移。
