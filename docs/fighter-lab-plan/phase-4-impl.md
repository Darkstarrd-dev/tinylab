# Phase 4（M4）详细实施文档：画布直拖判定框、内存调参导出、快捷键体系与终审封板

> **阶段定位**：在 Phase 3 的 `Fighter Lab` 主工作台之上补齐「内存可视化编辑与导出闭环」——支持直接在画布上用鼠标拖拽位置、用 8 方向手柄缩放 `hitbox` / `hurtbox` / `pushbox`（严格支持左右朝向镜像与动态镜头缩放），与右侧 `调参导出` 面板数值双向同步；标记脏字段并支持分粒度一键还原；提供三粒度 JSON 导出（单招 / `combat` / 完整 `pet.json` 复制与下载，绝不改写磁盘）；完善快捷键提示体系，并完成全系统回归验收与文档封板。
>
> **前置条件**：**Phase 1–3 独立审核均已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. `[NEW] web/static/demo-fighter-lab-editor.js`（双环境可测核心模块：导出 `window.FighterLabEditor` 及 `module.exports`）：
   - 屏幕像素坐标 ↔ PetKit 局部判定框坐标（脚底居中、朝右、`y` 向上为负）双向换算，完整处理 `facing = +1 / -1`、动态镜头 `zoom` 与 `centerX`；
   - 8 方向缩放手柄（`nw/n/ne/e/se/s/sw/w`）+ 框体平移命中测试、最小尺寸夹紧（`w >= 8, h >= 8`）、整数取整；
   - 脏字段对比引擎与三档还原（单招 / `combat` / 全部）；
   - 三粒度 JSON 导出构建器（单招 JSON、`combat` JSON、保留所有未改字段的完整 `pet.json`）。
2. `[MODIFY] web/static/demo-fighter-lab.js` & `web/static/style-fighter-lab.css`：
   - 接入画布指针交互（`pointerdown`/`pointermove`/`pointerup` + `setPointerCapture` + 动态缩放鼠标指针 + 实时坐标浮标），编辑结果立即调用 `match.updateProfile('p1', nextProfile)`（镜像 Dummy 同步热更新）；
   - 激活第 5 个右侧标签页 **`调参导出（Tune & Export）`**：覆盖 `combat` 判定框、当前选中技能的 `frameData` / `hit` / `hitbox` / `projectile` 数值表单、脏字段高亮标记、三档还原按钮与三粒度复制/下载按钮。
3. **快捷键提示与全链路接线**：
   - `web/static/shortcut-hints.js` 与 `web/shortcut-hints.test.js` 接入 `fighterLab` 页面上下文（`shCtxFighterLab`）及核心快捷键提示（`Space` 暂停/继续、`.` 单步 `+1f`、`R` 重置站位、`Esc` 退出全屏/弹窗）；
   - `web/static/index.html`、`web/static/index-nopg.html`、`internal/feature/feature.go`、`web/static/i18n.js`、`web/tools/i18n-lint.mjs` 登记 `demo-fighter-lab-editor.js` 及新增 i18n 词条。
4. **测试与最终封板**：
   - `[NEW] web/fighter-lab-editor.test.js` 全面验证坐标双向换算（双朝向 × 多缩放）、8 手柄缩放、脏 Diff、三档还原与三粒度 JSON 导出；
   - 扩展 `web/fighter-lab.test.js` 与 `web/shortcut-hints.test.js`；
   - 全量 Go / JS / `pet-kit-portable` / `i18n-lint` 回归与架构文档终态封板。

### Out of Scope（本阶段严禁越界）
- **严禁**添加任何向磁盘写回 `pet.json` 的后端 API（严格守住“仅内存编辑 + 复制/下载 JSON 片段”边界）。
- **严禁**在 `web/static/pet-kit/` 内引入任何宿主依赖。

---

## 2. 任务 1：`web/static/demo-fighter-lab-editor.js`（纯数学与编辑状态引擎）

### 2.1 坐标双向换算（严格匹配 `pet-kit/combat-core.js::worldBoxFromLocal`）
回看 `pet-kit` 既有约定（`pet-authoring-skill.js:106` & `combat-core.js`）：
- 局部框 `{ x, y, w, h }` 以角色脚底 `(fighter.x, fighter.y)` 为原点；
- **朝右（`facing = +1`）时**：世界左右边界为 `[fx + x, fx + x + w]`；
- **朝左（`facing = -1`）时**：水平镜像，世界左右边界为 `[fx - (x + w), fx - x]`；
- **垂直方向（Y 向上为负）**：`y` 为局部顶边相对脚底的负偏移（如 `y = -144, h = 144` 表示脚底向上 144px 至脚底 0px），世界上下边界为 `top = fy - y`（即 `fy + (-y)`），`bottom = fy - (y + h)`；
- `pushbox` 结构为 `{ w, h }`（水平对称居中，等价于局部 `{ x: -w/2, y: -h, w, h }`）。

模块必须实现并导出：
1. `localBoxToScreenRect(localBox, fighter, toScreenFn)` → `{ left, top, right, bottom, width, height }`
2. `screenRectToLocalBox(screenRect, fighter, toScreenFn, opts)` → `{ x, y, w, h }`（或 `pushbox` 模式下 `{ w, h }`）：
   - 先通过 `toScreenFn(0, 0)` 与 `toScreenFn(100, 100)` 反推当前 `originX, originY, zoom`（保证与任意镜头平移/震动/缩放 100% 严格互逆！）；
   - 精确还原 `facing = +1` 与 `facing = -1` 下的局部 `x, y, w, h`；
   - 强制夹紧 `w = Math.max(8, Math.round(w))`、`h = Math.max(8, Math.round(h))`、`x = Math.round(x)`、`y = Math.round(y)`。
3. `getBoxHandles(screenRect)`：返回 8 个缩放手柄坐标 `{ id: 'nw'|'n'|'ne'|'e'|'se'|'s'|'sw'|'w', x, y, cursor }`。
4. `hitTestBox(mx, my, screenRect, handleRadius = 7)`：优先命中 8 个手柄，其次命中框体内部返回 `'move'`，否则返回 `null`。
5. `applyScreenDrag(initialRect, mode, dx, dy, minScreenSize = 8)`：根据拖拽模式（`'move'` 或 8 手柄之一）计算新屏幕矩形（拖拽某边越过对边时自动夹紧保底尺寸，绝不产生负宽负高或 NaN）。

### 2.2 不可变基准、脏状态追踪与三粒度重置
实现 `createEditSession(baseManifest, baseProfile)`：
- 深拷贝保存不可变 `baselineManifest` 与 `baselineProfile`；
- 维护内存补丁态 `edits = { combat: null, skillsById: {} }`；
- 关键方法：
  - `getEffectiveProfile()`：经 `PetKit.Runtime.applyProfileEdits(baselineProfile, edits)` 产出最新有效 `CharacterProfile`；
  - `setCombatBox(kind, boxVal)`：`kind ∈ 'pushbox' | 'hurtboxStand' | 'hurtboxCrouch' | 'hurtboxAir'`；
  - `setCombatField(field, val)`：如 `zDepthDefault`；
  - `setSkillField(skillId, path, val)`：支持点路径更新，如 `'frameData.startup'`、`'frameData.active'`、`'frameData.recovery'`、`'frameData.invulnFrames'`、`'frameData.armorFrames'`、`'hit.hitbox'`、`'hit.damage'`、`'hit.chipDamage'`、`'hit.hitstun'`、`'hit.blockstun'`、`'hit.hitstop'`、`'hit.level'`、`'hit.knockdown'`、`'hit.knockback.vx'`、`'hit.knockback.vy'`、`'hit.zDepth'`、`'projectile.speed'`、`'projectile.radius'`、`'projectile.spawnOffset.x'`、`'projectile.spawnOffset.y'`、`'projectile.ttlFrames'`、`'projectile.hits'`；
  - `getDirtySummary()`：精准对比当前值与基准值，返回 `{ hasChanges, combatDirty, dirtyCombatFields[], dirtySkillIds[], dirtySkillFields: { [skillId]: string[] } }`；
  - `resetSkill(skillId)`、`resetCombat()`、`resetAll()`：分粒度无残留还原（还原后对应脏标记立即归零！）。

### 2.3 三粒度 JSON 导出构建器
1. **`buildSkillExportJSON(session, skillId)`**：
   - 返回当前选中技能的规范格式化 JSON 字符串（`JSON.stringify(skillObj, null, 2)`），可直接粘贴替换 `pet.json` 的 `skills[]` 对应条目。
2. **`buildCombatExportJSON(session)`**：
   - 返回完整 `combat` 对象格式化 JSON（含 `archetype`、`buttonLayout`、`pushbox`、`hurtboxStand`、`hurtboxCrouch`、`hurtboxAir`、`zDepthDefault`、`aiStyle`）。
3. **`buildFullManifestJSON(session)`**：
   - 以 `baselineManifest` 为底板深拷贝，保留其中全部未触碰字段（`schemaVersion`、`id`、`displayName`、`description`、`spritesheetPath`、`frame`、`fps`、`defaultAnimation`、`sheets`、`animations`、`triggers`、`persona`、`stats`、`puzzle`、`rpg`）；
   - 将修改后的 `combat` 与 `skills` 干净写回副本（若原始包没有 `schemaVersion` 且写入了自定义 `combat`/`skills`，自动补全 `schemaVersion: 3`）；
   - 返回合法格式化 JSON 字符串，供「一键复制」或「下载 `<id>-pet.json`」。

---

## 3. 任务 2：`Fighter Lab` 画布直拖与 `调参导出` 面板集成

### 3.1 `[MODIFY] web/static/demo-fighter-lab.js` & `style-fighter-lab.css`
1. **画布直接拖拽/缩放交互**：
   - 在舞台工具条增加 **编辑目标选择**（`无编辑 / 当前技能 Hitbox / 站姿 Hurtbox / 蹲姿 Hurtbox / 空中 Hurtbox / Pushbox`），同时在选中技能并开启 Hitbox 时自动快捷选中该技能 Hitbox（且在非编辑拖拽时点击舞台上的框体也可直接选中对应编辑目标）；
   - 渲染时将当前编辑目标通过 `selectedBox: { slot: 'p1', kind }` 传给 `Render2D.drawDebugBoxes` 以高亮加粗并绘制 8 个缩放手柄；
   - **重要体验细节**：当编辑 `Selected Skill Hitbox` 且当前 P1 处于 `idle` 或非 Active 帧（通常 hitbox 只在 active 帧存在）时，允许开启「**常驻预览选中技能 Hitbox**」幽灵红框（虚线半透明叠加在当前 P1 位置上），让作者在静止或暂停态也能随时拖拽调整任何招式的 Hitbox，而不必先手动卡帧到 Active 帧！
   - 绑定 `canvas` 的 `pointerdown` / `pointermove` / `pointerup` / `pointercancel`：
     - `pointerdown` 命中手柄或框体时启用 `canvas.setPointerCapture(e.pointerId)`；
     - `pointermove` 实时更新编辑会话并调用 `match.updateProfile('p1', nextProfile)`（若 Dummy 设为镜像同包，同步 `match.updateProfile('p2', nextProfile)`），并在鼠标旁渲染实时局部坐标提示（如 `x: 28, y: -120, w: 94, h: 48`），同时刷新右侧数值表单（跳过当前聚焦输入框避免光标跳动）；
     - `pointerup` / `pointercancel` 释放捕获并恢复鼠标样式；`cleanupFighterLab()` 解绑全部指针事件。
2. **激活右侧 Tab 5：`调参导出（Tune & Export）`**：
   - 顶部状态条：显示已修改项计数徽标（如 `3 处修改`），并提供 `还原此招`、`还原 Combat`、`全部还原` 按钮；
   - **`Combat 判定框` 折叠区**：编辑 `pushbox (w, h)`、`hurtboxStand/Crouch/Air (x, y, w, h)`、`zDepthDefault`，每个改过的字段带有视觉高亮边框（`.is-dirty`）；点击某框标题可一键切为画布当前拖拽目标！
   - **`当前技能参数` 折叠区**：显示当前选中技能名 + 脏标，分块编辑：
     - `帧数据 (frameData)`：`startup`、`active`、`recovery`、`invulnFrames [s, e]`、`armorFrames [s, e]`（修改后下方帧态时间轴立即实时重绘！）；
     - `打击判定 (hit)`：`level` 下拉（`high/mid/low/throw`）、`damage`、`chipDamage`、`hitstun`、`blockstun`、`hitstop`、`knockback (vx, vy)`、`knockdown` 勾选、`zDepth`、`hitbox (x, y, w, h)`（若技能原为纯飞行道具无近战 hitbox，明确标注并显示下方飞行道具区）；
     - `飞行道具 (projectile)`（仅该技能含 `projectile` 时显示）：`speed`、`radius`、`spawnOffset (x, y)`、`ttlFrames`、`hits`、`style`、`color`。
   - **底部固定导出栏（三粒度）**：
     - `复制当前技能 JSON`（写入剪贴板 + Toast 提示）
     - `复制 Combat JSON`（写入剪贴板 + Toast 提示）
     - `复制完整 pet.json` & `下载 pet.json`（通过临时 Blob `<a download="<id>-pet.json">` 触发浏览器下载后立即 `revokeObjectURL`，**绝不触发任何后端写入请求**）。
3. **切换 Pet 包与脏保护**：当存在未导出修改并切换 P1 Pet 包时，弹出项目统一的 `confirmModal` 提示「切换角色将丢弃当前内存中的临时调整，是否继续？」，防止误丢辛苦调好的参数。

---

## 4. 任务 3：快捷键提示、接线与终态文档封板

### 4.1 `[MODIFY]` 快捷键提示与接线
1. `web/static/index.html` & `web/static/index-nopg.html`：在 `demo-fighter-lab-pack.js` 与 `demo-fighter-lab.js` 之间引入 `<script src="/demo-fighter-lab-editor.js"></script>`。
2. `internal/feature/feature.go`：`Core.StaticFiles` 补充 `"demo-fighter-lab-editor.js"`。
3. `web/static/shortcut-hints.js`：
   - `pageTitleMap` 增加 `fighterLab: 'shCtxFighterLab'`；
   - `collectContext()` 增加 `fighterLab: { active: page === 'fighterLab', fullscreen: ... }`；
   - 在 `demo-fighter-lab.js` 末尾注册 `ShortcutHints.register([...])`（`Space` 暂停/继续、`.` 单步 `+1f`、`R` 重置站位、`Esc` 退出全屏/弹窗）。
4. `web/static/i18n.js` & `web/tools/i18n-lint.mjs`：补齐 `shCtxFighterLab`、快捷键动作名与全部 `flabEdit*` / `flabExport*` 中英文配对键；将 `'demo-fighter-lab-editor.js'` 加入 `i18n-lint.mjs`。

---

## 5. 必须编写的测试与验证命令

### 5.1 `[NEW]` `web/fighter-lab-editor.test.js`（纯 Node 确定性数学与导出测试）
必须覆盖全部核心边界：
1. **双朝向 × 多镜头缩放往返精度**：在 `facing = +1` 与 `facing = -1`、以及 `zoom ∈ {0.75, 1.0, 1.35}` 与不同 `centerX` 组合下，验证 `screenRectToLocalBox(localBoxToScreenRect(box, f, toScreen), f, toScreen)` 与原 `box` 误差严格 `<= 1px`（整数取整一致）；
2. **8 手柄缩放与体拖动**：逐一测试 `nw/n/ne/e/se/s/sw/w` 与 `move` 拖拽方向；测试极端反向猛拖时宽高被正确夹紧至 `>= 8` 且不出现负值或 `NaN`；
3. **脏 Diff 与三档还原**：
   - 修改 `hurtboxStand.w` 与 `shoto-lp.hit.hitbox.x` 后，`getDirtySummary()` 精确报出 `combatDirty: true` 与 `dirtySkillIds: ['shoto-lp']`；
   - `resetSkill('shoto-lp')` 后技能脏清零但 `combatDirty` 仍为 `true`；
   - `resetCombat()` 后 `hasChanges === false`；
   - `resetAll()` 后所有值回归 `baselineProfile`，且原 `baselineProfile` / `baselineManifest` 全程未被原地篡改；
4. **三粒度 JSON 导出合法性与保真度**：
   - `buildSkillExportJSON`、`buildCombatExportJSON`、`buildFullManifestJSON` 均产出合法 JSON；
   - `buildFullManifestJSON` 完整保留原始 manifest 中未修改的 `sheets`、`animations`、`triggers`、`persona`、`stats`、`puzzle`、`rpg`，并准确写入修改后的 `combat` 与 `skills`。

### 5.2 `[MODIFY]` `web/fighter-lab.test.js` 与 `web/shortcut-hints.test.js`
- `web/fighter-lab.test.js`：补充 `demo-fighter-lab-editor.js` 双 HTML 引入顺序、`feature.go` 清单、三粒度导出与编辑会话集成断言；
- `web/shortcut-hints.test.js`：补充加载 `demo-fighter-lab.js` 及 `fighterLab` 页面上下文快捷键解析断言。

### 5.3 必须全部通过的终审前验证命令
```powershell
# 1. 复核全仓零 Phaser 残留与 pet-kit 零耦合
git grep -ni "phaser" -- ':!docs/archive/*' ':!docs/changelog/*' ':!docs/pet-kit-plan/*' ':!docs/fighter-lab-plan/*' ':!ref/*'
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/

# 2. Go 全变体编译与测试
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/api/games/... ./internal/api/editor/... ./internal/api/pet/... ./internal/pet/... ./internal/feature/... ./internal/harness/...

# 3. 全部 JS 测试与 i18n 校验
node web/fighter-lab-editor.test.js
node web/fighter-lab-pack.test.js
node web/fighter-lab.test.js
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-portable.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/assistant-demo.test.js
node web/shortcut-hints.test.js
node web/desktop-pet.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
node web/tools/i18n-lint.mjs
```

---

## 6. 强制文档终态封板与交接自检表

- 更新 `PROJECT_MAP.md`：替换顶部单行“最后核对”；更新 §18.2、`§19`（标记 `docs/fighter-lab-plan/`）、`§23`（待终审通过后移入正文）、`§24` 速查表；追加流水到 `docs/changelog/PROJECT_MAP.md`。
- 更新 `docs/gamedemo-progress.md`：完整反映去 Phaser 后的架构、双 Demo 多图集、`GameMaker` / `Map Editor` 与 `Fighter Lab` 全部能力、锚点与维护清单；追加流水到 `docs/changelog/gamedemo-progress.md`。
- 更新 `docs/fighter-lab-plan/README.md` Phase 4 状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] 画布直拖与 8 手柄缩放在 `facing = +1` 与 `facing = -1` 下坐标方向完全自然无反转 bug。
  - [ ] 数值编辑与画布拖拽实时双向同步，修改后立即影响与 Dummy 的实战判定。
  - [ ] 三档还原与三粒度 JSON 导出全部准确且绝不改写磁盘文件。
  - [ ] 全仓零 Phaser 残留、`pet-kit` 零宿主耦合、全部 Go/JS 测试与 `i18n-lint` 100% 绿灯。
