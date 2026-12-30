# Phase 4（M2）详细实施文档：`pet-kit` 格斗与搓招引擎 + 多手柄支持 + `PetFighter` 对战 Demo 插件

> **阶段定位**：在零依赖解耦包 `web/static/pet-kit/` 中补齐 **SF/KOF 指令搓招与多手柄输入引擎 (`input-core.js`)**、**60Hz 确定性标准街机格斗核心 (`combat-core.js`)**、**60Hz 性格驱动实时格斗 AI (`ai-brain.js` 战斗轨)** 与 **格斗舞台/输入历史/判定框调试 HUD (`render2d.js`)**；升级 [`web/static/demo-games.js`](../../web/static/demo-games.js) 透传 `host.petKit`；交付可按需播种、可在 Game Designer 热重载的 **`web/games/PetFighter/`** 完整对战 Demo（支持 PvP / PvAI / AIvAI / Training）。
>
> **前置条件**：**Phase 1–3（M1 全部）独立审核均已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. `web/static/pet-kit/input-core.js`：键盘双区 + 原生 `Gamepad` 多手柄抽象、60Hz 环形输入缓冲、KOF 4 键（可扩展 SF 6 键）、完整 SF/KOF 数字记法搓招识别与输入历史流。
2. `web/static/pet-kit/combat-core.js`：60Hz 确定性标准 2D 街机格斗骨架（站/蹲/走/跑/跳/高下段防/普攻/投技/必杀/超杀/气槽/Hitbox-Hurtbox-Pushbox/顿帧/取消链/飞行道具与对波互消）+ 完整 3 套差异化默认原型招式表（`shoto`/`rushdown`/`heavy`）。
3. `web/static/pet-kit/ai-brain.js` 扩充实时 60Hz 性格驱动 Utility 格斗 AI。
4. `web/static/pet-kit/render2d.js` 扩充双人镜头追踪缩放/震屏、程序化技能特效、街机血气 HUD、输入序列历史 HUD 与判定框调试叠加层。
5. `web/static/demo-games.js` & `demo-designer.js` 升级透传 `host.petKit` / `getPetManifest` / `getPetInstances` 与可选无 Phaser 直启；新增 `web/games/PetFighter/` 内嵌示例插件。

### Out of Scope（本阶段严禁越界）
- **不要编写** 2.5D 清版多杂兵卷轴关卡 `PetBeatEmUp`（留待 Phase 5；但 `combat-core` 的 Hitbox 判定数据结构中**必须预留 `zDepth` 字段**，使 Phase 5 可零重构扩展）。
- **不要编写** 街霸方块 / ARPG / SRPG 场景插件。

---

## 2. 任务 1：`web/static/pet-kit/input-core.js`（键鼠/手柄与 SF/KOF 搓招核心）

> **零耦合红线**：无 DOM/浏览器依赖时（Node/Bun 环境下）所有缓冲采样、朝向翻转、指令匹配与历史生成必须 100% 可无头运行；键盘/Gamepad 监听器仅在存在 `window`/`navigator` 时按需挂载并提供 `destroy()` 完整解绑。

### 2.1 `[NEW]` `web/static/pet-kit/input-core.js`（导出 `PetKit.InputCore`）

1. **数字小键盘方向模型（Numpad Notation）**：
   - `1..9` 方向映射（`5`=中立，`6`=右，`4`=左，`2`=下，`8`=上，`3`=右下，`1`=左下，`9`=右上，`7`=左上），解决 SOCD（同时按左右归中立 `5`，同时按上下优先上 `8`）。
   - `toRelativeDir(rawDir, facing)`：`facing === 1` 原样返回；`facing === -1` 左右镜像（`6↔4`, `3↔1`, `9↔7`）。
2. **键位抽象与默认映射**：
   - 攻击键默认 KOF 4 键：`['LP', 'HP', 'LK', 'HK']`；兼容 SF 6 键：`['LP', 'MP', 'HP', 'LK', 'MK', 'HK']`；支持组合技按键如 `'LP+LK'`（3 帧容差内同时按下）。
   - 默认预设映射（支持运行时传入自定义 `keyMap` 覆盖）：
     - `keyboard-p1`：方向 `KeyW/KeyA/KeyS/KeyD`，攻击 `KeyU (LP)`, `KeyI (HP)`, `KeyJ (LK)`, `KeyK (HK)`（扩展 `KeyO (MP)`, `KeyL (MK)`）。
     - `keyboard-p2`：方向 `ArrowUp/ArrowLeft/ArrowDown/ArrowRight`，攻击 `Numpad4 (LP)`, `Numpad5 (HP)`, `Numpad1 (LK)`, `Numpad2 (HK)`（扩展 `Numpad6 (MP)`, `Numpad3 (MK)`）。
     - `gamepad-N`：轮询 `navigator.getGamepads()[N]`，合并 D-Pad（buttons `12/13/14/15`）与左摇杆（`axes[0], axes[1]`，默认死区 `0.35`）；标准面板键 `btn[2]=LP (X/□)`、`btn[3]=HP (Y/△)`、`btn[0]=LK (A/×)`、`btn[1]=HK (B/○)`，肩键 `btn[4]/btn[5]` 映射 6 键扩展或一键双按投技。
   - 导出 `listConnectedGamepads()` 与热插拔监听，方便 Demo 界面动态显示已连接手柄。
3. **60Hz 帧级环形输入缓冲 `createInputBuffer(opts)`**：
   - 容量默认 `60` 帧（1 秒）。
   - `pushFrame({ rawDir, buttons, facing })`：记录本帧 `rawDir`、`relDir`、`buttons`（bitmask/集合）、`pressed`（本帧新按下）、`released`（本帧刚松开）、以及各方向连续蓄力帧计数 `chargeHold[dir]`（如后方向 `4` / 下方向 `2` 蓄力帧数，含向后下 `1` 同步累计 `4` 和 `2` 蓄力！）。
   - `getHistory(limit = 16)`：将连续相同的 `(rawDir, buttons)` 帧合并为 `{ dir, relDir, buttons[], frames, matchedSkill? }` 数组，供训练 HUD 实时展示。
4. **SF/KOF 指令匹配器 `matchCommands(buffer, skills, opts)`**：
   - 支持全部经典搓招模式（均基于相对方向 `relDir`，自动适配左右站位）：
     - `236`（波动拳，窗 14 帧，允许 `2→3→6` 及高速 `2→6` 容错）
     - `214`（反波/旋风脚，窗 14 帧）
     - `623`（升龙拳，窗 15 帧，兼容 `6→2→3`、`6→2→3→6` 与经典街霸 `3→2→3` 快捷升龙）
     - `41236` / `63214`（半圆，窗 18 帧，允许跳过个别斜向过渡帧）
     - `632146`（KOF 经典前下后前超杀，窗 24 帧）
     - `236236` / `214214`（双波超杀，窗 26 帧）
     - `22`（连下两下，窗 14 帧，中间需回中立或非下帧）
     - `[4]6` / `[2]8`（蓄力技：检查过去 `10` 帧内存在 `chargeHold >= (skill.input.chargeFrames || 30)` 后切至释放方向 + 按键）
     - `""`（无搓招普攻/特殊技，结合 `crouchOnly` / `airOk` 判定）
   - 支持 **Negative Edge（松键触发必杀/超杀）**（`opts.negativeEdge !== false`）。
   - 支持按键通配：`'P'` 匹配任意拳键（`LP/MP/HP`）、`'K'` 匹配任意脚键（`LK/MK/HK`）、`'LP+LK'` 匹配 3 帧内双按。
   - **唯一仲裁与防重触发**：所有满足能量（`meter >= meterCost`）与姿态（地面/空中/蹲姿）的候选技能按 `priority DESC` 排序返回最高优先级者，命中后标记已消费消费帧避免下一帧重复出招。

---

## 3. 任务 2：`web/static/pet-kit/combat-core.js`（60Hz 确定性格斗核心）

### 3.1 `[MODIFY]` `web/static/pet-kit/pet-runtime.js`（补全 3 套差异化默认原型完整招式表）
在 `DEFAULT_ARCHETYPES` 中补齐完整可玩的 60Hz 帧数据、判定盒、取消链与特效标记：
1. **`shoto`（均衡波升型 — 默认绑定 `builtin-tinylab`）**：
   - 普攻：`5LP`（快刺拳，可取消必杀）、`5HP`（重直拳）、`5LK`（前踢）、`5HK`（高扫腿）、`2LK`（下段快踢，需蹲防）、`2HK`（扫堂腿，击倒）、`j.HP`/`j.HK`（空中中段 Overhead，需站防）、`LP+LK`（近身投技）。
   - 必杀：`236+P` 能量波动（发射气弹）、`623+P` 烈焰升龙（1~8 帧无敌、上升对空击飞）、`214+K` 旋风突进（多段前移踢击）。
   - 超杀：`236236+P` 真空光束炮（耗 100 气，5 段穿透激光 + 暗屏闪光）。
2. **`rushdown`（高速连段型 — 默认绑定 `builtin-neko`）**：
   - 移速更快、起手更快、血量略低（920）；普攻支持 `5LP → 5LK → 5HP → 必杀` 爽快连段取消链。
   - 必杀：`236+P` 疾风连爪突刺、`214+P` 升空猫爪斩、`623+K` 闪步奇袭（低姿态高速贴脸）。
   - 超杀：`214214+P` 幻影乱舞（多段高连击冲锋技）。
3. **`heavy`（重击蓄力型）**：
   - 高血量（1200）、高单发伤害与重击顿帧。
   - 必杀：`[4]6+P` 蓄力能量重炮（大体积高伤飞行道具）、`22+P` 霸体震地（含 `armorFrames` 抗 1 次受击不中断 + 击倒）、`41236+P` 指令大抓投（不可防）。
   - 超杀：`632146+P` 终结重锤（超高单发击飞伤害）。

### 3.2 `[NEW]` `web/static/pet-kit/combat-core.js`（导出 `PetKit.CombatCore`）

1. **确定性状态结构与工厂 `createFighterMatch(opts)`**：
   - 固定时间步长：`FIXED_DT = 1 / 60`（逻辑帧整数计数 `frame`）；支持注入确定性伪随机 `rng`（默认 Mulberry32），确保无头回放可 100% 复现。
   - 舞台坐标：`stageWidth`（默认 `1280` 逻辑像素）、`groundY = 0`（向上为正 `y`，渲染时映射至屏幕地平线）；`ActorWorld` 运行在 `mode: 'side2d'`（`z = 0`）。
   - 模式配置：`mode: 'versus' | 'training'`（Training 模式下闲置 90 帧自动回满 HP 并维持气槽满格，方便无限练搓招与连段！）、`roundsToWin: 2`、`roundTimeSec: 99`。
2. **每逻辑帧确定性流水线 `stepFrame(p1Input, p2Input)`**：
   - **Step 1**：检查全局超级闪光定格（`superFlashFrames > 0`）或打击顿帧（`hitstop > 0`）：冻结角色动作帧与位移，但**持续写入 `InputBuffer`**（保证顿帧期间搓招手感顺滑！）。
   - **Step 2**：分别向 P1/P2 的 `InputBuffer` 压入本帧输入；自动判定前冲（`6, 5, 6` 在 10 帧内）与后撤步（`4, 5, 4`）。
   - **Step 3**：招式与状态转换：
     - 空闲/走/蹲/跳态调用 `InputCore.matchCommands` 触发普攻/投技/必杀/超杀；
     - 攻击态在 `hasConnected`（已命中或被防）时检查 `cancelInto[]`，允许普攻取消必杀、必杀取消超杀；
     - 推进招式帧 `moveFrame`（`1..startup..active..recovery`），在 `movement.onFrame` 注入招式位移速度，在 `active` 首帧生成 `Projectile`（若配置）。
   - **Step 4**：调用 `ActorWorld.step(FIXED_DT)` 完成重力、跳跃落地、版边夹紧与 **Pushbox 防穿过分离**；地面静止/行走态自动更新面向彼此的 `facing`。
   - **Step 5**：飞行道具步进、版边销毁与**双方飞行道具碰撞互消**（按 `hits` 抵扣并派发 `projectile_clash` 特效事件）。
   - **Step 6**：攻击判定（同时支持近战 Hitbox 与飞行道具碰撞圆）：
     - 同一招式的同一个 `hitWindow` 对同一对手只结算一次（`hitIds` 防每帧重复扣血）；
     - 检查对手 `invulnFrames`；
     - 投技距离判定（不可抓空中、不可抓倒地/起身无敌帧，双方同时按投技触发**拆投 Tech** 弹开！）；
     - **高/中/下段防御判定**：仅当对手处于可防御态且拉后（`relDir ∈ {4, 1}`）时有效——`low` 必须 `relDir === 1`（蹲防），`high` 必须 `relDir === 4`（站防），`mid` 皆可防；
     - 结算伤害（连段补正 `Math.max(0.35, 1 - comboCount * 0.08)`，霸体帧扣血不进硬直）、防御削血（不致死，至少留 1 HP 除非超杀）、气槽增减、顿帧 `hitstop`、击退/击飞、倒地与起身无敌（10 帧）；
     - 写入结构化 `events[]`（`skill_start`, `hit`, `block`, `throw_tech`, `projectile_spawn`, `projectile_clash`, `super_flash`, `ko`, `round_end`, `match_end`）供渲染特效与可选音效/台词消费。
   - **Step 7**：回合计时与 KO / Time Over 裁决，自动进入下回合重置或终局 `match_end`。
3. **预留多品类通用性接口**：
   - `Hitbox` 结构体统一包含可选 `zDepth`（2D 格斗时 `z=0` 恒通过；Phase 5 2.5D 清版直接启用）；
   - `resolveAttackHit(attacker, defender, skillSpec, opts)` 抽成纯函数导出，方便 Phase 5 群体清版与未来街霸方块/ARPG 直接调用！

---

## 4. 任务 3：`web/static/pet-kit/ai-brain.js`（扩充 60Hz 实时格斗 AI 轨）

### 4.1 `[MODIFY]` `web/static/pet-kit/ai-brain.js`
新增导出 `createFighterAI(opts)`：
- 参数：`difficulty: 'easy' | 'normal' | 'hard'`、`traits: { aggression, caution, liveliness, sociability }`、`profile`（读取 `combat.aiStyle` 与 `skills[]`）、`rng`。
- 行为特点：
  - **零延迟、纯本地 60Hz 决策**（绝不阻塞等待 LLM），按难度设置思考反应延迟（Easy 14 帧 / Normal 7 帧 / Hard 3 帧）与防御/对空成功率；
  - **真实输出虚拟搓招帧序列**：决定放 `236+P` 或 `623+P` 时，按角色当前朝向向输入队列逐帧送入 `2 → 3 → 6+P`（使 AI 走与人类完全一致的 `InputCore` 管线，且输入序列 HUD 可直观展示 AI 搓招！）；
  - **性格驱动风格**：
    - 高 `aggression`：偏爱前冲、压制普攻接取消必杀、贴脸打择；
    - 高 `caution`：偏爱中远距波动牵制、对手跳入时精准升龙对空、稳健站/蹲防；
    - 满气且连击命中或抓破绽时自动释放超杀；
  - 支持 AI vs AI 双方以不同性格原型激烈对抗，带防双方原地发呆死锁机制（长时间无接触自动推进）。

---

## 5. 任务 4：`web/static/pet-kit/render2d.js`（扩充格斗舞台、特效与训练 HUD）

### 5.1 `[MODIFY]` `web/static/pet-kit/render2d.js`
在 Phase 1 `drawPetFrame`/`drawGroundShadow` 基础上新增：
- `createStageCamera(opts)`：双人中心追踪、按间距平滑缩放（`zoom ∈ [0.82, 1.15]`）、受击/超杀屏幕震动与超杀暗屏聚光闪烁。
- `createFxSystem()`：消费 `combat-core` 产出的 `events[]`，纯 Canvas 2D 绘制打击火花、斩击弧、波动气弹/火焰波/穿透光束、升龙火焰柱、前冲半透明残影、KO 慢动作冲击波与招式名浮字。
- `drawFighterHUD(ctx, viewW, viewH, matchState, opts)`：
  - 顶部双边血条（含滞后扣减红血条）、头像/昵称/原型徽标、回合胜点圆灯、中央倒计时、连击数 `N HITS!` 弹出；
  - 底部双边气槽（满 100 亮起 `SUPER READY` 脉动高亮）；
  - **输入序列历史面板**（左 P1 / 右 P2，半透明深底竖排，用清晰矢量箭头 `← ↙ ↓ ↘ → ↗ ↑ ↖ ●` + 彩色圆标 `LP/HP/LK/HK` + 持续帧数显示最近 14 条输入，招式触发行高亮标注技能名！）；
  - **可选判定框调试层**（`opts.showBoxes === true`）：绿框 Hurtbox、红框 Hitbox、黄框 Pushbox、飞行道具判定圆、以及角色头顶实时帧态徽标（`Startup 5/12` / `Active` / `Recovery`）。

### 5.2 `[MODIFY]` 接线注册
- `web/static/pet-kit/index.js`：挂出 `InputCore`、`CombatCore`。
- `web/static/index.html`、`web/static/index-nopg.html`、`internal/feature/feature.go`：按依赖顺序登记 `/pet-kit/input-core.js`、`/pet-kit/combat-core.js`（位于 `pet-kit/index.js` 之前）。

---

## 6. 任务 5：`demo-games.js` 宿主升级 + `web/games/PetFighter/` 磁盘插件

### 6.1 `[MODIFY]` `web/static/demo-games.js` & `web/static/demo-designer.js`
1. `dgMakeHost(id, stageEl)`（`demo-games.js:230-282`）扩展 3 个方法/字段（完全向下兼容现有 `Unit01~06`）：
   - `petKit: window.PetKit || null`
   - `getPetManifest: function (petId) { return fetch('/api/pet/manifest/' + encodeURIComponent(petId)).then(...) }`
   - `getPetInstances: function () { return host.getPetState().then(...) }`
2. `dgLaunch`（`demo-games.js:285-315`）与 `demo-designer.js` 预览入口优化：
   - 允许 `game.json` 声明可选 `"phaser": false`（同步在 `internal/api/games/register.go` 的 `gameManifest`/`gameSummary` 透传可选 `Phaser *bool` 字段，缺省视为 `true` 保持既有游戏 100% 兼容）；
   - 当 `meta.phaser === false` 时，`dgLaunch` 跳过 `dgLoadPhaser()`，原生 `pet-kit` 游戏零延迟秒开！

### 6.2 `[NEW]` `web/games/PetFighter/game.json` & `web/games/PetFighter/main.js`
> 置于 `web/games/PetFighter/`，自动经 `web/games.go` (`//go:embed all:games`) 内嵌，支持在 Demo → Game Designer 点「Example Unit」播种、在右侧实时编辑招式参数热重载，也可在 Demo → Games 直接启动与全屏游玩。

`game.json`：
```json
{
  "id": "PetFighter",
  "title": "Pet Fighter — 街机格斗演示",
  "version": "1.0.0",
  "entry": "main.js",
  "phaser": false
}
```

`main.js` 核心功能闭环：
1. **启动与角色目录拉取**：通过 `host.getPetState()` + `host.getPetManifest(id)` 自动聚合所有内置 Pet、自定义 `.codex-pet` 与场上实例（附性格与默认原型），零外网/零额外图片依赖即可开打。
2. **模式与选人界面（轻量叠加在舞台 Canvas 内/顶部条）**：
   - 模式切换：`PvAI`（默认） / `PvP` / `AIvAI` / `Training`；
   - P1 / P2 分别选择角色、控制源（`Keyboard P1` / `Keyboard P2` / 动态识别的 `Gamepad #0/#1` / `AI (Easy/Normal/Hard)`）；
   - 快捷开关：`输入序列 HUD`（默认开）、`判定框调试`（默认关）、`招式出招表弹窗`（按所选角色动态列出所有技能名与搓招方向图标）、`按键重映射`（点击按钮按任意键盘键或手柄键绑定，经 `host.saveState` 持久化）、`可选 LLM 性格台词`（默认关；勾选且该 Pet 配了模型时，异步用 `host.llmChat` 在开局/赛后弹出 1 句角色台词气泡，失败静默忽略、绝不卡帧）。
3. **干净生命周期**：返回 `{ dispose() }`，停止时精准 `cancelAnimationFrame`、销毁键盘/手柄监听、释放 Canvas 与音频/定时器，并暴露 `window.__trgame = { getState(), match, dispose }` 供调试与 CDP 断言。

---

## 7. 必须编写的测试与验证命令

### 7.1 新增/更新测试
- **`web/pet-kit-fighter.test.js`（新增，零 DOM Node/Bun 无头确定性测试，核心门禁！）**：
  1. **搓招识别全矩阵**：正向（`facing=1`）与反向（`facing=-1`）下的 `236`、`214`、`623`（含 `323` 容错）、`41236`、`632146`、`236236`、`214214`、`22`、`[4]6` 蓄力（不足 30 帧不触发、≥30 帧触发）、负边沿触发、同帧超杀优先于必杀/普攻、输入历史队列合并准确性；
  2. **战斗确定性仿真**：Pushbox 防穿过（双方对跑 120 帧中心距恒 `>= pushboxW`）、下段攻站防必破/蹲防必挡、空中中段蹲防必破/站防必挡、投技破防与同时按拆投、普攻命中后取消必杀成功/未命中取消失败、双飞行道具对波互消、受击连段伤害补正递增递减、Training 自动回血回气；
  3. **AIvAI 稳定性压力测试**：使用 3 套原型互打连续仿真 5 场完整对战（最多 15000 逻辑帧），断言全部正常决出胜负（或 Time Over），全程无 `NaN` 坐标、无血量异常溢出、无死锁、无未捕获异常。
- `web/demo-games.test.js`：增加 `host.petKit`/`getPetManifest` 暴露断言与 `phaser: false` 跳过 `loadPhaser` 断言（原有 17 项全部保持绿灯）。
- `internal/api/games/register_test.go`：增加 `game.json` 可选 `phaser: false` 透传测试与 `PetFighter` 播种测试。

### 7.2 必须全部通过的验证命令
```powershell
go build ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/api/games/... ./internal/feature/... ./internal/pet/... ./internal/api/pet/...
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/desktop-pet.test.js
node web/assistant-demo.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
```

---

## 8. 强制文档同步与交接自检表

- 更新 `PROJECT_MAP.md`、`docs/gamedemo-progress.md`（同步 `host.petKit`、`phaser: false` 契约与 `PetFighter` 内嵌插件）及对应 `docs/changelog/`。
- 更新 `docs/pet-kit-plan/README.md` Phase 4 状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] `input-core.js` / `combat-core.js` / `ai-brain.js` / `render2d.js` 零 TinyLab 耦合。
  - [ ] `web/pet-kit-fighter.test.js` 搓招全矩阵 + 判定 + AIvAI 压力测试 100% 绿灯。
  - [ ] 既有 `Unit01~06` Phaser 插件与 Game Designer 预览/热重载零回归。
