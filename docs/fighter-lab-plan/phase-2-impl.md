# Phase 2（M2）详细实施文档：零依赖 `pet-kit` 格斗调试与 Dummy 内核增强（v0.5.0）

> **阶段定位**：在严格保持 `web/static/pet-kit/` 零外部依赖、零 TinyLab 宿主耦合的前提下，将格斗调试台所需的通用底层引擎能力下沉沉淀到 `pet-kit`（升级至 `v0.5.0`）：包括多图集与动画 Fallback 诊断、强制出招/站位/训练开关/热更新角色档案、完整帧快照与帧差优势计算、可配置 Dummy 控制器（姿态/6 态防御/Reversal/AI 切换），以及细粒度分层 `drawDebugBoxes`，并以 100% 确定性 Node 无头测试与孤立目录移植验证锁定质量。
>
> **前置条件**：**Phase 1（M1）独立审核已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. `web/static/pet-kit/pet-runtime.js`：动画 Fallback 诊断标记、全动画轨列表 `listAnimations(profile)`、不可变基础档案叠加内存编辑 `applyProfileEdits(baseManifest, overrides, edits)`。
2. `web/static/pet-kit/combat-core.js`：扩展 `snapshotCombatActor` 与命中/防御/霸体/投技事件（含 `frameAdvantage`）；在 `createFighterMatch` 上公开调试控制接口（`forceSkill` / `setPositions` / `setDistancePreset` / `setTrainingOptions` / `setOpponentEnabled` / `updateProfile`）。
3. `web/static/pet-kit/ai-brain.js`：新增零依赖 `createDummyController(opts)`（姿态、6 种防御模式、起身/防后 Reversal、AI 对练切换）。
4. `web/static/pet-kit/render2d.js`：升级 `drawDebugBoxes` 支持细粒度图层开关与选中框/8 手柄绘制，完全向后兼容 `drawFighterHUD` 的布尔 `showBoxes`。
5. `web/static/pet-kit/{index.js,package.json,README.md}`：版本升至 `0.5.0` 并补齐新 API 文档。
6. 新增 `web/pet-kit-debug.test.js` 无头确定性测试，扩充 `web/pet-kit-portable.test.js` 覆盖新增全部调试 API。

### Out of Scope（本阶段严禁越界）
- **不要**创建 `Fighter Lab` UI 页面、CSS、DOM 或前端路由（留待 Phase 3）。
- **不要**编写 ZIP 解包器或画布鼠标拖拽交互（留待 Phase 3–4）。
- **不要**破坏 `PetFighter`、`PetBeatEmUp` 与桌面多 Pet 舞台的既有行为（所有既有 API 必须 100% 向后兼容）。

---

## 2. 任务 1：`web/static/pet-kit/pet-runtime.js`（Fallback 诊断、轨道枚举与热编辑合并）

### 2.1 `[MODIFY]` `web/static/pet-kit/pet-runtime.js`
1. **显式动画 Fallback 诊断**：
   - 修改 `getAnimationSpec(profile, animName)` 返回对象增加两个字段：
     - `requestedName`: 归一化后的原始请求动画名（若入参为空则取 `profile.defaultAnimation || 'idle'`）；
     - `isFallback`: 布尔值——当且仅当请求了显式动画名且该动画名**未直接存在于 `profile.animations`**（即通过 `triggers` 或 `ANIMATION_FALLBACK_CHAINS` 或默认 `idle` 兜底）时为 `true`；若 `profile.animations[requestedName]` 直接命中则为 `false`。
   - 修改 `createSpriteClock(profile, opts)` 的 `getCurrentFrame()` 与 `getState()` 透出 `isFallback: !!spec.isFallback` 与 `requestedAnimation` / `resolvedAnimation`。
2. **新增 `listAnimations(profile)`**：
   - 枚举 `profile.animations` 中的全部可用动画轨，返回有序数组：
     `[{ name, sheet, fileName, row, col, frames, fps, totalMs, loop, next, frameWidth, frameHeight, label, tags }]`
   - 其中 `fileName` 复用 Phase 1 新增的 `resolveSheetFileName(profile, sheetKey)`。
3. **新增 `applyProfileEdits(baseProfile, edits)`**：
   - 输入：原始 `profile`（由 `resolveCharacterProfile` 生成，**绝不原地修改**）与内存编辑补丁 `edits = { combat?: {...}, skillsById?: { [skillId]: partialOrFullSkill } }`；
   - 输出：深拷贝并归一化后的新 `CharacterProfile`（校验 `pushbox` / `hurtboxStand` / `hurtboxCrouch` / `hurtboxAir` / `hitbox` 宽高为正有限数、`frameData` 各段为非负整数且 `startup + active + recovery >= 1`），供调试台安全热更新战斗核心。
4. 导出表补充：`listAnimations`、`applyProfileEdits`（保留 Phase 1 的 `resolveSheetFileName`）。

---

## 3. 任务 2：`web/static/pet-kit/combat-core.js`（帧快照增强、帧差优势与调试控制接口）

### 3.1 `[MODIFY]` `web/static/pet-kit/combat-core.js`

#### A. 快照字段补齐（`snapshotCombatActor`）
在保持所有现有字段不变的前提下，补充以下只读字段：
- `stateTimer`: `f.stateTimer`（当前 `hitstun` / `blockstun` / `knockdown` / `wakeup` / `dash_*` 剩余帧数）
- `moveActive`: `moveTiming ? moveTiming.active : 0`
- `moveRecovery`: `moveTiming ? moveTiming.recovery : 0`
- `crouching`: `!!f.crouching`
- `invulnActive`: `f.invulnFrames > 0 || inFrameWindow(f.moveFrame, f.move && f.move.frameData && f.move.frameData.invulnFrames)`
- `armorActive`: `f.state === 'attack' && inFrameWindow(f.moveFrame, f.move && f.move.frameData && f.move.frameData.armorFrames)`
- `invulnWindow`: `(f.move && f.move.frameData && Array.isArray(f.move.frameData.invulnFrames)) ? f.move.frameData.invulnFrames.slice(0, 2) : null`
- `armorWindow`: `(f.move && f.move.frameData && Array.isArray(f.move.frameData.armorFrames)) ? f.move.frameData.armorFrames.slice(0, 2) : null`
- `enabled`: `f.enabled !== false`（对手禁用时为 `false`）

#### B. 打击/防御事件补齐与精确帧差优势（`frameAdvantage`）
在 `applyCombatOutcome`（近战与飞行道具统一路径）派发 `hit`、`block`、`armor` 事件时，计算并附带：
- `skillId`: `skill.id || ''`
- `skillName`: `skill.name || skill.id || ''`
- `level`: `(skill.hit && skill.hit.level) || 'mid'`
- `chip`: `res.chip || 0`
- `hitstun`: `res.hitstun || 0`
- `blockstun`: `res.blockstun || 0`
- `attackerRecoveryLeft`:
  - 若 `attacker` 当前处于 `state === 'attack'` 且有 `move`：`Math.max(0, getMoveTiming(attacker.move).total - attacker.moveFrame)`；
  - 若攻击来自飞行道具且 `attacker` 已结束收招（非 `attack` 态）：`0`。
- `frameAdvantage`:
  - `outcome === 'hit'`（且非 `knockdown` / 非 `ko`）：`res.hitstun - attackerRecoveryLeft`（正值=攻方有利如 `+3`，负值=攻方不利如 `-4`）
  - `outcome === 'hit'`（击倒 `knockdown`）：以倒地+起身总帧减去攻方剩余后摇计算（例如 `(DEFAULT_KNOCKDOWN_FRAMES + DEFAULT_WAKEUP_FRAMES) - attackerRecoveryLeft`，或显式附带 `knockdown: true`）
  - `outcome === 'block'`：`res.blockstun - attackerRecoveryLeft`
  - `outcome === 'armor'`：`0 - attackerRecoveryLeft`（攻方仍须走完后摇，守方未进硬直）

#### C. `createFighterMatch` 新增调试控制方法
全部挂载在 `createFighterMatch(opts)` 返回对象上（既有方法零改动）：

1. **`forceSkill(slot, skillId, opts)`**：
   - `slot`: `'p1' | 'p2'`；
   - `opts`: `{ ignoreMeter = true, allowInterrupt = true, resetToGround = false }`；
   - 查找 `f.skills` 中 `id === skillId` 的技能（未找到返回 `{ ok: false, reason: 'skill_not_found' }`）；
   - 若 `f.enabled === false` 返回 `{ ok: false, reason: 'actor_disabled' }`；
   - 若 `!opts.ignoreMeter && f.meter < (skill.meterCost || 0)` 返回 `{ ok: false, reason: 'insufficient_meter' }`；
   - 若 `opts.resetToGround && !f.actor.grounded` 将其落地；
   - 若 `opts.allowInterrupt !== false` 允许在空闲/走/蹲/跳/攻击后摇等态直接强制起招（清 `hitstop`/`stateTimer` 并调用 `applyStartSkill`，若 `ignoreMeter` 为 true 则不扣气不足报错）；
   - 返回 `{ ok: true, skillId: skill.id, animation: skill.animation || '' }`。

2. **`setPositions(p1X, p2X, opts)`** 与 **`setDistancePreset(preset)`**：
   - `setPositions(p1X, p2X, opts)`：`opts = { resetState = true, clearProjectiles = true }`；将 `p1.actor.x` / `p2.actor.x` 夹紧至合法舞台范围 `[halfW, stageWidth - halfW]`，落地 `y = 0, vy = 0, vx = 0`，自动刷新面向 `updateFacing(p1, p2)` / `updateFacing(p2, p1)`；
   - `setDistancePreset(preset)`：支持 `'close'`（间距 `115px`，居中）、`'mid'`（间距 `290px`，居中）、`'far'`（间距 `560px`，居中）、`'corner-right'`（P2 贴右版边 `stageWidth - 70`，P1 在其左 `125px`）、`'corner-left'`（P2 贴左版边 `70`，P1 在其右 `125px`）。

3. **`setTrainingOptions(opts)`**：
   - 支持 `{ autoRefillHp?: boolean, infiniteMeter?: boolean, fixedHp?: number | null, refillDelayFrames?: number }`；
   - 缺省与既有 `mode === 'training'` 行为 100% 一致（`autoRefillHp: true, infiniteMeter: true, refillDelayFrames: 90`）；
   - 当用户将 `autoRefillHp` 设为 `false`（且可选指定 `fixedHp`，如 `300`）时，即使在 Training 模式下也不再自动回满血，并允许正常触发 `ko`、倒地与击杀动画（供作者测试 KO 演出！同时允许点击重置或 `resetRound` 恢复）。

4. **`setOpponentEnabled(enabled)`**：
   - 默认 `true`；设为 `false` 时标记 `p2.enabled = false`，将 P2 从 `ActorWorld` 碰撞分离中隔离、在攻击判定与飞行道具命中中跳过，且在 `stepFrame` 中跳过 P2 物理/AI 步进；重新设为 `true` 时无缝恢复参与碰撞与对战。

5. **`updateProfile(slot, nextProfile)`**：
   - 热更新 `p1` 或 `p2` 的 `profile` / `stats` / `combat` / `skills`；
   - 同步更新 `actor.halfW = combat.pushbox.w / 2`、若 `maxHp` 变化则按比例或夹紧更新 `hp`、更新 `maxMeter`；
   - 若该角色正处于被编辑技能的攻击中，同时同步更新 `f.move` 引用至新技能定义，使微调 hitbox/帧数据立即在下一帧生效而不强制打断姿态！

6. **支持 `stepFrame` 消费 `input.forceSkillId`（与 Dummy Reversal 协同）**：
   - 当 `p1Input` 或 `p2Input` 包含可选字符串 `forceSkillId` 时，若该角色处于可行动首帧（非 `hitstun`/`blockstun`/`knockdown`/`wakeup`/`ko`），由 `stepFrame` 自动通过 `forceSkill(slot, input.forceSkillId, { ignoreMeter: false, allowInterrupt: false })` 触发（若为训练模式无限气则天然满足气耗），使 `DummyController` 无需直接持有 `match` 句柄即可实现精确第 1 帧 Reversal！

---

## 4. 任务 3：`web/static/pet-kit/ai-brain.js`（零依赖 `createDummyController`）

### 4.1 `[MODIFY]` `web/static/pet-kit/ai-brain.js`
新增导出 `createDummyController(opts)`（纯函数对象，零 DOM/宿主依赖）：

1. **配置结构**：
   ```js
   {
     mode: 'dummy',            // 'dummy' | 'ai'
     aiDifficulty: 'normal',   // 'easy' | 'normal' | 'hard' (mode === 'ai' 时生效)
     stance: 'stand',          // 'stand' | 'crouch' | 'jump'
     guard: 'none',            // 'none' | 'all' | 'after_first' | 'high_only' | 'low_only' | 'random'
     reversal: {
       enabled: false,
       onWakeup: true,
       onBlock: true,
       onHit: false,
       skillId: ''             // 目标反击技能 id
     },
     profile: null,
     rng: null                 // 默认确定性 LCG / Mulberry32，可注入种子测试
   }
   ```
2. **核心状态机与每帧决策 `nextInput(matchState, slot)`**：
   - 当 `config.mode === 'ai'` 时，惰性复用内部 `createFighterAI({ difficulty: config.aiDifficulty, profile: config.profile, rng })` 返回真实虚拟搓招输入。
   - 当 `config.mode === 'dummy'` 时：
     - **Reversal 触发判定**：追踪上一帧 `prevState`（`wakeup` / `blockstun` / `hitstun`）；当本帧刚好离开上述对应状态进入自由态（`idle`/`crouch`/`walk_*`），且配置了对应的 `onWakeup` / `onBlock` / `onHit` 与有效 `skillId` 时，本帧立即返回 `{ rawDir: 5, buttons: [], forceSkillId: config.reversal.skillId }`！
     - **来袭威胁检测**：检测对手是否处于 `state === 'attack'`（且尚未进入收招末尾或处于 `startup`/`active`）或存在朝己方飞来的敌方飞行道具；识别威胁攻击段位 `threatLevel`（查对手 `profile.skills` 中对应 `moveId` 的 `hit.level`，飞行道具默认为 `'mid'`）。
     - **6 种防御策略**：
       - `'none'`：不防御。
       - `'all'`：威胁存在时，若 `threatLevel === 'low'` 则输出相对方向 `1`（蹲防），否则输出相对方向 `4`（站防）。
       - `'after_first'`：追踪 `guardArmed`——对手连段首次命中己方（`self.state === 'hitstun'` 或 `opp.comboCount > 0`）后立刻 `guardArmed = true`，此后在任何可防御威胁下按 `'all'` 方式防御；当对手完全结束攻击且己方回到自由态连续超过 `18` 帧后自动复位 `guardArmed = false`（精准区分真连与伪连！）。
       - `'high_only'`：威胁存在时恒输出相对方向 `4`（防上/中段，必吃下段 `low`）。
       - `'low_only'`：威胁存在时恒输出相对方向 `1`（防下/中段，必吃空中中段 `high`）。
       - `'random'`：按新威胁 ID（`opp.moveId + ':' + opp.stateFrame<=2` 或新飞行道具 id）调用一次 `rng() < 0.5` 锁存本招防/不防，避免招式期间每帧抖动！
     - **相对方向转原始方向**：用 `facing === -1` 左右镜像回 `rawDir`（复用 `toRelativeDir` 对称性：`rel 4` 在 `facing=-1` 时为 `raw 6`，`rel 1` 在 `facing=-1` 时为 `raw 3`），确保左右换边后防御 100% 正确！
     - **姿态输出（无防御覆盖时）**：
       - `'stand'` → `{ rawDir: 5, buttons: [] }`
       - `'crouch'` → `{ rawDir: 2, buttons: [] }`
       - `'jump'` → 地面时输出 `{ rawDir: 8, buttons: [] }`，空中输出 `{ rawDir: 5, buttons: [] }`（实现稳定连续原地跳跃，专用于测对空技！）
3. **对外方法**：`nextInput(matchState, slot)`、`setConfig(partial)`、`getConfig()`、`setProfile(profile)`、`reset()`。

---

## 5. 任务 4：`web/static/pet-kit/render2d.js`（细粒度分层判定框与锚点/帧框渲染）

### 5.1 `[MODIFY]` `web/static/pet-kit/render2d.js`
1. **升级 `drawDebugBoxes(ctx, matchState, toScreenFn, boxOpts)`**：
   - 归一化选项：
     - 若 `boxOpts` 未传或为 `true`：等价于 `{ showPushbox: true, showHurtbox: true, showHitbox: true, showProjectiles: true, showAnchor: false, showFrameBorder: false, showFrameBadge: true }`（与 Phase 4 行为 100% 一致！）。
     - 若 `boxOpts` 为对象：各开关独立控制：
       - `showPushbox`（黄框 `rgba(250, 204, 21, 0.9)`）
       - `showHurtbox`（绿框 `rgba(74, 222, 128, 0.95)`）
       - `showHitbox`（红框 `rgba(248, 113, 113, 0.98)`）
       - `showProjectiles`（飞行道具橙红判定圆）
       - `showAnchor`（脚底原点 `(f.x, f.y)` 亮青十字准星 + 水平地面基准短线）
       - `showFrameBorder`（若 `boxOpts.spriteRects && boxOpts.spriteRects[f.slot]` 提供 `{ x, y, w, h }`，绘制虚线精灵帧边界框）
       - `showFrameBadge`（角色头顶实时帧态徽标，补充 `ARMOR` 高亮）
       - `selectedBox`（可选 `{ slot, kind: 'hitbox'|'hurtbox'|'pushbox' }`：对被选中的判定框加粗高亮并绘制 8 个 `6×6` 白色描边缩放手柄，供 Phase 4 画布直拖使用）
   - 若某角色 `f.enabled === false`（Dummy 已隐藏），自动跳过绘制该角色所有框与徽标。
2. **兼容 `drawFighterHUD(ctx, viewW, viewH, matchState, opts)`**：
   - `if (opts.showBoxes && typeof opts.toScreen === 'function')` 改为透传 `opts.showBoxes` 给 `drawDebugBoxes(ctx, matchState, opts.toScreen, opts.showBoxes === true ? undefined : opts.showBoxes)`；
   - 若 `p2.enabled === false`，隐藏 P2 侧的输入历史列或灰显标记 `DUMMY OFF`。

---

## 6. 任务 5：版本升级、文档与全量确定性无头测试

### 6.1 `[MODIFY]` `web/static/pet-kit/index.js`、`package.json`、`README.md`
- `VERSION` 升至 `'0.5.0'`（`index.js` 与 `package.json` 同步）；
- `README.md` 补充 `v0.5.0` 新增的调试与 Dummy API 说明。

### 6.2 `[NEW]` `web/pet-kit-debug.test.js`（零 DOM 确定性无头门禁测试）
必须覆盖以下全部硬场景（禁止弱断言）：
1. **Runtime 诊断与热编辑**：
   - `getAnimationSpec` / `SpriteClock` 对存在轨 `isFallback === false`、对缺失轨（如 `sp-projectile` 回退到 `idle`）`isFallback === true`；
   - `listAnimations` 返回正确轨道与图集文件名；
   - `applyProfileEdits` 修改 `hurtboxStand` 与单个技能 `hitbox`/`frameData` 后不污染原 `baseProfile` 对象。
2. **`createFighterMatch` 调试接口**：
   - `forceSkill('p1', 'shoto-super', { ignoreMeter: true })` 在 0 气下仍可立即出超杀；`ignoreMeter: false` 在 0 气下返回 `{ ok: false, reason: 'insufficient_meter' }`；
   - `setDistancePreset` 全 5 档（`close` / `mid` / `far` / `corner-left` / `corner-right`）坐标与间距断言；
   - `setTrainingOptions({ autoRefillHp: false, fixedHp: 120 })` 下连续攻击能真实打出 `ko` 事件且不再自动回血；恢复 `autoRefillHp: true` 后自动回血；
   - `setOpponentEnabled(false)` 后 P1 穿过原 P2 坐标无推挤且攻击不产生命中事件；恢复 `true` 后碰撞恢复；
   - `updateProfile('p1', edited)` 将某招 `hitbox.w` 从 40 扩至 240 后原本挥空的距离立即转为命中。
3. **帧差优势（`frameAdvantage`）精确数学校验**：
   - 对已知帧数据的普攻（如 `shoto-lp`：`startup=4, active=3, recovery=8, total=15, hitstun=13, blockstun=10`）在首 active 帧（`moveFrame=5`，剩余 `15-5=10` 帧）命中时，断言 `hit` 事件 `frameAdvantage === 13 - 10 === +3`，`block` 事件 `frameAdvantage === 10 - 10 === 0`；
   - 对高后摇重招（如 `shoto-hk`）被防时断言 `frameAdvantage < 0`（确凿负帧！）。
4. **`createDummyController` 全矩阵（含左右换边镜像验证）**：
   - `stance`: `'stand'` 输出 5、`'crouch'` 输出 2、`'jump'` 触发真实离地 `grounded === false`；
   - `guard: 'none'` 吃下段/上段；
   - `guard: 'all'` 同招下段 `2LK` 与空中中段 `j.HP` 全部成功格挡；
   - `guard: 'high_only'` 挡住 `j.HP`、必吃 `2LK`；
   - `guard: 'low_only'` 挡住 `2LK`、必吃 `j.HP`；
   - `guard: 'after_first'`：第 1 击必命中，随后若攻方出伪连（间隔大），第 2 击必被防御！
   - `guard: 'random'`：注入确定性种子下既产生 `hit` 又产生 `block`，且同一次攻击多帧内不闪烁切换；
   - `reversal`：开启 `onBlock: true` 并配置 `shoto-rising`，P1 普攻打防后 Dummy 在解冻第 1 帧自动触发 `shoto-rising`（`skill_start` 事件确认）；开启 `onWakeup: true` 被扫倒起身第 1 帧触发反击；
   - `mode: 'ai'` 正常输出多帧移动/攻击输入。
5. **分层 `drawDebugBoxes` 渲染隔离**：
   - 使用 mock Canvas 2D context 记录 `strokeStyle` / `strokeRect` / `arc` / `moveTo` 调用：
     - `{ showHitbox: true, showHurtbox: false, showPushbox: false, showProjectiles: false, showFrameBadge: false }` 仅画红框，不画绿框/黄框；
     - `{ showHitbox: false, showHurtbox: true, showPushbox: false, showAnchor: true, showFrameBorder: true }` 仅画绿框 + 锚点十字 + 帧虚线框；
     - 传统 `showBoxes: true` 仍绘制全套三框。

### 6.3 `[MODIFY]` `web/pet-kit-portable.test.js`
在孤立临时目录子进程验证脚本 `verify-standalone.js` 中增加对 `VERSION === '0.5.0'`、`Runtime.listAnimations` / `applyProfileEdits`、`CombatCore` 的 `forceSkill` / `setDistancePreset` / `frameAdvantage`、`AiBrain.createDummyController` 及分层 `Render2D.drawDebugBoxes` 的实跑断言。

### 6.4 必须全部通过的验证命令
```powershell
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-portable.test.js
node web/demo-games.test.js
node web/desktop-pet.test.js
go build ./...
```

---

## 7. 强制文档同步与交接自检表

- 更新 `PROJECT_MAP.md`（顶部替换单行“最后核对”；更新 §18.2 `pet-kit` 版本 `v0.5.0` 与新增调试/Dummy 能力描述及测试列表）并追加流水到 `docs/changelog/PROJECT_MAP.md`。
- 更新 `docs/fighter-lab-plan/README.md` Phase 2 实施状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] `web/static/pet-kit/` 静态扫描零 TinyLab 耦合，`pet-kit-portable.test.js` 孤立复制 PASS。
  - [ ] `web/pet-kit-debug.test.js` 全部 5 大类场景 100% 绿灯。
  - [ ] `PetFighter`、`PetBeatEmUp` 与桌面多 Pet 测试零回归。
  - [ ] 未提前编写任何 Phase 3–4 前端调试台 UI 代码。
