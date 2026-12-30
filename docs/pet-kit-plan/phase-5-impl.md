# Phase 5（M3）详细实施文档：`PetBeatEmUp` 2.5D 清版横版闯关 Demo + 跨项目解耦封板

> **阶段定位**：以 Phase 4 格斗引擎为基座，用**最小通用增量**验证其向 **2.5D 街机清版横版闯关（Belt-Scroller，如《怒之铁拳》/《恐龙快打》风格）** 的平滑扩展能力；交付 `web/games/PetBeatEmUp/` 完整可玩闯关 Demo；完成 `web/static/pet-kit/` 跨项目独立移植验证、未来多品类（街霸方块 / Top-down ARPG / SRPG）挂接指南沉淀，以及全仓架构文档终态封板。
>
> **前置条件**：**Phase 1–4 独立审核均已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. `pet-kit` 2.5D 清版薄扩展（严控最小增量，严禁复制 `combat-core`/`input-core`/`pet-runtime` 代码）：
   - `actor-world.js` 验证并补齐 `belt25d` 模式卷轴边界锁定与按 `z` 排序输出；
   - `combat-core.js` 新增多目标群体战斗会话 `createBrawlerSession(config)`（复用既有招式/搓招/帧数据/飞行道具，启用 `team` 阵营隔离、`zDepth` 纵深判定与单招多目标去重命中）；
   - `ai-brain.js` 新增 `createBrawlerEnemyAI`（多杂兵协作进攻令牌防叠罗汉 + Boss 多阶段招式策略）；
   - `render2d.js` 增补 2.5D 纵深地面带绘制、按 `z` 排序实体与动态地面阴影、卷轴镜头 `GO →` 提示、敌人头顶小血条与 Boss 底部大血条。
2. 新增 `web/games/PetBeatEmUp/{game.json, main.js}` 磁盘游戏插件（3 个锁屏波次区域 + 多性格/外观 Pet 杂兵 + Boss 战 + 道具拾取 + 键盘/手柄 + 搓招必杀 + 积分存档）。
3. 完善 `web/static/pet-kit/README.md` 独立跨项目移植文档（含零 TinyLab 独立运行示例 + 街霸方块 / Top-down ARPG / Top-down SRPG 挂接契约），新增脱离仓库独立目录的移植性验证测试。
4. 全仓架构文档终态封板（`PROJECT_MAP.md`、`docs/assistant-architecture.md`、`docs/gamedemo-progress.md`、`docs/config-registry-state-architecture.md` 及对应 changelog）。

### Out of Scope（本阶段严禁越界）
- **不要在本阶段实现** 街霸方块、ARPG、SRPG 具体游戏插件（仅在 `pet-kit/README.md` 中沉淀清晰的 Adapter 与复用契约，待后续按需新建插件即可）。

---

## 2. 任务 1：`pet-kit` 2.5D 清版通用薄扩展（复用 > 90% 既有内核）

### 2.1 `[MODIFY]` `web/static/pet-kit/actor-world.js`
- 确认 `mode: 'belt25d'` 支持：
  - 水平卷轴动态边界更新 `setHorizontalBounds(minX, maxX)`（用于闯关区域锁屏与解锁推进）；
  - 纵深地面带约束 `z ∈ [minZ, maxZ]`（如 `[0, 180]`），`y >= 0` 跳跃与重力落地；
  - 仅在 `Math.abs(a.z - b.z) <= (a.zHalf + b.zHalf)` 时触发 Pushbox 水平推挤分离，避免不同纵深行的角色互相挡路；
  - 提供辅助方法 `getDepthSortedActors()`（按 `z ASC` 稳定排序供 `render2d` 实现正确前后遮挡）。

### 2.2 `[MODIFY]` `web/static/pet-kit/combat-core.js`
新增导出 `createBrawlerSession(opts)`（**严禁拷贝粘贴 `createFighterMatch` 代码**，将共用动作帧推进、招式取消、飞行道具步进与 `resolveAttackHit` 抽为内部共享管线）：
- 支持 `actors[]` 多实体列表，每个实体附 `team: 'player' | 'enemy'`、`role: 'hero' | 'grunt' | 'elite' | 'boss'`。
- **纵深攻击判定**：近战 Hitbox 与飞行道具均校验 `Math.abs(attacker.z - defender.z) <= (hit.zDepth || attacker.combat.zDepthDefault || 28)`；未命中同纵深带绝不误伤。
- **一招多目标命中**：单个攻击窗维护 `hitTargetIds: Set<actorId>`，确保一记横扫/波动可同时打飞纵深带内多个杂兵且每只杂兵只受一次伤害，各自触发独立受击硬直与击飞。
- **移动与搓招兼容**：
  - 地面自由 8 向移动（左右 `vx` + 上下纵深 `vz`，移动中按跳跃键起跳，按攻击/搓招键进入招式态）；
  - **同时支持完整街机搓招**（`236+P`、`623+P`、`214+K`、`236236+P` 等，输入序列 HUD 可选开启）与**可选一键快捷必杀键**（例如 `S` 键或手柄 `RB` 消耗少量气槽一键释放主必杀，降低清版游玩疲劳度）。
- **轻量拾取物与关卡波次接口**：
  - 支持掉落物 `pickups[]`（`heal` 回血道具、`meter` 充能道具，同纵深接触自动拾取并派发 `pickup` 事件）；
  - 支持声明式区域触发器 `zones[]`（`triggerX`, `lockMinX`, `lockMaxX`, `waves[]`，当前区域所有敌人清零自动解锁并派发 `zone_cleared`）。

### 2.3 `[MODIFY]` `web/static/pet-kit/ai-brain.js`
新增导出 `createBrawlerEnemyAI(opts)`：
- **协同进攻令牌池（Attack Token Pool）**：全局最多允许 `maxSimultaneousAttackers`（默认 `2`）个杂兵同时处于积极近身攻击态，其余杂兵自动在玩家左右两侧保持警戒游走/包夹站位，还原经典街机清版节奏，防止敌人叠成一团秒杀玩家。
- **多兵种与 Boss 策略**：
  - `grunt`（普通杂兵）：低攻击频次、基础普攻与偶尔前冲；
  - `elite`（精英怪）：会拉纵深闪避并释放角色必杀技；
  - `boss`（关卡 Boss）：两阶段 AI（HP < 50% 进入狂暴阶段，缩短冷却、优先使用霸体技/飞行道具与超必杀，并派发阶段台词事件）。

### 2.4 `[MODIFY]` `web/static/pet-kit/render2d.js`
新增 2.5D 清版舞台辅助绘制：
- `drawBeltStageBackground(ctx, camX, viewW, viewH, groundBand)`：程序化绘制多视差层次街景/地面透视线与可活动纵深带边界提示（零外部贴图即可清爽美观）；
- `drawBrawlerScene(ctx, sessionState, opts)`：按 `z ASC` 依次绘制地面动态阴影 + 拾取物 + 角色帧 + 飞行道具 + 程序化技能特效 + 敌人头顶紧凑血条 + 顶部玩家血/气/分数/连击 HUD + Boss 大血条 + 清区闪烁 `GO →` 指示 + 可选左侧输入序列历史与判定框调试层。

---

## 3. 任务 2：`web/games/PetBeatEmUp/` 磁盘游戏插件

### 3.1 `[NEW]` `web/games/PetBeatEmUp/game.json` & `main.js`

`game.json`：
```json
{
  "id": "PetBeatEmUp",
  "title": "Pet Beat 'em Up — 2.5D 清版横版闯关",
  "version": "1.0.0",
  "entry": "main.js",
  "phaser": false
}
```

`main.js` 核心闭环：
1. **角色选择与资产复用**：自动拉取 TinyLab 全部内置/自定义 Desktop Pet，玩家任选其一（支持键盘 P1 或原生手柄），敌人波次与 Boss 自动从其余 Pet 资产与 3 套原型中抽取实例化。
2. **完整 3 区域演示关卡**（卷轴总长 `~3200px`）：
   - **Zone 1（街头热身）**：2 波近战杂兵（含回血掉落），教学式体验 2.5D 纵深走位与搓招连击；
   - **Zone 2（危机夹击）**：近战高速型 + 远程波动型精英混编波次（测试多目标命中与纵深闪避飞行道具）；
   - **Zone 3（终局 Boss 战）**：重装/波升双阶段 Boss + 随从增援，击败后进入胜利结算。
3. **高分存档与控制体验**：
   - 结算展示通关评分（连击最高数 + 剩余血量 + 通关时间），经 `host.saveState` / `host.loadState` 持久化历史最高分（`/api/games/PetBeatEmUp/state`）；
   - 顶栏支持开关：`输入序列 HUD`、`判定框调试（含 zDepth 脚底纵深带可视化）`、`一键重开`；
   - 返回干净 `{ dispose() }` 并暴露 `window.__trgame = { getState(), session, dispose }`。

---

## 4. 任务 3：`pet-kit` 跨项目移植规范与未来品类契约文档

### 4.1 `[MODIFY]` `web/static/pet-kit/README.md`
完善为**独立项目可直接照搬的完整开发手册**，包含：
1. **目录结构与 6 模块 API 速查**（`Runtime`, `ActorWorld`, `Render2D`, `AiBrain`, `InputCore`, `CombatCore`）。
2. **零 TinyLab 独立接入示例**：
   - 浏览器 `<script>` 原生 HTML 最小可运行示例；
   - Node / Bun 无头确定性仿真（`require('./pet-kit')`）最小示例。
3. **5 大宿主 Adapter 契约表**：AssetAdapter、MemoryStoreAdapter、LLMAdapter、SaveStateAdapter、InputDeviceAdapter。
4. **后续 3 类衍生 Demo 挂接蓝图（零修改核心层）**：
   - **街霸方块（Puzzle Fighter）**：外部方块棋盘模块监听消除/连消 → 映射为角色 `skills[]` 索引，直接调用 `CombatCore` + `Render2D` 播放攻防动画、伤害结算与特效；
   - **Top-down ARPG**：`ActorWorld (mode: 'free2d')` + `CombatCore.createBrawlerSession`（`z` 映射为平面 `y`、启用 `team` 判定与招式冷却）+ `AiBrain`；
   - **Top-down SRPG**：直接读取 `PetRuntime.resolveCharacterProfile` 的 `stats`/`persona`/`skills` 驱动战棋数值与棋盘立绘，进入接战演出时实例化短回合 `CombatCore` + `Render2D` 播放攻防动作！

---

## 5. 必须编写的测试与验证命令

### 5.1 新增测试
- **`web/pet-kit-brawler.test.js`（新增，零 DOM Node/Bun 无头测试）**：
  - `belt25d` 纵深判定测试：同 `z` 命中、`Math.abs(dz) > zDepth` 明确未命中、单招同时命中 3 名同纵深杂兵且每只只扣血 1 次；
  - 区域锁屏与清怪解锁推进测试（Zone 1 → Zone 2 → Zone 3 Boss 击杀 → 通关态）；
  - 协同进攻令牌池测试（同屏 5 只杂兵时处于进攻态数量恒 `<= 2`）；
  - 拾取回血/充能道具与全过程零 `NaN` 断言。
- **`web/pet-kit-portable.test.js`（新增，跨项目终极解耦自证测试）**：
  - 在测试中将 `web/static/pet-kit/` 整体递归复制到 `os.tmpdir()` 下全新孤立目录（与 TinyLab 仓库完全隔离），使用子进程从该孤立目录 `require` 加载并跑通 `Runtime` + `ActorWorld` + `InputCore` + `CombatCore`（格斗 + 2.5D 清版）+ `AiBrain`（社交记忆 + 实时战斗），验证 100% 零外部依赖与零宿主符号引用！

### 5.2 全仓终态回归验证命令
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./...
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-portable.test.js
node web/desktop-pet.test.js
node web/settings-assistant-modal.test.js
node web/assistant-demo.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
```

---

## 6. 强制文档终态封板与交接自检表

本阶段完成后，做一次全仓文档收口同步：
- `PROJECT_MAP.md`：更新顶部单行“最后核对”摘要、补齐 `web/static/pet-kit/` 全部 6 模块及 `web/games/PetFighter/`、`web/games/PetBeatEmUp/`、更新 §23 规划占位（标记已完成移入正文）与 §24 速查表；过程叙述追加 `docs/changelog/PROJECT_MAP.md`。
- `docs/gamedemo-progress.md`：登记 `PetFighter` 与 `PetBeatEmUp`、更新 `host.petKit` 与 `phaser: false` 契约及验证记录。
- `docs/assistant-architecture.md` & `docs/config-registry-state-architecture.md`：抽查核实所有行号与字段锚点与最终代码 100% 一致。
- `docs/pet-kit-plan/README.md`：将 Phase 5 状态更新为 `[x] 待独立审核`。
