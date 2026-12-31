# Phase 4（M4）详细实施文档：Assistant Demo 7+1 全形态 2D 精灵测试台引擎升级

> **阶段定位**：全面升级 `web/static/assistant-demo.js`（及其样式、双语词条、快捷键提示与 VM 单元测试），将其扩充为覆盖 **Scroller（4 态）/ Topdown（3 态）/ Isometric（1 态）共 7+1 种 2D 游戏形态**的通用测试台，完整消费 `.codex-pet` v3 `locomotion` 协议与多图集（含内置 `Neko Ojousama v3` 及用户自定义包），修复连字符/下划线命名断层与自动水平镜像，并补齐轻量程序化玫瑰魔法弹幕与等距网格寻路演示。
>
> **前置条件**：**Phase 3 独立审核必须为 `PASS`**。开工前须先阅读 [`README.md`](README.md)、`AGENTS.md` 与 `web/static/assistant-demo.js`。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. **升级 `ADEMO_TYPES` 两级菜单为 7+1 全形态**：
   ```js
   var ADEMO_TYPES = {
     scroller:  ['Platformer', 'RunAndGun', 'BeatEmUp', 'SideSTG'],
     topdown:   ['ARPG', 'VertSTG', 'Survivor'],
     isometric: ['Tactic']
   };
   ```
2. **接入 `GET /api/pet/manifest/{id}` 消费 `locomotion` 扩展元数据 + 多图集渲染升级**：
   - `ademoLoadActions()` 在加载 `/api/pet/state` 时，兼容**内置 bundle（`builtin-neko-ojousama`）与自定义 bundle** 的全部 `sprite.sheets`（统一经 `/api/pet/assets/{id}/{fileName}` 拉取并去重缓存）；
   - 并行请求 `GET /api/pet/manifest/{id}` 读取 `locomotion`（若无则安全降级默认策略），解析 `facingPolicies`、`symmetricMirror`（`horizontalMirrorRightToLeft`、`leftNativeAnimations`）与 `projectileStyle`（颜色/形状）；
   - 保持跨图集动作切换时**脚底中心锚点稳定**（例如从 `192×208` `base` 切到 `256×256` `combat` 攻击帧时，以角色脚底中心为基准缩放对齐，不产生上下跳帧或偏移）。
3. **统一动作别名链（双向兼容连字符与下划线）+ 真正生效的自动水平镜像**：
   - `EVENT_ALIASES` 同时覆盖连字符标准名（`crouch`、`crouch-walk`、`aim-right`/`aim-up`/`aim-diag-up`/`aim-diag-down`/`crouch-shoot`、`walk-up`/`walk-down`/`walk-up-right`/`walk-down-right`/`walk-up-left`/`walk-down-left`、`atk-up`/`atk-down`、`stg-side-idle`/`stg-side-up`/`stg-side-down`、`stg-vert-idle`/`stg-vert-left`/`stg-vert-right`、`atk-hp`/`sp-projectile`）及历史下划线别名（`walk_up`/`walk_down`/`move_up_left` 等）；
   - 修复 `ademoDraw()` 镜像逻辑：当角色逻辑朝向 `e.facing === -1` 且当前解析到的动作**不是原生左向动作**（不在 `leftNativeAnimations` 且不以 `-left`/`_left` 结尾）时，围绕实体中心轴执行 `ctx.scale(-1, 1)` 自动水平镜像；原生左向动作（如 `running-left`）绝不二次翻转！
4. **完整实现 7+1 形态物理、朝向锁与交互行为**：
   - **`scroller / Platformer`（平台跳跃）**：
     - 保留重力、矩形碰撞体、左右慢走/走/跑、跳跃（`↑`/`Space`/`W`）、空中快落（`↓`/`S`）；
     - **新增地面下蹲**：落地按住 `↓`/`S` 进入 `crouch` 状态（碰撞箱高度缩小约 35% 并保持脚底贴地，松开时若头顶无碰撞体阻挡则起身；下蹲状态下支持按左右键慢速 `crouch-walk`）；
     - **新增攻击 / 冲刺 / 防御演示**：`J` / `Z` / 左键触发 `attack`（`atk-hp` 或 `crouch-shoot`）；`K`（或双击左/右方向）触发短程高速 `dash` 冲刺（带冷却，复现银河城/动作闪避）；按住 `L` 触发防御演示（站立播 `block-high`、下蹲播 `block-low`）。
   - **`scroller / RunAndGun`（魂斗罗式横版射击）**：
     - 在 `Platformer`（跑/跳/下蹲/蹲走）基础上增加 **8 向瞄准系统**（方向键组合决定瞄准向量：右/左/上/斜上/斜下/蹲平射，对应触发 `aim-right`/`aim-up`/`aim-diag-up`/`aim-diag-down`/`crouch-shoot`）；
     - 按 `J` / `Z` / `Space` / 左键（支持按住节流连射）沿当前瞄准向量发射轻量程序化**玫瑰魔法弹**（读取 `locomotion.projectileStyle`，碰墙或碰撞体时生成轻量消散花瓣火花）。
   - **`scroller / BeatEmUp`（2.5D 横版清版）**：
     - 2.5D `(x, z, y)` 物理：方向键/WASD 控制 X 左右与 Z 上下纵深（限定可行走地面带），`Space` 控制 Y 轴垂直跳跃（带重力落回当前 Z 平面）；
     - **核心朝向锁（`lock-lr-on-z`）**：只有水平移动 `|vx| > 1` 时更新 `facing`（`+1/-1`）；纯上下移动（`vz != 0, vx == 0`）**严格锁定当前左右朝向不翻身**；
     - 在脚底 `(x, z)` 处绘制高度感知椭圆阴影，按 `J` / `Z` / 左键触发近战攻击，`K` 触发前冲 `dash`，按住 `L` 触发 `block-high` 防御。
   - **`scroller / SideSTG`（横版射击）**：
     - 无重力 `(x, y)` 全向自由移动（碰撞体作为障碍阻挡）；
     - **核心朝向锁（`lock-right`）**：无论向左后退还是上下移动，**角色朝向恒锁定为朝右（`facing = +1`），永不转身**；
     - 上移播 `stg-side-up`、下移播 `stg-side-down`、平飞/静止播 `stg-side-idle`；
     - 按 `J` / `Z` / `Space` / 左键连发向右玫瑰魔法弹幕（可选简易 3 路扇形或单发连射）。
   - **`topdown / ARPG`（Zelda 式八方向俯视动作）**：
     - 无重力 8 方向 `WASD`/方向键自由移动（对角线速度归一化）、右键点击 2D 寻路；
     - **核心朝向策略（`8dir` + 停步保持末朝向）**：朝向完全由移动方向向量决定（不受鼠标悬停强制覆盖），支持 8 方向动画 + 左侧自动水平镜像（如 `walk-up-right` 镜像为左上、`walk-down-right` 镜像为左下）；**停步时保持最后朝向不瞬转正面**——若包内存在对应 `idle-up` / `idle-down` / `idle-right` 则播放之，否则定格在最后移动方向动画的第 0 帧（无需额外生图）；
     - `J` / `Z` / `Space` / 左键按当前面向触发对应方向攻击（朝上 `atk-up`、朝下 `atk-down`、左右/斜向 `atk-hp`+镜像）；`K` 触发沿当前 8 向的短程 `dash` 冲刺闪避；按住 `L` 触发 `block-high` 防御。
   - **`topdown / VertSTG`（竖版射击）**：
     - 无重力 `(x, y)` 全向自由移动；
     - **核心朝向锁（`lock-up`）**：无论上下左右移动，**角色恒保持背朝上姿态，永不转身向下或侧向**；
     - 左移播 `stg-vert-left`、右移播 `stg-vert-right`、前进/后退/静止播 `stg-vert-idle`；
     - 按 `J` / `Z` / `Space` / 左键连发向上玫瑰魔法弹幕。
   - **`topdown / Survivor`（幸存者）**：
     - 保留 8 向移动 + 鼠标悬停实时决定左右瞄准 `facing`（现已真正驱动水平镜像翻转）+ 朝向鼠标方向发射玫瑰魔法弹。
   - **`isometric / Tactic`（等距战棋网格演示）**：
     - 替换原先 `"coming soon"` 空白占位：渲染等距菱形网格地板（如 `10×10` 居中自适应舞台，支持拖动添加的碰撞体映射为不可通行障碍格）；
     - 左键/右键点击任意可通行菱形格执行 **BFS/A* 网格寻路**（支持 4/8 向步进）并高亮路径格与目标格，角色沿等距坐标平滑移动并按行进方向切换 8 向动作与镜像，**到达终点停步时同样保持最后朝向（优先 `idle-*`，否则定格末向第 0 帧）**；也支持方向键逐格移动。
5. **HUD 调试读数、工具栏、i18n 与测试缝升级**：
   - 画布左上角 HUD 实时显示：`mode`、`policy`、`state`（含 `[mirror]` 标记与 `[fallback]` 标记）、`event`、`facing`、`crouch/ground`、`aim`、`projectiles` 等关键诊断信息，一眼验明每种形态行为；
   - 更新 `web/static/i18n.js` 新增全部 `demoSub*` 与分形态操作提示 `demoHint*`（`en` + `zh` 完整配对）；
   - 更新 `web/static/shortcut-hints.js` 与 `window.__ademo` 测试缝（暴露 `projectiles`、`crouching`、`facingPolicy`、`isoGrid`、`isMirroring`、`shoot()`、`moveToIsoCell()` 等纯函数/状态接口）；
   - 全面扩充 `web/assistant-demo.test.js`，为全部 **8 种形态**编写可无头运行的 VM 单元测试！

### Out of Scope（本阶段严禁越界）
- **不要**修改 `internal/pet/`、`internal/api/pet/`、`web/static/pet/builtin/` 或任何 Go 后端代码。
- **不要**修改 `PetFighter` / `PetBeatEmUp` / `Fighter Lab`。
- **不要**编写 `docs/pet-creation-guide/index.html` 或 `.github/workflows/pages.yml`（留待 Phase 5）。

---

## 2. 关键防坑设计细节

1. **防键位冲突**：
   - 横版形态（`Platformer` / `RunAndGun`）同样兼容 `WASD` 与方向键，方便单手移动 + `J`/`K`/`Space` 操作；
   - 保持 `ademoIsFormTarget(e)`、`topOpenModal()` 与 `ademoPaused`（切到 Games 运行游戏时冻结测试台）全部守卫不退化；
   - `Escape` 仍优先退出画碰撞体模式或全屏，绝不误触全局快捷键。
2. **多图集不同尺寸切帧零抖动**：
   - 角色实体基准渲染高度由默认 `idle` 帧高 × `ademoPersist.scale` 确定；当临时切换到宽格 `256×256` 动作（如 `atk-hp`）时，按相同世界像素比例绘制并以**脚底中心 `(e.x + e.w/2, e.y + e.h)`** 锚定，防止角色突然缩水或悬空。
3. **弹幕粒子与内存控制**：
   - 程序化玫瑰魔法弹与消散火花使用上限池（如最多 48 发在途弹幕、64 个火花），越界或撞碰撞体立即回收，`ademoSetType` 与 `cleanupAssistantDemo` 时必须清空池子，零内存泄漏。
4. **Isometric 坐标换算与碰撞映射**：
   - 标准 2:1 等距投影：
     `screenX = originX + (col - row) * (tileW / 2)`
     `screenY = originY + (col + row) * (tileH / 2)`
   - 点击屏幕反推 `(col, row)` 并做越界与障碍校验，无路径时优雅保持原地不死循环。

---

## 3. 必须编写的测试与验证命令

### 3.1 `web/assistant-demo.test.js` 必须新增覆盖的断言矩阵
1. **命名与镜像**：验证连字符 `walk-up` / `walk-up-right` / `stg-side-idle` 与旧下划线 `walk_up` 均正确匹配；验证 `facing = -1` 时右向动作触发镜像，而 `running-left` 不二次镜像。
2. **`Platformer` 下蹲**：落地按 `down` 进入 `crouch` 且碰撞箱变矮、脚底 Y 不变；空中按 `down` 仍为加速下落而非下蹲；松开 `down` 恢复站立。
3. **`RunAndGun` 8 向瞄准与弹幕**：验证水平/正上/斜上/斜下/蹲射 5 类瞄准事件与发射弹道速度向量方向正确；验证弹幕撞碰撞体消失。
4. **`BeatEmUp` 朝向锁**：验证按右 `facing=+1` 后仅按上/下移动 `z` 变化且 `facing` 严格保持 `+1`；按左 `facing=-1` 后仅按上/下移动 `facing` 严格保持 `-1`；跳跃期间 Y 高度离地后落回 `z` 平面。
5. **`SideSTG` 恒锁右**：验证按左后退移动时 `x` 减小但 `facing` 恒为 `+1` 且永不镜像；上移触发 `stg-side-up`、下移触发 `stg-side-down`；弹幕恒向右飞。
6. **`ARPG` 8 方向与停步朝向保持**：验证 8 个方向移动均正确归一化速度并派发对应方向动作，移动不受鼠标悬停覆盖；验证向上（背影）移动后松键停步时不会瞬转回正面 `idle`（优先 `idle-up` 否则定格 `walk-up` 第 0 帧）。
7. **`VertSTG` 恒锁上**：验证左右移动时触发 `stg-vert-left`/`stg-vert-right`，前后/静止触发 `stg-vert-idle`，弹幕恒向上飞。
8. **`Survivor` 鼠标瞄准**：验证鼠标在实体左侧时触发水平镜像且发射方向指向鼠标。
9. **`Isometric / Tactic` 网格寻路**：验证等距坐标正反换算误差 `< 1px`，点击可达格能沿 BFS/A* 路径逐步走到目标格且停步保持末朝向，点击不可达障碍格安全忽略。
10. **冲刺（`dash`）与防御（`block`）演示**：验证 `Platformer` / `BeatEmUp` / `ARPG` 中触发 `dash` 会施加短程爆发速度并派发 `dash` 事件，按住防御键时站姿派发 `block-high`、蹲姿派发 `block-low`。

### 3.2 必须全部通过的验证命令
```powershell
node web/assistant-demo.test.js
node web/shortcut-hints.test.js
node web/desktop-pet.test.js
node web/demo-games.test.js
node web/pet-kit-core.test.js
node web/pet-kit-portable.test.js
node web/tools/i18n-lint.mjs
go build ./...
```

---

## 4. 强制文档同步与交接自检表

- 更新 `docs/assistant-architecture.md` §7（补充 7+1 全形态矩阵、`locomotion` 消费、自动镜像与等距 Tactic 说明）并追加流水到 `docs/changelog/assistant-architecture.md`。
- 更新 `PROJECT_MAP.md`（替换“最后核对”行，更新 `assistant-demo.js` 摘要）并追加流水到 `docs/changelog/PROJECT_MAP.md`。
- 更新 `docs/pet-demo-2d-plan/README.md`：Phase 4 实施状态标为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] 7+1 全部 8 种形态均可通过两级下拉切换且实测行为准确。
  - [ ] `locomotion` 协议、多图集脚底对齐、连字符+下划线双向别名、自动水平镜像全部生效。
  - [ ] 玫瑰魔法弹幕与等距寻路无内存泄漏、切页清理干净。
  - [ ] 全部 JS 测试与 `i18n-lint` 100% PASS。
  - [ ] 未提前改动 Phase 5 网页或 GitHub Pages 工作流。
