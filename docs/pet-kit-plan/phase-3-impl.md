# Phase 3（M1-C）详细实施文档：窗内多 Pet 碰撞舞台 + 高自治社交记忆循环 + Settings 多实例 UI

> **阶段定位**：完成整个 **M1（多 Pet 桌面智能体生态）** 的最终闭环。落地 `pet-kit/ai-brain.js` 社交与记忆轨；将 [`web/static/pet/pet-overlay.js`](../../web/static/pet/pet-overlay.js) 重构为窗内多 Pet 统一物理碰撞舞台（地平线 / 全视口 2D 切换 + 每宠独立小 Canvas & HTML 气泡）；打通默认关闭的高自治 LLM 社交循环与精简记忆定期归纳压缩；将 [`web/static/settings/settings_pet.js`](../../web/static/settings/settings_pet.js) 升级为多实例、性格/能力与记忆重置管理中心。
>
> **前置条件**：**Phase 1 与 Phase 2 独立审核均已 `PASS`**（核查 [`README.md`](README.md) 进度表）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. 在 `web/static/pet-kit/ai-brain.js` 中实现**零依赖社交行为状态机、精简记忆归并器与高自治社交调度器**（并通过 `pet-kit/index.js`、双 HTML、`internal/feature/feature.go` 注册）。
2. 重构 `web/static/pet/pet-overlay.js` 与 `web/static/style.css` 为**窗内多 Pet 统一碰撞舞台**（单一 rAF 物理循环 + 每 Pet 轻量小 `<canvas>` + HTML 气泡/名牌层 + 双活动空间模式 + 独立右键菜单与双击开各自 Dialogue）。
3. 落地 TinyLab 侧社交 LLM 与记忆持久化适配器（支持手动触发与默认关闭的自治社交循环、关系演化、超阈值异步压缩归纳，并确保打开 Pet Dialogue 时后端自动注入最新记忆摘要）。
4. 升级 `web/static/settings/settings_pet.js` 与 `web/static/i18n.js`：支持多实例增删改、单实例性格/模型/联网/Harness 权限/战斗原型配置、记忆查看与重置、全局活动模式与自治社交开关配置，同时严格维持抗 SSE 重绘草稿保护。

### Out of Scope（本阶段严禁越界）
- **不要编写** `input-core.js`、`combat-core.js`、手柄输入或格斗/横版闯关 Demo 插件（留待 Phase 4–5）。
- **不要改动** `web/static/demo-games.js`（留待 Phase 4）。

---

## 2. 任务 1：解耦模块 `web/static/pet-kit/ai-brain.js`（社交与记忆轨）

> **解耦铁律**：本文件严禁出现 TinyLab URL 或全局变量；所有 LLM 请求与记忆存储均通过传入的 `llmAdapter` 与 `memoryStoreAdapter` 接口完成，必须能在 Node/Bun 无头环境中 100% 单元测试。

### 2.1 `[NEW]` `web/static/pet-kit/ai-brain.js`（导出 `PetKit.AiBrain`）

1. **本地零 Token 自主行为控制器 `createSocialBehavior(opts)`**：
   - 为每只 Pet 实例维护轻量行为态：`idle` | `wander` | `approach` | `greet` | `talking` | `dragging` | `assistant_busy`。
   - 步进 `step(dtSec, world, profiles, runtimeStates)`：
     - 当某只 Pet 正在执行 Assistant Run（`running`/`waiting`）或被用户拖拽（`pinned`）时，暂停自主游走；
     - 空闲期按 `traits.liveliness` 决定漫步频率与步速，在 `ground` 模式下左右巡逻、在 `free2d` 模式下全视口平面随机目标漫游；
     - 检测到邻近 Pet 进入社交视野半径时，按 `traits.sociability` 与双方现有 `affinity` 决定靠近打招呼（播放 `waving`/`social.happy`）或保持距离；
     - 两只空闲 Pet 近距相遇且满足单对冷却时，发出 `onEncounter(actorA, actorB)` 事件。
2. **精简记忆与关系归并器 `createMemoryManager(storeAdapter, llmAdapter, opts)`**：
   - `storeAdapter` 契约：`{ load(id), save(id, doc), reset(id) }`。
   - `llmAdapter` 契约：`{ complete({ model, messages, maxTokens }) -> Promise<string> }`（可选）。
   - 核心方法：
     - `get(instanceId)`（带内存缓存 + `invalidate(instanceId)`）；
     - `applyInteraction(selfId, { peerId, peerName, summary, relationDelta, model, compactAt })`：
       - 更新 `relations[peerId]`：`affinity = clamp(affinity + delta, -100, 100)`、`interactions++`、自动映射关系标签（`>= 60` 挚友 / `>= 20` 好友 / `-19..19` 熟人 / `-59..-20` 损友 / `<= -60` 劲敌）；
       - 截断 `summary`（≤ 180 字符）压入 `recentMemories`；
       - 持久化前校验总 JSON 大小 ≤ 16 KiB；
       - 当 `recentMemories.length >= compactAt`（默认 12）时触发异步非阻塞 `compact(instanceId, model)`（按实例防并发锁）：
         - 调用 `llmAdapter.complete` 将旧回忆与原有 `longTermNotes` 合并归纳为 `<= 5` 条极精简要点（每条 ≤ 80 字），保留最新 3 条 `recentMemories`，更新 `lastCompactedAt` 并原子落盘；
         - 若无可用模型或 LLM 调用失败，优雅降级为规则去重 + FIFO 保留最近条目，**永不阻塞主流程且绝不膨胀超 16 KiB**。
     - `reset(instanceId)`：调用 `storeAdapter.reset(instanceId)` 并清缓存。
3. **高自治社交调度器 `createSocialOrchestrator(opts)`**：
   - 依赖注入：`getConfig()`、`getActivePets()`、`isVisible()`、`memoryManager`、`llmAdapter`、`onBubble(instanceId, { text, emotion, peerId, durationMs })`、`onDialogueStateChange(pairIds, active)`。
   - **严格防烧 Token 护栏**：
     1. 自治定时检查前**必检 5 条件**：`cfg.autonomousEnabled === true`、`isVisible() === true`、无正在进行的社交对话（全局单互斥锁 `inFlight`）、距上次自治对话已满 `cfg.cooldownSec`（≥ 30s）、未超每小时上限（默认 `maxSessionsPerHour = 20`）。
     2. 仅从**已配置非空 `model`、已启用、未运行 Assistant 任务、未被拖拽**的 Pet 中挑选配对（优先近距相遇对，其次按 `sociability` 加权配对）。
     3. 单次互动 `runConversation(petA, petB, { maxTurns, manual })`：
        - 手动触发（`manual: true`）跳过 `autonomousEnabled` 与冷却检查，但仍受 `inFlight` 锁与“双方均已配置 `model`”校验（未配模型时返回友好提示错误供 UI toast）；
        - A 与 B 交替各自以自身 `model` + `personaPrompt` + 双方当前关系值/最近回忆生成简短口语气泡（单句硬截断 ≤ 100 字，Prompt 明确要求 1~2 句自然短回复，带可选情绪标签 `[happy|angry|shy|talk]`）；
        - 共进行 `clamp(maxTurns, 2, 6)` 轮（默认 3 句，每句停留展示 `3.5s` 气泡）；
        - 结束后用极轻量一次总结调用（或最后一句附带结构化 JSON 尾块，失败优雅降级）提取 `{ summary, deltaA, deltaB }`，调用 `memoryManager.applyInteraction` 同步更新双方关系数值与回忆。

### 2.2 `[MODIFY]` 接线注册
- `web/static/pet-kit/index.js`：挂出 `AiBrain`。
- `web/static/index.html`、`web/static/index-nopg.html`、`internal/feature/feature.go`：登记 `/pet-kit/ai-brain.js`（位于 `pet-kit/index.js` 之前）。

---

## 3. 任务 2：窗内多 Pet 统一物理碰撞舞台（`web/static/pet/pet-overlay.js`）

### 3.1 `[MODIFY]` `web/static/pet/pet-overlay.js` & `web/static/style.css`

1. **挂载结构与鼠标穿透红线**：
   - 根容器 `#tinylab-pet-stage`（`position: fixed; inset: 0; pointer-events: none; z-index: 45; overflow: hidden`）。
   - 每个启用的 `PetInstanceConfig` 拥有独立 DOM 节点 `.pet-actor-node[data-instance-id]`（`position: fixed; pointer-events: auto; user-select: none; touch-action: none`），内部包含：
     - `<canvas class="pet-actor-canvas">`（按 `size * dpr` 渲染，由 `PetKit.Render2D.drawPetFrame` 逐帧绘制，**与 Demo 游戏 100% 同源帧时钟**，支持 `L1` 单图/SVG、`L2` `.codex-pet` 单/多图集与 `L3` 无清单精灵图）；
     - `.pet-actor-name`（悬停或对话中显示的轻量半透明昵称小徽标）；
     - `.pet-actor-bubble`（HTML 对话气泡，支持中文自动换行、点击气泡直接打开该 Pet 的悬浮 Dialogue 窗，空白区绝不阻挡底层网页交互）。
2. **统一 60fps 主循环与防穿透碰撞**：
   - 单一 `requestAnimationFrame`（仅当 `enabled && visible && activeInstances.length > 0 && !document.hidden` 时运行；隐藏或关闭后立即 `cancelAnimationFrame` 零 CPU 消耗）。
   - 步进顺序：`ActorWorld.step(dt)`（含实体间防穿透推挤分离与边界夹紧）→ `SocialBehavior.step(dt)` → 各实例 `SpriteClock.step(dtMs)` → 各实例小 `<canvas>` 重绘。
   - **拖拽与碰撞联动**：
     - 指针拖拽某只 Pet 时，将该实体设 `pinned = true` 并即时更新其在 `ActorWorld` 中的坐标；撞到其他 Pet 时，其他 Pet 立即按碰撞法线自然弹开/避让并播放短促惊跳/移动帧，**严禁互相重叠穿过**；
     - 拖拽结束后，解除 `pinned`（在 `ground` 模式下自动受重力平滑落回底部地平线），节流写回该实例位置（`localStorage` + 可选 `PATCH /api/pet/instances/{id}` 仅存坐标）。
   - **双活动空间模式**：
     - `stageMode === 'ground'`（默认）：地面位于视口底部安全线（`window.innerHeight - 8`），左右巡逻与水平 Pushbox 防穿透；
     - `stageMode === 'free2d'`：全视口（`y ∈ [HEADER_SAFE_TOP, innerHeight]`）2D 自由漫游与平面圆形防穿透。
3. **独立交互与右键菜单**：
   - 单击（230ms 防双击消抖）：若该实例处于 `review`/`failed` → `POST /api/pet/ack { instanceId }`，否则 `POST /api/pet/wake { instanceId }`；
   - 双击：调用 `window.PetChat.toggleForPet(instanceId)` 打开或聚焦该 Pet 的独立悬浮对话窗；
   - 右键菜单（针对当前被点击实例）：
     - 打开 / 关闭「`<昵称>`」对话窗
     - 让它和附近伙伴聊两句（当场上 ≥2 只宠物时显示，调用 `orchestrator.runConversation(..., { manual: true })`）
     - 切换活动模式（底部地平线 ⇄ 全视口 2D，`PATCH /api/pet/config { stageMode }`）
     - 挥手唤醒
     - 角色与桌面宠物设置（打开 Settings → Desktop Pet 并自动定位选中该实例）
     - 隐藏该宠物（`PATCH /api/pet/instances/{id} { enabled: false }`） / 隐藏全部宠物（`PATCH /api/pet/config { visible: false }`）。
4. **TinyLab 社交 LLM 适配器（放在 `pet-overlay.js` 或新文件 `web/static/pet/pet-social-host.js`，不属于 `pet-kit/`！）**：
   - `llmAdapter.complete` 调用 TinyLab 既有 `/v1/chat/completions`（`stream: false`, `max_tokens: 180`），带 `AbortController`（切隐藏/关闭宠物时自动中止在途请求，避免孤儿请求）。
   - `memoryStoreAdapter` 对接 Phase 1 的 `GET/PUT /api/pet/instances/{id}/memory` 与 `POST /api/pet/instances/{id}/memory/reset`。
   - 社交气泡触发后，同步刷新该实例记忆供后端 `PetProfileResolver` 在用户点开该 Pet Dialogue 时立即注入近期互动上下文。

---

## 4. 任务 3：Settings 多实例与记忆管理中心（`web/static/settings/settings_pet.js`）

### 4.1 `[MODIFY]` `web/static/settings/settings_pet.js` & `web/static/style.css` & `web/static/i18n.js`

严格保留原有双容器隔离 + 脏标记草稿防 SSE 覆盖机制（并将**实例表单草稿**同样纳入独立非 SSE 覆盖容器，避免打字写性格 Prompt 时被 SSE 状态推送冲掉输入！）：

1. **顶部全局控制区（`#pet-modal-global-bar`）**：
   - 启用桌面宠物（`enabled`）、临时可见（`visible`）；
   - 活动空间模式切换：`底部地平线巡逻 (ground)` / `全视口 2D 自由漫游 (free2d)`；
   - **高自治社交互动设置行**：总开关（默认关）+ 冷却秒数（30–3600，默认 120）+ 每轮句数（2–6，默认 3）+ 记忆自动压缩阈值（6–32，默认 12）。
2. **场上 Pet 实例管理区（`#pet-modal-instances-host`，防 SSE 重绘破坏表单！）**：
   - 左侧/顶部实例卡片条：列出所有 `Instances[]`（显示小头像、昵称、`Primary` 徽标、启停小开关、`+ 添加新 Pet 实例` 按钮、删除按钮 [至少留 1 只]）。
   - 选中某实例后的**单实例编辑表单**（带独立「保存实例设定」按钮，调用 `PATCH /api/pet/instances/{id}`）：
     - 昵称（`name`）、绑定外观（下拉或点击画廊切换 `petId`）、尺寸滑块（60–360px）；
     - 独立模型选择器（复用 `openPetModelPicker`，显示模型缺失告警徽标）；
     - 性格 Prompt 多行输入框（`personaPrompt`，附“从当前外观默认人设填入”快捷按钮，读取 `GET /api/pet/manifest/{petId}`）；
     - 4 项性格倾向滑块（活泼度 `liveliness` / 攻击性 `aggression` / 社交欲 `sociability` / 谨慎度 `caution`，`0.0..1.0`）；
     - 能力权限开关：
       - **允许联网搜索（AnySearch）**（`webSearchEnabled`）
       - **允许管理 TinyLab（Harness / Advanced Mode）**（`harnessEnabled`，带明确风险提示文案）
     - 默认格斗原型选择（`combatArchetype`：跟随外观默认 / 均衡波升 `shoto` / 高速连段 `rushdown` / 重击蓄力 `heavy`）；
     - 快捷按钮：「打开对话窗（`PetChat.openForPet(id)`）」。
   - **单实例记忆面板**（展开/独立卡片，拉取 `GET /api/pet/instances/{id}/memory`）：
     - 关系列表：每条显示对方昵称、亲密度数值（`-100..+100`）与关系标签、互动次数；
     - 长期归纳要点（`longTermNotes`）与最近交互回忆列表（`recentMemories`）；
     - 操作按钮：「立即归纳整理」（手动触发压缩）、「重置此 Pet 记忆」（弹出确认框 → `POST /api/pet/instances/{id}/memory/reset`）。
3. **下方保留原有区块（零回归）**：
   - 外观资产库（内置 + 自定义画廊、导入单图 / `.codex-pet` ZIP / 目录、复制 v3 Authoring Skill 按钮）；
   - 动态动画预览区（`#pet-anim-preview-section`）；
   - `Advanced Mode (Local Automation)` 独立容器（`#pet-modal-adv-host`，保持全部既有 DOM ID 与 `web/settings-assistant-modal.test.js` 契约零破坏！）。
4. **双语国际化（`web/static/i18n.js`）**：同步补全所有新增 UI 文案的中英文（`en` + `cn`）翻译键。

---

## 5. 必须编写的测试与验证命令

### 5.1 新增/更新测试
- **`web/pet-kit-social.test.js`（新增，零 DOM Node/Bun 无头测试）**：
  - `SocialBehavior` 在 `ground` 与 `free2d` 模式下多只 Pet 巡逻、相遇触发 `onEncounter` 且经 `ActorWorld` 碰撞分离零穿透；
  - `MemoryManager` 关系加减夹紧 `[-100, 100]`、标签映射、16 KiB 上限保护、达到 `compactAt` 阈值后触发 LLM 压缩归纳为精简要点、LLM 失败优雅降级、Reset 清零；
  - `SocialOrchestrator` 护栏测试：默认 `autonomousEnabled=false` 永不自动调 LLM；`isVisible()=false` 跳过；未满冷却跳过；超每小时预算跳过；单互斥锁防并发重入；开启并满足条件时严格产出 `2..maxTurns` 句气泡并更新双方记忆。
- `web/desktop-pet.test.js`：增加多 Pet 舞台挂载、双实例碰撞/双击路由到 `PetChat.toggleForPet(id)` 断言。
- `web/settings-assistant-modal.test.js`：确保既有 4 项 Advanced Mode 与 SSE 草稿保护测试 100% 绿灯，追加多实例编辑草稿抗 SSE 重绘与重置记忆 API 调用测试。

### 5.2 必须全部通过的验证命令
```powershell
go build ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/pet/... ./internal/api/pet/... ./internal/assistant/... ./internal/api/assistant/... ./internal/feature/... ./internal/config/...
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/desktop-pet.test.js
node web/settings-assistant-modal.test.js
node web/assistant-demo.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
```

### 5.3 手动/浏览器端到端自测要点（实施完必须验证）
- 在 Settings 添加第 2 只 Pet 实例（不同外观、不同性格、不同模型、一个开联网+关 Harness、一个开 Harness），保存后屏幕同时出现 2 只 Pet。
- 在底部地平线与全视口 2D 两种模式下拖动一只撞向另一只，确认彼此推开绝不穿透，且点击空白处可正常操作页面控件。
- 双击两只 Pet 各自打开独立悬浮对话窗，分别聊天验证性格/模型/联网差异；右键触发“聊两句”看到气泡互动后，在 Settings 中查看关系值与回忆变化，并测试“重置记忆”清空生效。

---

## 6. 强制文档同步与交接自检表

- 更新 `PROJECT_MAP.md`、`docs/assistant-architecture.md`（§6/§7 同步多 Pet 碰撞舞台、高自治社交记忆闭环与 Settings 多实例 UI）及对应 `docs/changelog/`。
- 更新 `docs/pet-kit-plan/README.md` Phase 3 状态为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] `web/static/pet-kit/ai-brain.js` 零 TinyLab 强耦合符号。
  - [ ] 自治社交总开关默认为 `false`，页面不可见自动暂停，绝不偷偷消耗 Token。
  - [ ] Settings 弹窗在高频 SSE 推送下打字编辑性格 Prompt 与 Advanced Mode 均不丢失草稿/不失焦。
  - [ ] `assistant-demo.js`（F6 Demo 2D 测试台）无回归。
