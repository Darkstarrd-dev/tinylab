## 2027-01-01 — Phase 5 独立终审 `PASS` 封板与 3 P2 收口

- 独立终审裁决 `PASS`（0 P0 / 0 P1 / 3 P2）；完成 `build_guide_data.py` 源码摘录完整闭合、`guide.js` `arpg-8dir` 停步 `_holdFrame` 防闪帧与 `pages.yml` 按引用精简打包（立省 ~81 MiB），正式封板。

## 2026-12-31 — Phase 5 离线制作记录指南与 GitHub Pages 发布收口（待独立终审）

- 在 `docs/pet-creation-guide/` 落地 6 段式离线交互指南与内置纯原生 Canvas 2D 全形态预览器（`assets/final/` 解包自成品 `.codex-pet`，`data.js` 由 `scripts/build_guide_data.py` 确定性生成）；配置 `.github/workflows/pages.yml` 精确发布至 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`（与 `POST /api/pet/open-guide` 常量一致），严守不进入 `//go:embed`。

## 2026-12-31 — Phase 4 独立审核 `PASS` 收口（3 P1 + 4 P2）

- P1-1：`ademoSubstepPlatformer` 在 `!e.onGround && e.crouching` 时自动调用 `ademoSetCrouch(false)`（仍受 `ademoCanStandUp()` 防穿顶保护）。
- P1-2：`ademoResolveMotion()` 的 `survivor` 分支在 `ademoAim.active` 时优先依据 `e.facing` 决定水平/斜向移动事件，避免鼠标在右按左却播放原生左向动作。
- P1-3：`web/assistant-demo.test.js` 补齐 `custom-flip-guard`（`leftNativeAnimations` 非 `-left` 后缀）、等距完全隔断无解、`Platformer` 蹲走离台下落、`Survivor` 鼠标右瞄准左移、`RunAndGun` 禁误冲刺及等距 `stepIsoDir` 斜向防穿角断言。
- P2-1~4：`ademoCanDashMode` 移除 `run-and-gun`；`ademoStepIsoDir` 补正交邻格防穿角校验；`ademoSyncType2Options` 改挂 `ademoRt.syncSubtypes` 并在 `cleanupAssistantDemo` 清理以防闭包累积；`ShortcutHints` 的 `demo.action` 补齐 `ARPG`/`RunAndGun`/`BeatEmUp`/`Platformer` 键位（保留 `Platformer` 的 `demo.move === '← / →'` 兼容既有测试）。

## 2026-12-31 — Phase 4 Assistant Demo 7+1 全形态 2D 精灵测试台升级

- `web/static/assistant-demo.js` 升级 `ADEMO_TYPES` 为 Scroller（`Platformer`/`RunAndGun`/`BeatEmUp`/`SideSTG`）、Topdown（`ARPG`/`VertSTG`/`Survivor`）、Isometric（`Tactic`）共 8 种形态，接入 `GET /api/pet/manifest/{id}` 消费 `locomotion` 元数据并按 URL 去重缓存多图集；基准帧尺寸锁定 `defaultAnimation`/`idle` 并以脚底中心锚定绘制，解决 `192×208` → `256×256` 切帧跳动。
- `ademoSM.EVENT_ALIASES` 双向兼容连字符与下划线命名，新增 `frameIndex()`/`isFrozen()`/`isFallback()`/`hasState()` 支撑停步保持末朝向（优先 `idle-*`，否则定格第 0 帧）与 HUD 诊断标记；`ademoShouldMirror` 实现真正生效的自动水平镜像并严格防止原生左向（`leftNativeAnimations` 或 `-left`/`_left` 结尾）二次翻转。
- 新增下蹲/头顶防卡起身、8 向瞄准射击、2.5D `(x,z,y)` 纵深移动与高度阴影、`lock-lr-on-z`/`lock-right`/`lock-up` 朝向锁、冲刺/防御演示、玫瑰魔法弹与火花硬上限池（48/64）以及 10×10 2:1 等距网格 A* 寻路。
- 同步更新 `web/static/style-demo.css`、`web/static/i18n.js`（全部 `demoSub*`/`demoHint*` en+cn 配对）、`web/static/shortcut-hints.js`（`ctx.demo.type2`）与 `web/assistant-demo.test.js`（覆盖全部 8 种形态与边界断言）。

## 2026-12-31 — Phase 3 内置默认宠升级为 `builtin-neko-ojousama` 与导出/指南端点

- 移除旧默认 `builtin-tinylab.svg` / `builtin-neko.svg`；`internal/config/{types,defaults}.go` 升级 `DefaultBuiltinID` 至 `builtin-neko-ojousama` 并增加废弃 ID 静默迁移。
- 新增 `internal/pet/builtin.go`（`SetBuiltinBundleFS` / `ReadBuiltinAsset` / `ExportBuiltinZIP`）与 `internal/pet/store.go::ExportPetZIP`；`internal/api/pet/` 扩展内置资产服务、新增 `GET /api/pet/export/{id}` 与 `POST /api/pet/open-guide`（硬编码 URL 白名单 + 可注入测试桩）。
- `pet-engine.js` 新增 `getSpriteThumbStyle` 单帧首格裁剪与内嵌 WebP 免重编码直传；`pet-overlay.js`/`pet-chat.js`/`settings_pet.js` 全面切换至 `builtin-neko-ojousama`，Settings 弹窗增加 `Export .codex-pet` 与 `Show Pet Creation Guide` 按钮及中英双语 i18n；`assistant-demo.js` 最小适配内置多图集 bundle 加载。

## 2026-12-31 — Phase 1 `.codex-pet` v3 `locomotion` 协议与 Skill v3.1 升级

- `internal/pet/store.go::manifestExtraAllowlist` 放行 `"locomotion"` 顶层只读透传键，并补充 `internal/pet/pet_test.go` 透传与拦截双重断言。
- `web/static/pet-kit/pet-runtime.js` 新增 `normalizeLocomotion`（原型污染防护、去重裁剪、类型安全）与全套 2D 形态连字符回退链；`web/pet-kit-core.test.js` 新增解析与无环路/单跳可达性断言，`pet-kit-portable.test.js` 保持零耦合通过。
- `web/static/pet/pet-authoring-skill.js` 升级至 `3.1.0`（同步 `web/desktop-pet.test.js`）。

## 2026-12-31 — Desktop Pet 设置弹窗下拉样式、随机性格与人设生成（含审核整改）

- `web/static/settings/settings_pet.js` 新增 `createPetSelectControl` 封装，将 Stage Mode（`#pet-stage-mode-select`）、Appearance（`#pet-inst-petid`）、Combat Archetype（`#pet-inst-archetype`）迁移至项目自定义 `renderCustomSelectHtml`（保留测试降级原生 `<select>`），并补齐干净 SSE 更新下的 `syncCustomSelect`、外观列表变化时的 `rebuildCustomSelectOptions`（含异常快照下回退至首项并同步 `_petInstDraft.petId`）以及失败回滚。
- 为 Personality Traits 新增 `Random` 按钮（`#pet-inst-traits-random-btn`），使用 `Math.floor(Math.random() * 21) / 20` 等概率随机化四项参数（21 个 `0.05` 刻度）并仅标记草稿脏态。
- 为 Persona Prompt 新增 `Persona Generator` 按钮（`#pet-inst-gen-persona-btn`）：仅在配置了 `Instance Model` 时可用，外包 `<span id="pet-inst-gen-persona-tip-wrap" class="pet-btn-tip-wrap">` 承载 `data-tooltip`（搭配禁用态 `pointer-events: none` 确保禁用与启用态均正常弹出主题气泡）；调用 `POST /v1/chat/completions`（非流式、`max_tokens: 1024`、省略 `temperature`、`90s` 超时、安全解析字符串错误避免 `[object Object]`）；剥离成对 `<think>...</think>`、尾部未闭合 `<think>...` 及孤立 `</think>` 前内容；非空原文时在原文下方空一行追加，空原文时按昵称/外观/性格与 `data-lang` 生成初始草稿；`cancelPersonaGeneration()` 同步解锁文本框与按钮并在切换实例、切/清模型、填入默认人设、保存、增删实例与关闭弹窗时统一触发。
- 同步更新 `web/static/style.css`（`.pet-stage-mode-host`/`.pet-persona-actions`/`.pet-traits-head` 及 `@media(max-width:600px)` 下 `.pet-stage-mode-row` 纵向堆叠防挤压）、`web/static/i18n.js`（6 对 `en`/`cn` 键）与 `web/settings-assistant-modal.test.js`（补齐失败回滚、外观回退、均匀分布、`data-lang=cn`、全形态 `<think>`、错误对象/非 JSON、超时与全链路竞态单测）。

- **独立终审 `PASS` 收口**：§8 变更维护清单补全 `pet-kit-social`/`pet-kit-fighter`/`pet-kit-brawler`/`pet-kit-portable` 全部测试条目，与 `PROJECT_MAP.md` §24 对齐。

## 2026-12-30 — `pet-kit` Phase 5 终态抽审与 v0.4.0 同步

- 抽审确认 §7、`internal/pet/memory.go`、`internal/assistant/websearch_provider.go` 及 `pet-kit/` v0.4.0（`PetFighter` + `PetBeatEmUp` 共同复用 `pet-kit` 6 模块且静态解耦扫描零命中）与最终源码一致。

- **独立复审 `PASS` 收口（2 P0 + 3 P1 + 2 P2）**：`pet-overlay.js` 关闭/隐藏改调 `destroyStageDOM()` 完整释放 DOM/Canvas/`pointerCtrl`/定时器并清 `imageCache`；`style.css` 的 `.tinylab-pet-stage` 改为 `position: static; width: 0; height: 0; pointer-events: none;` 消除层叠上下文遮挡与 `z-index: 9400` 困死；`ai-brain.js::invalidate()` 递增 `epoch` 防异步压缩覆盖重置；`settings_pet.js::renderGlobalHost` 就地同步且跳过聚焦元素防未脏态 SSE 失焦；`i18n.js` 补齐 `assistantSaved` 与 `petMemoryCompactNotNeeded`；对齐 `buildWorldBounds` 视觉边距并区分无需压缩反馈。

## 2026-12-30 — `pet-kit` Phase 3：社交记忆轨 `ai-brain.js`、窗内多 Pet 碰撞舞台与 Settings 多实例记忆管理中心

- `web/static/pet-kit/ai-brain.js` 新增零依赖社交行为控制器、精简记忆归并器（亲密度 `[-100,100]`、五档标签、`<=16 KiB`、异步 LLM 压缩与规则降级、`reset` epoch 防竞争）及 5 条件防烧 Token 自治社交调度器（默认关闭 / 可见性门控 / 全局互斥锁 / >=30s 冷却 / 每小时上限 20）；`web/static/pet-kit/index.js` 升级至 `0.2.0` 导出 `AiBrain`。
- 新建 `web/static/pet/pet-social-host.js`（宿主侧 `/v1/chat/completions` 与 `/api/pet/instances/{id}/memory*` 适配器），重构 `web/static/pet/pet-overlay.js` 与 `web/static/style.css` 为 `#tinylab-pet-stage` 单一 rAF 多 Pet 物理碰撞舞台（`ground`/`free2d` 双模式、`ActorWorld` 防穿透、Canvas 2D `SpriteClock` 同源渲染、`textContent` 气泡防 XSS、停靠态按实例抬升 `z-index: 9400`、隐藏停帧与 `abort()`、7 项右键菜单）。
- 升级 `web/static/settings/settings_pet.js` 与 `web/static/i18n.js`（232/232 `en`/`cn` 配对）：全局/社交设置、多实例 CRUD 与性格/模型/联网/Harness/格斗原型编辑、记忆查看/压缩/二次确认重置均放入独立持久容器，严守高频 SSE 重绘抗覆盖与 Advanced Mode/预览区零回归。

## 2026-12-30 — `pet-kit` Phase 2：Per-Pet Assistant 隔离、AnySearch 联网工具与多悬浮 Pet Dialogue 窗

- `internal/anysearch/client.go` 新增 `SearchContext`/`ExtractContext`；`internal/assistant/websearch_provider.go` 实现 `WebSearchToolProvider`（只读 `web_search`/`web_extract`、`http(s)` 白名单、24 KiB UTF-8 截断、APIKey 错误脱敏）。
- `internal/assistant/` 打通 `PetInstanceID` 会话隔离与严格权限裁决（`CloneFiltered` 剥离 Harness、0 工具纯闲聊零元工具/零管理目录、`AdvancedMode` 后端强拦 403、跨 Pet 会话复用拒 400、`PetPersonaContextProvider` 随机 8-hex 围栏防注入）。
- `internal/pet/service.go` 升级为按 `instanceId` 维护独立运行态（`Snapshot.InstanceStates` + 顶层主实例兼容镜像），`/api/pet/{wake,action,ack}` 支持可选 `instanceId`。
- `web/static/pet/pet-chat.{js,css}` 重构为 `PetChatManager` + `PetChatWindow` 多悬浮可拖动/缩放窗架构（z-index `9200..9350 < 9400`、零重复实例 ID、全局唯一 `Escape` 路由、单窗切模型 `PATCH /api/pet/instances/{id}`、10 大特性零回归）。
- 独立审核 `PASS` 后收口 2 项 P2：`openCapabilitiesOverlay` 增加 `capsSeq` 与 `!win.state.open` 守卫；`ValidateAdvancedRun` 对禁用 Harness 的分析会话统一预检返回 `ErrHarnessDisabledForPet`（`403`）。

## 2026-12-30 — `pet-kit` Phase 1：窗外独立窗口退役、纯窗内多 Pet 后端与零依赖内核底座

- 彻底退役 Windows 独立透明 WebView2 窗外宠物宿主（删除 `host_pet_window.go`/`host_pet_stub.go`/`internal/pet/placement*.go`/`web/static/pet-window.html`/`web/static/pet/pet-window.js`），移除 `internal.pet_chat.toggle` UIBridge 命令、`petToken` 旁路鉴权与 `pet.Service` `ConfigSaver`/`a.petSaveMu`，`/api/pet/*` 统一走 `authMW`；审批系统 `approval.Broker.WindowToken` 完好保留。
- `Config.Pet` 升级为多实例模型（`StageMode`/`Social`/`Instances[]` + 顶层 `PetID`/`Model`/`Size` 主实例双向镜像），`pet.outsideWindow`/`pet.anchor` 经 Pattern B 自动剥离迁移。
- 新增 `GET /api/pet/manifest/{id}` 白名单 v3 扩展透传、`internal/pet/memory.go`（`{petsDir}/memory/<instanceId>.json`，16 KiB 原子写 + `GET/PUT/POST reset`）、`/api/pet/instances*` CRUD。
- 新增零依赖可复用内核 `web/static/pet-kit/`（`pet-runtime.js`/`actor-world.js`/`render2d.js`/`index.js` + Node 无头单测 `web/pet-kit-core.test.js`）；升级 `web/static/pet/pet-authoring-skill.js` 至 `3.0.0`。

## 2026-12-30 — 退役旧版精灵编辑器与 sheet 路由，Advanced Mode 迁入 Desktop Pet 设置弹窗

- 删除遗留 `internal/api/assistant/sheet.go`、`web/static/settings/settings_assistant.js`、Settings 独立 `Assistant` 行与 `settings.assistant` UIBridge 目标；`Advanced Mode (Local Automation)` 配置表单整体迁入 `web/static/settings/settings_pet.js`。
- F6 Demo 2D 测试台（`assistant-demo.js`）改从 `/api/pet/state` + `/api/pet/assets/{id}/{fileName}` 加载活跃桌面宠物精灵。
