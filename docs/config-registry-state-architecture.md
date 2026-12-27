> **最后核对（2026-12-25，桌面宠物配置 `Config.Pet` 与 `{configDir}/pets/` 资产目录 + `TraceConfig.RedactSensitive` 本地调试开关）：** 新增 `Config.Pet`（`PetConfig{Enabled,Visible,OutsideWindow,PetID,Size,Anchor,CustomPets}`，`yaml/json:"pet,omitempty"`，向后兼容老配置），`defaults.go` 提供 `DefaultPetConfig`/`FinalizePetConfig`，`paths.go` 新增 `ResolvePetsDir`，Settings GET/PATCH 走 presence-aware `petPatch` 并经 `apibase.Deps.PetSettingsFn` 推给 `pet.Service`（运行态动画/审批计数仅驻内存不落盘 `state.yaml`）；同步 `TraceConfig` 新增 presence-aware 指针字段 `RedactSensitive *bool`（`yaml/json:"redactSensitive,omitempty"`，`ShouldRedactSensitive()` 缺失/nil 时默认 `true`），经 `GET/PATCH /api/settings` 与 `convergeRuntime` 同步 `apibase.Deps.RedactSensitive` 与 `proxy.Handler.SetRedactSensitiveProvider`（Settings 左侧 Request Tracing 弹窗支持切换，对 Harness API 严格不可见、不可改）。过程叙述见 docs/changelog/config-registry-state-architecture.md。
>
> **最后核对（2026-09-07，删除后 QuickSlot/Playground 残留修复）：** `registry/combos.go::DeleteCombo` 成功路径补 `sweepStaleQuickSlotModelsLocked()`——删 combo 按名清 quickslot 引用（combo 名是 quickslot 存活判定口径之一），与 `DeleteProvider`/`DeleteModel` 的 `sweepStaleRefsLocked()` 对齐；`sweep_test.go` 新增 `TestDeleteComboSweepsQuickSlots`（删 c1 后 q1 无 `C1` 残留且 `SelectedIndex` 合法）。前端三处删模型路径（`providers-models.js::deleteModelDetail`/`batchKeepSelected`/`batchRemoveSelected`）与 `providers.js::deleteProviderFromList` 成功后无条件调 `renderHeaderQuickSlots()`——此前独立 Providers 页无 `#combo-list` 不触发 `renderEndpoint`，header 按钮残留已删模型名。
>
> **最后核对（2026-08-29，Round-2 P0-04 配置并发与原子写）：** `Deps.cfgSaveMu` 串行化 `SaveConfig`/`SaveConfigAndReload`；`fsutil.AtomicWrite` 改随机后缀 `path.tmp.<nanos>` 并镜像确定性 `.tmp` 兼容探针；`config.Load` 经 `findPendingTmp(path.tmp*)` 发现悬空随机文件；`.tmp` 第三分支经 `decodeConfig` 迁移废弃字段。

# TinyLab Config / Registry / State 基础设施架构
> **最后核对（2026-08-29，Music 全量：Stages 3–5 Bilibili+transcode+playlists）：** `web/static/music/host.js`（+`loadFromURL`，`providers/bilibili|example-generic` 热加载示范）+ `providers/bilibili.js`（Azusa `bvid→cid→playurl` 经后端代理）+ `example-generic.js`（Listen1/LX 热加载模板，`var plugin={id}`/`module.exports` 契约）+ `music.js`（provider 多选徽标 `selectedProviders`+`renderProviderChips` + Library `Play`→`/api/music/file` + `→mp3`→`file→transcode→blobURL` + playlists bar `Musics/playlists.json` + `m3u` 导入导出/远端 Fetch）+ `internal/api/music/{register,transcode,playlists}.go`（`bilibili/search|resolve`→Bilibili 官方 API 映射、`file` `ServeContent` + `Accept-Ranges`、`transcode` `ffmpeg pipe:0→pipe:1` + `lookupFFmpeg` + `playlists.json`/`m3u`）+ `router.go`（`music` 挂 `Group /music` + `connect-src https://api.jamendo.com https://api.bilibili.com`）+ `index*.html`（`host→player→providers→music` 顺序）。详见 `docs/music-implementation-plan.md` §8（Stages 3–5 已闭环）及 `docs/music-architecture.md` §2–§3。
> **最后核对（2026-08-29，Music 默认目录）：** `Config.MusicDir string`（`yaml/json:"musicDir,omitempty"`，默认目录为 `{configDir}/Musics`）+ `internal/config/paths.go::ResolveMusicDir(musicDir, configDir string)`（空→`{configDir}/Musics`、相对拼 configDir、绝对原样）。`GET /api/settings` 暴露 `musicDir`/`configDir`，`PATCH /api/settings` 接受 presence-aware `musicDir`（`apply*` 纪律，指针判存在即覆盖，空串=显式回退默认）。`web/static/download.js::openPathSettingsModal` 新增 `musicDir:true` 行（Default Music Dir，placeholder `configDir/Musics`），与 `web/static/settings/settings_modal.js::openPathModal` 全量 sections 含 `musicDir`；`web/static/i18n.js` 新增 `music/musicDir/musicDirDesc`（en+cn）。前端 `web/static/music/music.js` 为独立 Music 域（`renderMusic`/`cleanupMusic`），`web/static/app.js`+`index.html`/`index-nopg.html` 在 Gallery 下新增下拉切换 `Gallery|Music`（`GALLERY_TOOLS`/`galleryActiveTool`/`galleryMenuOpen`，仿 Utility）。详见 `docs/music-implementation-plan.md` 蓝本。
> **最后核对（2026-08-25，Provider Hard Limit 自动节流）：** `config.Provider` 新增 `HardLimit *HardLimitSettings`（`yaml/json:"hardLimit,omitempty"`，`HardLimitSettings{RPMEnabled,RPM,TPMEnabled,TPM}`），支持站点级滑动 60s 窗口请求数（RPM）与 Token 数（TPM）节流；`validateProviders` 对零值/负值告警；`Registry.UpdateProvider` 增加显式合并；节流窗口为内存态，不持久化到 state.yaml。
> **最后核对（2026-08-24，Assistant Action 化）：** `Config.Assistant` 由 `{Model, SpritesheetPath, SpritesheetFps}` 改为 `{Model, Actions []config.AssistantAction}`；`AssistantAction{Name,SpritesheetPath,Cols,Rows,FrameStart,FrameEnd,Fps}` 描述一个精灵动画（网格行主序 0 基帧范围 + fps），`finalizeConfig` 归一非法值（cols/rows≥1、frameEnd≥frameStart、fps≤0→8）。PATCH `assistantPatch` 改为 `{Model *string, Actions *[]config.AssistantAction}`——Actions 存在即整表替换，与 Settings 弹窗"编辑整个动作列表后一次保存"的交互一致。spritesheet 文件经 `internal/api/assistant/sheet.go` 服务：native picker 选出的绝对路径由 `POST /api/assistant/sheet-preview` 注册为 owner 绑定 1h TTL 随机 id（扩展名白名单 + 64MiB 上限），运行时宠物页按 action 名从 `GET /api/assistant/sheet-image/{name}` 加载。
> **最后核对（2026-08-09，密码保护可选性修复）：** 管理面认证恢复为可选模式：`internal/api/auth/handler.go::AuthMiddleware` 在 `PasswordEnabled=false` 时直接放行管理路由，`AuthStatusHandler` 返回 `setupRequired:false` 与已认证状态；仅开启密码保护后要求 session-bound CSRF、Origin/Referer 和 JSON/multipart Content-Type。前端 `app.js`/`api.js` 仅在保护开启且无有效会话时显示登录屏，不再把无密码状态当作强制 setup。`POST /api/auth/setup` 保留为用户主动启用密码的可选 bootstrap。`internal/api/auth/auth_test.go` 与 `internal/api/api_test.go` 覆盖无密码启动、管理页访问和主动设置密码流程。
> **最后核对（2026-08-08，Utility/FileTransfer 边界）：** FileTransfer 当前作为 Utility 的 `fileTransfer` 子工具提供 UI；Utility active header label 显示当前工具，fresh init 只显示 landing；Utility 另有独立 `editor`、`logReader`、`review` 工具，`review.js` 及 Text Review wizard 属 UI wrapper，不新增 Config/Registry/State 所有权。其后端路由组仍为 `/api/filetransfer`，在通用 `/api` 组外注册 `POST /upload`（完整路径 `POST /api/filetransfer/upload`）与 `POST /path-info`（`POST /api/filetransfer/path-info`），保留 feature gate、认证与 600MiB body cap。该上传能力不新增 `Config` 字段，也不写入 `state.yaml`；外部匿名临时服务成功与否不由本地路由保证。Download/FileTransfer 的前端生命周期 hooks 属 UI 导航事实，不改变 config/registry/state 所有权边界。相关资产路径与 Utility 导航见 `PROJECT_MAP.md` §18.2。

> **文档定位：** `internal/config/`、`internal/registry/`、`internal/state/` 三个包共同构成的 **配置定义 + 内存注册表 + 运行时状态持久化** 基础设施的 canonical 架构事实基线。后续设计、排障和代码评审应先读取本文，再按“源码锚点”核对本次变更涉及的局部代码。
> **最后核对（2026-08-05，Settings 侧边栏弹窗控件与 Theme Stepper 数字输入框整改）：** (1) `web/static/settings_modal.js` 新增 `changeStepper`、`renderStepperHtml` 与 `renderCustomSelectHtml` 控件生成器，在 `openPortModal`、`openProxyModal`、`openRotationModal`、`openServerTimeoutModal`、`openPasswordModal` 全量引入与 Screenshot 3 表现完全一致的 `input` 统一样式文本框、Download 页面风格带展开动画与 hover 滑块的 `custom-select-wrapper` 主题下拉菜单与 Stepper 36px 数字加减输入框 `[-] [ N ] [+]`。(2) `web/static/settings_trace.js` 的 `openTraceModal` 接入 Stepper 数字输入框并采用 `settings-form-grid` 双列布局。(3) `web/static/style.css` 扩展 `.input` 与全部 `.modal`/`.dl-settings-modal` 文本框选择器，`.number-stepper` 数字居中展示（`text-align: center`），彻底纳入主题系统 (var(--input-bg), var(--glass-border), var(--text), var(--accent) 等) 的控制与 18 种变体/风格。**（2026-08-10 更正：** `settings_modal.js` 内的 `renderStepperHtml`/`renderCustomSelectHtml` 副本已删除——后加载的旧签名（3 参/4 参）会覆盖 `app.js` 的全局实现，导致 Provider Detail 模型行下拉丢失 `onchange`/`data-model`、PATCH 不发送（模型类型/图片协议变更不保存）。两控件现为 `app.js` 全局唯一实现；`renderStepperHtml` 兼容位置参数与 opts 对象 `{min,max,step,style}` 两种调用形态，`settings_modal.js` 仅保留 `changeStepper` 交互句柄。**）**
> **最后核对（2026-08-04，主题持久化修复）：** `config.Theme` 的 `DarkVariant`、`LightVariant`、`Style` 三个字段均由 `internal/api/settings/register.go::applyThemeUpdates` 合并并经 `SaveConfigAndReload` 持久化；此前 PATCH 漏写 `Style`，导致 `soft`/`sharp`/`compact` 仅在当前页面生效、随后被 Settings GET 的 `default` 覆盖。前端 `web/static/theme.js` 的三维属性与 `web/static/style.css` 的语义 alias token 层保持一致。
> **最后核对（2026-07-31 增补#25 图片保存路径与路径弹窗默认值提示）：** (1) **图片生成产物落盘**：`internal/config/paths.go` 新增 `ResolveImageSaveDir(imageSaveDir, configDir string)` 函数，未设置 `imageSaveDir` 时自动回退到 `{configDir}/imgs`（或 `imgs` 相对路径）；`internal/api/image/register.go` 的 `saveImage` 接入路径解析并自动创建目录；Playground （`web/playground/static-pg/pg-stream.js`）在生成成功拿到图片时自动触发 `POST /api/save-image` 落盘。(2) **Path Settings 弹窗默认值提示**：`web/static/download.js` 的 `openPathSettingsModal` 为 `Default Image Dir` (`imageSaveDir`) 与 `Default Log Dir` (`trace.logDir`) 的输入框新增基于 `configDir` 的默认路径 Placeholder 提示。涉及文件：`internal/config/paths.go`、`internal/api/image/register.go`、`web/static/download.js`、`web/playground/static-pg/pg-stream.js`。
> **最后核对（2026-07-31 增补#26 exhausted 配额轻量持久化 + getQuotas 聚合重算）：** (1) `KeySnapshot` 新增 `ExhaustedModelLimits map[string]int`（yaml `exhausted_model_limits,omitempty`），持久化 `ModelQuotas` 中 `ModelRemaining==0` 的条目（model→ModelLimit），使重启后 provider 级 used/capacity 仍能计入已耗尽 key 的配额量。(2) `snapshotKeyState` 遍历 `ModelQuotas` 捕获 `ModelLimit>0 && ModelRemaining==0` 的条目写入 `ExhaustedModelLimits`；`RestoreKeyState` 将其恢复为 `Remaining=0` 的 `QuotaInfo`，但仅当 `ModelQuotas[m]==nil` 时不覆盖实时探测数据。(3) `getQuotas`（`internal/api/monitor/register.go`，2026-07-31 页面层 usage→monitor 更名）现从 per-key `KeyRuntimeState.ModelQuotas`（经 `GetQuota` 锁安全读取）重算 `TotalUsed`/`TotalCapacity`，覆盖 `QuotaTracker` 的纯会话聚合，使重启后 `QuotaTracker` 为空时 exhausted key 的配额贡献仍计入 provider 级总量。
> **最后核对（2026-07-31 增补#27 密码保护一致性归一化与防御性绕过移除）：** (1) `internal/config/defaults.go` 的 `finalizeConfig` 新增 Security 一致性校验：当 `PasswordEnabled=true` 但 `PasswordEncrypted==""` 或 `EncryptionKey==""` 时，归一化为 `PasswordEnabled=false` 并输出 stderr 告警；另在保护关闭但存在 `enc:`-前缀 API Key 时输出不可解密告警。(2) `internal/api/auth/handler.go` 的 `LoginHandler` 移除防御性绕过（原逻辑在 `PasswordEncrypted==""` 时对任意密码放行），改为返回 HTTP 500 错误（finalizeConfig 归一化使此分支不应触发，作为深度防御）。(3) `internal/api/settings/register.go` 的 `updateSettings` 新增校验：当收到 `passwordEnabled=true` 但未附带密码且当前无已存密码时，返回 HTTP 400 拒绝。涉及文件：`internal/config/defaults.go`、`internal/api/auth/handler.go`、`internal/api/settings/register.go`、`web/static/settings.js`、`web/static/auth.js`、`web/static/i18n.js`。
> **最后核对（2026-07-31 增补#28 terminal/monitor 功能移除 + MonitorConfig Pattern B 迁移）：** `internal/terminal/`、`internal/api/terminal/`、`internal/monitor/`、`internal/api/monitor/` 四个包整体删除。`MonitorConfig` struct 从 `config/types.go` 移除，`Config.Monitor` 字段移除。`config/defaults.go` 中 Monitor 默认值与 `monitor.enabled` 废弃告警移除。`persistence.go` 的 `deprecatedFieldPaths` 新增 `{"monitor"}`，使旧 config.yaml 中的 `monitor:` 段被 auto-migrate strip。`config_compat_test.go` 删除（测试的是已删除的 `MonitorConfig.Enabled`），其中 `TestLoad_UnknownFieldStillErrors` 迁移到新文件 `strict_test.go`。`router.go` 移除 monitor/terminal 路由注册与 `monitorMgr`/`terminalState` 字段。`apibase/deps.go` 移除 `MonitorMgr`/`TerminalState` 字段。go.mod 移除 `gorilla/websocket`、`go-pty`、`creack/pty` 三个依赖。前端 `monitor.js`/`terminal.js`/`xterm/` 目录删除，`console.js` 移除 monitor/terminal 子视图与 `consoleDebugMode`（Terminal 按钮门控）。
> **最后核对（2026-08-08，FileTransfer 上传路由）：** `/api/filetransfer` 路由组在保持 feature.FileTransfer gate、AuthMiddleware 与 600MiB `MaxBytesReader` 的前提下注册 `POST /upload`（multipart 文件/本机路径打包 ZIP 后按顺序尝试匿名临时服务；外部服务成功与否不由本地路由保证）及 `POST /path-info`（Windows 剪贴板路径递归容量查询）；该组位于通用 `/api` 组外以绕过 1MiB 限制。该改动不新增配置字段。
> **最后核对（2026-08-06，归档配置与运行时回调）：** `Config.Archive`（`ArchiveConfig{SevenZipPath,RarPath,TempDir}`，`yaml/json:"archive,omitempty"`）与 `config/paths.go::ResolveArchiveTempDir` 新增（空→`{configDir}/archives`）。Settings GET 返回 `archive:{sevenZipPath,rarPath,tempDir}`；PATCH 接受 presence-aware `archivePatch`（全指针字段：未发送不覆盖、空串=显式清除回 env/PATH），经 `internal/api/settings/register.go::applyArchiveUpdates` 逐字段合并后调 `apibase.Deps.ArchiveSettingsFn(cfg.Archive)` 推给 `archivetool.Runner`（换配置 + 失效工具 probe 缓存）。**归档字段绝不整结构覆盖**（沿用 rotation/theme 的 presence-aware 纪律）。注意：归档能力**不落盘运行时状态**（TempStore 是磁盘 workspace，注册表在内存，重启由 Scavenge 清孤儿），`state.yaml` 无归档段。
> **最后核对（2026-08-19，小精灵助手配置）：** `Config.Assistant`（`AssistantConfig{Model,SpritesheetPath,SpritesheetFps}`，`yaml/json:"assistant,omitempty"`）新增。`Model` 为模型辅助意图分类所用模型 id（provider-prefix/model 或 combo 名），空=仅关键词 fallback；`SpritesheetPath`/`SpritesheetFps` 配置角色动画资产（`finalizeConfig` 给 `SpritesheetFps` 默认 8）。Settings GET 返回 `assistant` 对象；PATCH 接受 presence-aware `assistantPatch`（全指针字段，经 `applyAssistantUpdates` 逐字段合并），沿用 rotation/theme/archive 的 presence-aware 纪律——不整结构覆盖。不落盘运行时状态，`state.yaml` 无 assistant 段。前端 `web/static/settings/settings.js`（Settings 侧栏 Assistant 行）+ `settings_modal.js`（`openAssistantModal`/`saveAssistantModal`）+ `i18n.js`（`assistantSettings` 等 8 键 EN+CN）。涉及文件：`internal/config/types.go`、`defaults.go`、`internal/api/settings/register.go`、`web/static/settings/settings.js`、`settings_modal.js`、`web/static/i18n.js`。

## 1. 范围与结论

`internal/config/`、`internal/registry/`、`internal/state/` 三者是 TinyLab 的 **基础设施层**，分别承担：

- **`internal/config/`** —— 全部配置**类型定义**（`Config` 及其子结构、`Provider`/`Key`/`ModelDef`/`Combo`/`QuickSlot` 等）、`config.yaml` 的**原子读写与首次生成**、以及保护 API Key 不为明文落盘的 **AES-256-GCM 加密**（`crypto.go`）。不持有任何运行时可变状态。
- **`internal/registry/`** —— 进程内**内存后端**：存放当前 `Config` 副本，以及每个 key 的运行时状态 **`*keystate.KeyRuntimeState`**（冷却、退避、配额锁、NIM 计数等运行时记账；**类型定义在 `internal/keystate`**，registry 持有 `states` map 与全部 snapshot/restore/reload-merge 逻辑）。提供 provider/key/model/combo/quickslot 的 **CRUD**，并负责 reload 时**保持既有 `*keystate.KeyRuntimeState` 指针稳定**（merge 语义）。`rotation` 经 `KeyStateProvider` 接口（而非 `*registry.Registry`）取得这些指针，故 rotation **不 import registry**。
- **`internal/state/`** —— `state.yaml` 的**去抖持久化层**：通过**回调（callback）**与 registry / combo 解耦抽取快照、写盘、并在启动时恢复。`Manager` 不 import registry，只依赖函数签名（`state.go`/`manager.go`）。

三者彼此正交，核心结论如下：

1. **三个正交的"所有者"：** config 拥有 `config.yaml` 的**定义与读写**（`persistence.go`）；registry 拥有内存态 `Config` 副本 + `states map[string]*keystate.KeyRuntimeState`（`registry.go:11-16`，**类型定义在 `internal/keystate`**）；state 拥有 `state.yaml` 的**持久化与去抖编排**（`manager.go:14-30`）。combo 拥有自己的 `comboState`（`internal/combo/resolver.go:36`），经 state 的两个 combo 回调同步（app.go:165）。
2. **回调模式打破 import 循环：** `registry` import `state`、调用 `state.KeySnapshot`；但 `state` **绝不 import `registry`**——它只持有 `func()` 类型的快照/恢复回调（`manager.go:18-21`）。持久化层因此与具体数据持有者解耦，依赖方向单向（registry → state）。
3. **registry 用两把锁：`cfgMu`（外）与 `stateMu`（内）：** `Registry` 同时持有一把保护 `Config` 的 `cfgMu` 和一把保护 `states` map 的 `stateMu`（`registry.go:12-15`）。约定 `cfgMu` 为外层锁、`stateMu` 为内层锁（见 `reloadStatesLocked` 注释 `registry.go:29`）。所有 CRUD 在 `cfgMu` 下、必要时再取 `stateMu` 做 key-state 簿记。
4. **`KeyRuntimeState` 指针稳定性是 reload-merge 契约：** `Reload` 不会整体重建 `states`，而是 `reloadStatesLocked` 按 `providerID/keyID` 复用既有的 `*keystate.KeyRuntimeState` 指针，仅对新 key 分配、对消失 key 丢弃（`registry.go:36-53`）。rotation 等模块持有的指针因此跨 reload 仍然有效——**若整体替换 `states` map 则已有的冷却/锁定会被清零**。
5. **`config.yaml` 严格解析 vs `state.yaml` 宽松解析：** `config.Load` 用 `dec.KnownFields(true)` 拒绝未知字段（`persistence.go:65`）；`state.Load` 用宽松 `yaml.Unmarshal`（未知字段静默忽略，`state.go:61`）。两者对“未知字段”的容忍度相反，源于 config 是用户手写的契约、state 是程序生成的快照。

## 2. 事实优先级

出现冲突时按以下优先级判断：

1. 当前源码和测试（`internal/config/*`、`internal/registry/*`、`internal/state/*`）；
2. 本文；
3. `AGENTS.md` / `PROJECT_MAP.md`（仅作模块边界与约定背景，其中“严格解析”“加密强度”等描述以本文源码锚点为准）；
4. 历史提交信息（仅作历史背景）。

AGENTS.md 不精确之处（以本文源码锚点为准）：

- **加密强度：** AGENTS.md 称密码“AES-256-GCM 加密存储于 config.yaml”。实际确为 AES-256-GCM（`crypto.go:21-40`），但 `EncryptionKey` 本身是 **明文 base64 字符串同文件存储**（`config/types.go:153`、无 KDF、无 OS keystore，见第 17 节），其防护对象是“明文 API Key 泄露”，而非“能读取 config.yaml 的人”。
- **严格解析：** config.yaml 是严格解析（`KnownFields(true)`，`persistence.go:65`），state.yaml 是宽松解析（`state.go:61`），二者相反；AGENTS.md 仅概括“所有文件写入均用临时文件 + rename”，未区分解析严格度。

## 3. 三层架构与归属边界

### 3.1 归属边界（canonical 参考）

本文件是 `rotation-architecture.md §3.3` 与 `combo-architecture.md §3` 所引用的“状态归属边界”的 canonical 基线。三层各自的**唯一所有者**如下：

| 资产 | 所有者 | 位置 | 持久化去向 |
|---|---|---|---|
| 配置**定义**（`Config` 及子结构） | `config` 包 | `types.go` | `config.yaml`（定义 + 全局设置） |
| 内存态 `Config` 副本 + `states map` | `registry` 包 | `registry.go:11-16` | 不持久化定义；`KeyRuntimeState` 子集持久化到 `state.yaml` |
| per-key 运行时状态 `KeyRuntimeState`（类型） | `keystate` 包（类型定义）；`registry` 包（map 持有 + 指针稳定） | `keystate/state.go`（类型）+ `registry/state.go`（`GetKeyState`/snapshot/restore） | 经 `SnapshotKeyStates` 抽快照 → `state.yaml`（子集） |
| per-combo 轮转状态 `comboState` | `combo` 包（自有） | `internal/combo/resolver.go:36` | 经 `SnapshotComboStates`/`RestoreComboState` → `state.yaml`（子集） |
| `state.yaml` 持久化与去抖编排 | `state` 包（`Manager`） | `manager.go` | 磁盘文件 |

**关键约束：** rotation 经 `KeyStateProvider` 接口（`GetKeyState`，由 `*registry.Registry` 结构性满足）取得 `*keystate.KeyRuntimeState` 后只**可变**、不拥有（rotation-architecture.md §3.3）；combo 经由各自的 resolver 持有 `comboState`，只在状态变更后触发持久化回调。config 全包无自有并发锁（见第 19 节），调用方负责串行化配置读写。

`localEngines`（含 `enabled`）只属于 config 包的定义层；`internal/localengine` 的进程/状态所有权不持久化到 `state.yaml`，也不改变 registry/state 的既有边界。

 managed local engine 的 loopback 管理探测权限属于运行时 overlay：`Provider.runtimeAllowPrivateNetwork` 未导出，YAML/JSON 不序列化；`PrivateNetworkAllowed` 才是有效策略入口。`Registry.SetReloadHook` 在 reload 时由 app 重新计算 overlay，`Registry.Config` 的深拷贝会保留该进程内状态但不会把它写成持久化能力。Harness `provider_update` 使用 `saveConfigAndReload`，确保 BaseURL 从 loopback 改为非 loopback 私网地址后，reload hook 清除旧权限；改回 loopback 时重新授权。

### 3.2 所有权图

```mermaid
flowchart TD
    subgraph CFG["internal/config (config.yaml 定义 + 读写 + 加密)"]
        T["types.go: 全部 Config 结构"]
        P["persistence.go: Load / Save (原子)"]
        CR["crypto.go: AES-256-GCM"]
        V["validate.go: 仅告警"]
    end

    subgraph REG["internal/registry (内存后端)"]
        R["Registry: cfgMu + stateMu"]
        CFG2["config *Config (副本)"]
        ST["states map[string]*keystate.KeyRuntimeState (指针稳定)"]
        CRUD["providers/keys/models/combos/quickslots CRUD"]
    end

    subgraph STT["internal/state (state.yaml 持久化)"]
        M["Manager: 去抖 + 回调"]
        SS["Snapshot / KeySnapshot / ComboSnapshot"]
        IO["Save / Load (原子)"]
    end

    CFG -->|"Load 解析 + finalizeConfig"| REG
    REG -->|"Reload -> reloadStatesLocked 复用指针"| ST
    REG -->|"SnapshotKeyStates / RestoreKeyState (回调签名)"| STT
    CR -->|"encryptKeysCopy / Decrypt"| P
    STT -.->|"回调依赖 func 签名, 不 import registry"| REG
    M -->|"关键态 500ms / 统计态 30s 去抖 (F-08 双通道)"| IO
```

**依赖方向：** `registry → state`（registry import state，state.go:8），`state → 不 import registry`。`config` 被 registry 与 state 间接消费（`config.Config`/`config.Provider` 等作为纯数据类型）；`state` 不依赖 `config` 包的具体类型，只依赖本包内 `Snapshot`/`KeySnapshot`/`ComboSnapshot`，从而与 registry 完全解耦。

## 4. internal/config — 类型定义（types.go）

`config` 包的所有数据结构集中定义在 `types.go`，各结构含 `yaml`/`json` tag，字段语义见各结构。

| 结构体 | 位置 | 字段摘要 |
|---|---|---|
| `RotationConfig` | types.go:11-19 | `Strategy` / `StickyLimit` / `MaxRetries` / `RetryDelaySec` / `BackoffMaxSec` / `StatePersist` / `StatePath` |
| `Key` | types.go:22-29 | `ID` / `Key` / `Name` / `Priority` / `IsActive` / `Account`（omitempty） |
| `ModelDef` | types.go:32-55 | `ID` / `QuotaType`（"unlimited"|"limited"|"paid"） / `Alias`（可选别名）/ `Note`（可选备注）/ `Kind`（"text"|"image"|"embedding"，模型能力类型） / `TextProtocol`（""|"auto"|"google"|"openai-compat"|"openai-responses"|"anthropic"，文本模型协议偏好） / `ImgProtocol`（"gpt"|"xai"|"modelscope"，图片生成协议分支，仅 Image 模式使用） / `ImgSizes`（`[]string`，图片模型自定义尺寸列表如 `"1024x1024"`，omitempty，空=回退内置默认） / `NIMOver`（per-model NIM 限速覆盖，指针类型） / `Protocols`（`[]string`，`yaml/json:"protocols,omitempty"`，记录该模型经多协议探测证实支持的协议集合；合法值 `ProtocolOpenAICompat`="openai-compat" / `ProtocolOpenAIResponses`="openai-responses" / `ProtocolAnthropic`="anthropic" / `ProtocolGoogle`="google"；空/nil 表示未探测或探测全失败） |
| `Provider` | types.go:74-96 | `ID`/`Name`/`Prefix`/`BaseURL`/`APIType`/`IsActive`/`Keys`/`Models`/`RotationStrategy`/`StickyLimit`/`InjectStreamOpts`/`NormalizeStreamChunks`/`NIMConfig`/`HardLimit`/`UseProxy`/`StreamTTFBTimeoutSec`/`StreamIdleTimeoutSec`（F-02 流式双超时 per-provider 覆盖，`*int` nil=默认 120s/300s、≤0=禁用，`UpdateProvider` 显式合并）等 |
| `HardLimitSettings` | types.go | `RPMEnabled` / `RPM` / `TPMEnabled` / `TPM`（站点级滑动 60s 窗口 RPM/TPM 限流配置） |
| `ModelNIMOverride` | types.go:44-48 | per-model NIM 限速覆盖（`Enabled`、`RequestCountPerKey`、`MinIntervalMs`），为 nil 时使用标准轮转 |
| `NIMSettings` | types.go:121-126 | `RequestCountPerKey` / `MinIntervalMs` / `CooldownLadderMin` / `MaxConcurrent` |
| `Combo` | types.go:142-149 | `ID` / `Name` / `Strategy` / `Models` / `Disabled` / `DisabledModels` |
| `QuickSlot` | types.go:152-160 | `ID` / `Name` / `Models` / `Disabled` / `DisabledModels` / `Order` / `SelectedIndex`。`SelectedIndex` 无 `omitempty`——0 值也会落盘/回传，保证选中第 1 个模型（index 0）在前端 round-trip 后不丢失 |
| `SecurityConfig` | types.go:163-167 | `PasswordEnabled` / `PasswordEncrypted` / `EncryptionKey` |
| `ServerConfig` | types.go:175-180 | `ReadTimeoutSec` / `WriteTimeoutSec` / `IdleTimeoutSec` / `UpstreamTimeoutSec` |
| `ProxyConfig` | types.go:184-188 | `Enabled` / `Host` / `Port` |
| `DownloadConfig` | types.go:191-201 | `Enabled` / `DefaultDir` / `YtDlpPath` / `FfmpegPath` / `ConcurrentFragments` / `MaxConcurrent` / `UseProxy`（替代旧 `Proxy` 字符串，引用全局上游代理）/ `BrowserCookies` / `CookiesPath` |
| `ArchiveConfig` | types.go（2026-08-06 新增，`Config.Archive`，`yaml/json:"archive,omitempty"`） | `SevenZipPath` / `RarPath` / `TempDir`——全可选：空工具路径运行时回退 `SEVENZIP_PATH`/`RAR_PATH` env → PATH；缺失工具不阻塞启动，只禁用对应归档能力。`TempDir` 空→`{configDir}/archives`（`config/paths.go::ResolveArchiveTempDir`），相对拼 configDir，绝对原样 |
| `AssistantConfig` | types.go（2026-12-25 基座重构，`Config.Assistant`，`yaml/json:"assistant,omitempty"`） | `ExposureStrategy` / `ApprovalPolicy` / `MaxSteps` / `Actions []AssistantAction` / `Presets []AssistantPreset`——旧桌面小精灵字段 `model`/`enabled`/`debug` 已移入 `persistence.go::deprecatedFieldPaths` 自动迁移剥离 |
| `PetConfig` | types.go（2026-12-25 新增，`Config.Pet`，`yaml/json:"pet,omitempty"`） | `Enabled`（默认 false）/ `Visible *bool`（默认 true）/ `OutsideWindow`（默认 false）/ `PetID`（默认 `builtin-tinylab`）/ `Size`（60..360，默认 180）/ `Anchor *PetAnchor`（屏幕脚底中心点 `{x,y}`）/ `CustomPets []CustomPet`（单图或 `.codex-pet` 精灵元数据）；`FinalizePetConfig` 归一缺省/越界值；PATCH 走 presence-aware `petPatch` 与 `PATCH /api/pet/config`，运行时动画状态不落盘 `state.yaml` |
| `ShortcutBinding` | types.go:248-257 | 一个用户覆盖的键盘绑定：`Key`（必填，如 `F6`/`Enter`/`m`/` ` — space）/ `CtrlOrCmd`（平台无关修饰，macOS 时 match `metaKey`，其它平台 match `ctrlKey`）/ `Alt` / `Shift`（均 `omitempty`）。仅记录被覆盖的项；与系统预设相等的绑定不写入磁盘 |
| `ShortcutsConfig` | types.go:263 | `map[string]ShortcutBinding`，键为 action ID（如 `global.goto-usage`、`pg.send-message`、`gallery.toggle-split`），值为 `ShortcutBinding`。空（非 nil）map = 无覆盖；`finalizeConfig` 把 nil 归一为空 map 以保证 JSON 输出 `{}` 而非 `null` |
| `GalleryExcludeConfig` | types.go | `Enabled` / `Scope`（`all`/`head`/`tail`）/ `Count`（1..100000，默认 10）：控制 Gallery Hash 排除开关与包级切片扫描范围；常量 `GalleryExcludeScopeAll`/`Head`/`Tail`、`DefaultGalleryExcludeCount=10` |
| `Config` | types.go:266-281 | 顶层：上述所有子结构 + `Port` / `ConsoleLogMaxLines` / `UsageRingSize` / `EnablePlayground` / `QuickSlotOnly`（`bool`，`yaml/json:"quickSlotOnly"`，控制 `/v1/models` 仅返回 QuickSlot 模型）/ `Providers` / `Combos` / `QuickSlots` / `Shortcuts`（`ShortcutsConfig`，`yaml/json:"shortcuts,omitempty"`，仅存用户覆盖；未出现该段时回退前端系统预设）/ `Archive`（`ArchiveConfig`，`yaml/json:"archive,omitempty"`，2026-08-06 新增，见上表行）/ `Assistant`（`AssistantConfig`，`yaml/json:"assistant,omitempty"`，2026-08-19 新增，见上表行）/ `GalleryExclude`（`GalleryExcludeConfig`，`yaml/json:"galleryExclude,omitempty"`，2026-11-20 新增，见上表行） |

**`ModelDef` 的双重反序列化：** 为兼容旧配置，`ModelDef` 同时支持标量字符串与映射节点——`UnmarshalYAML`（types.go:38-51）遇到 `ScalarNode` 时把值赋给 `ID`、`QuotaType` 留空；`UnmarshalJSON`（types.go:54-71）对以 `"` 开头的字节流按字符串解析，否则按对象解析。

**`Provider` 方法：**

- `IsNIM()`（types.go:102-107）：`APIType=="nim"` 或 `BaseURL` 含 “nvidia”（小写）时为真——保证 misconfigured apiType 不会静默绕过 NIM 节流。
- `IsGeminiOpenAICompat()`（types.go:113-117）：`BaseURL` 含 “generativelanguage.googleapis.com” **且** 含 “/openai” 时为真，用于判定需要 thought_signature 处理的 Gemini OpenAI 兼容端点。

**协议合法值常量与探测校验：** `config` 包定义三协议合法值常量 `ProtocolOpenAICompat`="openai-compat" / `ProtocolOpenAIResponses`="openai-responses" / `ProtocolAnthropic`="anthropic"（types.go:31-37），供单协议探测（`api/probe_common.go` 的 `probeEndpoint` 通用函数 + `probeOpenAICompat`/`probeOpenAIResponses`/`probeAnthropic` 薄封装，`api/probe_model.go` 的 `testProviderModelProto` handler 按 `proto` 参数分发）+ 前端串行调用三次实现三协议探测，以及 `ModelDef.Protocols` 字段使用。`validate.go` 新增 `validateModelDef(p, m)`（10-42 区）+ `validProtocols` 集合（9），在 `validateProviders` 遍历 `p.Models` 时对每个模型的 `Protocols` 值做合法性告警（未知协议值仅 `os.Stderr` 告警，不阻断 Save）。

`config.go` 为本包文档注释文件（config.go:1-11），说明各文件职责，无导出符号。

## 5. internal/config — 默认值与回填（defaults.go）

### 5.1 ServerConfig 默认值

- `DefaultServerConfig()`（defaults.go:11-18）：`ReadTimeoutSec=300`、`WriteTimeoutSec=300`、`IdleTimeoutSec=120`、`UpstreamTimeoutSec=300`。
- `FinalizeServerConfig(s)`（defaults.go:22-36）：对零值字段逐一回填默认，供“部分 server 块”（如设置 PATCH）保持合理值。

### 5.2 顶层默认配置

`DefaultConfig()`（defaults.go:39-64）返回：

- `Port=20128`，`ConsoleLogMaxLines=200`，`UsageRingSize=500`；
- `Rotation`：`Strategy="fill-first"`、`StickyLimit=3`、`MaxRetries=5`、`RetryDelaySec=5`、`BackoffMaxSec=300`、`StatePersist=true`、`StatePath="state.yaml"`；
- `EnablePlayground=true`；
- `Providers`/`Combos`/`QuickSlots` 为空切片（非 nil）；
- `Server=DefaultServerConfig()`；
- `Download`：`Enabled=true`、`ConcurrentFragments=4`、`MaxConcurrent=3`；
- `GalleryExclude`：`Enabled=true`、`Scope="tail"`、`Count=10`。

### 5.3 finalizeConfig 回填逻辑（defaults.go:69-146）

`finalizeConfig(cfg, raw)` 在 `Load` 解析后就地回填（`raw` 为原始 YAML 字节）：

- **端口 / 日志行数 / ring 大小归零回填**（70-78）：`Port=20128`、`ConsoleLogMaxLines=200`、`UsageRingSize=500`。
- **`enablePlayground` 字节级探测**（82-84）：仅当 `raw` 中**不含**字面量 “enablePlayground” 时才默认 `true`——避免旧配置零值（false）静默隐藏 playground。
- **`galleryExclude` 字节级探测 + 范围归一化**（`FinalizeGalleryExcludeConfig`）：当 `raw` 中**不含** `"galleryExclude"` 时回填 `Enabled=true`（老 `config.yaml` 无该段也能零报错启动并默认开启，用户显式 `enabled: false` 原样保留）；`Scope` 非 `all`/`head`/`tail` 时归一为 `"tail"`，`Count<=0` 回填 `10`、`>100000` 钳位至 `100000`。
- **`state_persist` 字节级探测**（87-89）：仅当 `StatePersist==false` **且** `raw` 不含 “state_persist” 时回填 `true`，防止用户显式 `false` 被覆盖。
- **`state_path` 空值回填**（90-92）：空则置 “state.yaml”。
- **server 超时回填**（95）：调 `FinalizeServerConfig(&cfg.Server)`。
- **模型 QuotaType 默认（defaults.go:96-102）：** 空 `QuotaType` 填 “limited”。
- **`validateProviders`（defaults.go:103）：** 尾调用校验（仅告警，见第 7 节）。
- **Download 区段探测（110-123）：** 仅当 `raw` 中**不存在** `download:` 段时才默认 `Enabled=true`；存在则尊重用户（含显式 `false`）。`ConcurrentFragments`/`MaxConcurrent` 零值填 4/3；`DefaultDir` 空时取用户主目录下的 “Downloads”。
- **Security 一致性归一化（2026-07-31 新增）：** 在 API Key 解密之前，检查 `PasswordEnabled=true` 但 `PasswordEncrypted==""` 或 `EncryptionKey==""` 的不一致状态（如用户开启密码但未设密码、或手动编辑 config.yaml），归一化为 `PasswordEnabled=false` 并输出 stderr 告警。另在保护关闭时检测是否存在 `enc:`-前缀的 API Key（此时无法解密），输出告警。
- **API Key 解密（130-144）：** 仅当 `Security.PasswordEnabled && EncryptionKey!=""` 时，遍历所有 provider/key，对以 “enc:” 前缀的 key 调 `Decrypt` 就地还原明文（内存态保持明文，见第 17 节）。

## 6. internal/config — 原子持久化（persistence.go）

### 6.1 Load（persistence.go:28-77）

1. **主路径优先（31-49）：** 先读 `path`。若 `path` **不存在或无法解析**（含 read 失败），立即把 `path+".tmp"` 作为恢复源尝试——**不比较 mtime**：一条比 `.tmp` 更“新”但已损坏的 `path`（如 AtomicWrite 直写回退途中崩溃截断）绝不能导致完整的 `.tmp` 副本被当作过期残留删除（2026-08-03 审计修复，旧逻辑按 mtime 直接删 `.tmp`）。`path` 不存在且无 `.tmp` 时走首跑生成（DefaultConfig + Save）。
2. **`.tmp` 应用优先级（tryRecoverFromTmp，91-134）：** ① `os.Rename(tmp→path)`；② 失败则 `os.WriteFile(path, tmpData)` 直接覆盖（成功后删 `.tmp`）；③ 再失败则直接解析 `tmpData` 并返回（`.tmp` 保留供下次重启重试）。①② 成功后按正常严格解码路径（含 deprecated 字段迁移）重新读取 `path`。
3. **路径成功加载后的清理（65-75）：** `path` 加载成功即删除残留 `.tmp`——**除非 `.tmp` 比 `path` 新**：此时 `.tmp` 持有上次 rename 与直写双失败的 pending 保存，优先应用之；否则为直写回退成功后的冗余副本（内容与 path 相同）或废弃残留，删除。`.tmp` 仅在从 `path` 成功加载后才被删除。
4. **严格解码（52-59）：** `yaml.NewDecoder` + `KnownFields(true)`，未知字段报错；成功则 `finalizeConfig` 回填。

### 6.2 Save（persistence.go:234-247）

1. **Key 加密副本（235-242）：** 若 `PasswordEnabled && EncryptionKey!=""`，`marshalCfg = encryptKeysCopy(cfg)`（内存态不变，落盘态加密，见第 17 节）；**加密失败返回 error，Save 拒绝落盘**——绝不静默把明文 key 写进 config.yaml（2026-08-03 审计修复）。
2. **委托 fsutil.AtomicWrite（243-249）：** `yaml.Marshal` 后调用 `fsutil.AtomicWrite(path, data, 0600)`，内部执行确定性 `.tmp` + `os.Rename` 原子写，失败回退直写；**`.tmp` 在两种回退结局下都保留**（直写非原子，崩溃可能损坏 path 而 `.tmp` 仍完整），下次 `Load` 应用或成功加载后清理。

**原子写契约：** 正常路径 `tmp → rename → path`；锁冲突下 `.tmp` 不丢、留待下次 `Load` 恢复。config 与 state 的 Save 共用 `fsutil.AtomicWrite` 同一 `.tmp + rename + 直写回退` 契约，但**错误处理语义不同**（见第 20 节 #4）。


## 7. internal/config — 校验（validate.go）

`validateProviders(cfg)`（validate.go:10-42）为 **best-effort 校验，仅向 `os.Stderr` 写 warning，永不阻断 Save**：

- **provider 级：** 空 `ID`（14-17）、空 `Prefix`（18-21）、**重复 `Prefix`**（22-25）、`BaseURL` 非 `http://`/`https://`（27-29）均告警；`APIType` 仅允许 `{"openai","anthropic","nim",""}`，否则告警（30-32）。
- **combo 级：** 对每个 combo model 调 `splitModel`（validate.go:44-52，按首个 `/` 切分），若不含 “prefix/model” 格式则告警（34-40）。

注意：重复 `Prefix` 仅是**告警**（skip warning），不修不阻断——存在路由歧义风险（见第 20 节 #9）。该校验无独立单测（见第 21 节）。

**端口范围校验：** `validatePort(port int) error`（validate.go:18）检查 `port` 在 1-65535 范围内，否则返回 error；在 `finalizeConfig`（defaults.go:75）填默认端口后调用，失败时仅 `fmt.Fprintf(os.Stderr, ...)` 告警，不阻断启动（与 `validateProviders` 一致的 best-effort 风格）。

**废弃字段向后兼容：** `config.yaml` 用 `yaml.NewDecoder` + `dec.KnownFields(true)` strict 解析（persistence.go:65），目的是捕获字段拼写错误（如 `baseURL` 写成 `baseurl`），而非拒绝历史遗留字段。当字段被删除时采用 **Pattern B（auto-migrate strip）**：将已删除字段路径加入 `deprecatedFieldPaths`（persistence.go:87-93），`decodeConfig` 在 strict 解析失败时 lenient-decode 为 `map[string]any`、`stripPaths` 移除已废弃路径、re-marshal 后 strict 重新解析；成功则标记 `migrated=true` 由调用方 `Save` 回写清理后的 config。未匹配任何 deprecated 路径的 strict 失败（如拼写错误 `portt`）原样返回，保留拼写检测契约。当前已注册的废弃路径：`{"download","proxy"}`（download 代理字段被 `UseProxy` 替代）、`{"monitor"}`（MonitorConfig 随 terminal/monitor 功能整体移除）。回归测试见 `internal/config/strict_test.go`。

## 8. internal/config — AES-GCM 加密（crypto.go）

- **`GenerateKey()`（crypto.go:13-19）：** 生成 32 字节随机数，base64 编码为字符串（即 AES-256 密钥材料）。
- **`Encrypt(keyBase64, plaintext)`（crypto.go:21-40）：** base64 解码密钥 → `aes.NewCipher` → `cipher.NewGCM` → 生成 12 字节随机 nonce → `gcm.Seal(nonce, nonce, plaintext, nil)`（nonce 前置）→ base64 编码输出。
- **`Decrypt(keyBase64, ciphertextBase64)`（crypto.go:42-69）：** 解码后校验长度 ≥ `NonceSize()`，切出 nonce 与密文，`gcm.Open` 还原明文；长度不足返回 “ciphertext too short”。
- **`encryptKeysCopy(cfg)`（crypto.go:77-96）：** **深拷贝** `cfg`（含 `Providers`/`Keys` 切片），对非空且未带 “enc:” 前缀的 `Key` 调 `Encrypt` 并加 “enc:” 前缀；**原 `cfg` 不修改**（内存态 key 保持明文）。**任一 key 加密失败（如 `EncryptionKey` 损坏）即返回 error，`Save` 拒绝落盘**——绝不静默把明文 API Key 写进 config.yaml（2026-08-03 审计修复）。

**加密密钥存储的现实：** `SecurityConfig.EncryptionKey`（types.go:153）是**明文 base64 字符串，与密码、API Key 同文件存储 config.yaml**。无 KDF、无 OS keystore（`GenerateKey` 仅随机 + base64）。因此该机制的防护目标是“防止 config.yaml 被意外读取/备份时泄露明文 API Key”，**而非**抵御任何能读取 config.yaml 的人（见第 17、20 节）。

**AnySearch 明文范围（2026-08-03 明确）：** `AnySearchConfig.APIKey`（types.go:303-306）为**明文存储于 config.yaml**——key-at-rest 加密（`encryptKeysCopy`）只覆盖 `Provider.Keys`，**不覆盖** AnySearch 的 key，也不覆盖下载 cookies（`DownloadConfig.BrowserCookies`/`CookiesPath` 指向的 cookies.txt 文件）。这是当前有意的边界（加密仅针对上游 provider 凭据）；本次仅记录范围，未扩展加密。

## 9. internal/registry — Registry 与双锁模型（registry.go）

```go
type Registry struct {
    cfgMu   sync.RWMutex        // 外层锁：保护 config
    config  *config.Config
    stateMu sync.RWMutex        // 内层锁：保护 states map
    states  map[string]*KeyRuntimeState
}
```

- **`New(cfg)`（registry.go:19-26）：** 建 `states` map 并立即 `reloadStatesLocked()` 初始化。
- **`reloadStatesLocked()`（registry.go:28-54）：** **调用方已持 `cfgMu`**，只取 `stateMu`（29 注释）。按 `providerID/keyID` 重建 `newStates`：既有 key **复用原 `*KeyRuntimeState` 指针**（保留冷却/锁定/退避/NIM 计数），新 key 分配空状态（`ModelLocks`/`ModelStatus`/`ModelErrors` 三个空 map），消失 key 自然丢弃。最后整体替换 `r.states`。
- **`stateKey(providerID, keyID)`（registry.go:56-58）：** 返回 `"providerID/keyID"`（注意用 `/`，与 state.yaml 的 `::` 分隔不同）。
- **`Config()`（registry.go:61-65）：** 在 `cfgMu.RLock` 下返回 `*r.config` 的**值副本**。**这是所有运行时配置读取的唯一入口**——`deps.cfg`（`*config.Config` 指针字段）已从 `api/router.go` 中移除，`api/download.go`、`api/monitor.go`、`api/router.go` 的 `securityHeaders` 等全部改走 `rt.reg.Config()` 快照，避免 reload 后读取到 stale 指针。
- **`Reload(cfg)`（registry.go:68-73）：** 取 `cfgMu.Lock` → 替换 `config` → `reloadStatesLocked()`（指针复用）。

**双锁纪律：** `cfgMu` 为外层、`stateMu` 为内层；CRUD 在 `cfgMu` 下、做 key-state 簿记时才再取 `stateMu`（如 providers.go:61-62、keys.go:37-43）。**锁顺序不可逆**（先 `cfgMu` 后 `stateMu`），否则存在死锁风险。

## 10. internal/registry — CRUD

各 CRUD 文件统一遵循“读用 `cfgMu.RLock` 返回副本、写用 `cfgMu.Lock` 改、必要时在 `cfgMu` 下再取 `stateMu` 做 key-state 簿记”。

| 文件 | 主要方法 | 行为要点 |
|---|---|---|
| `providers.go` | `ListProviders`(11-17)、`HasProvider`(20-29)、`GetProvider`(31-41)、`GetProviderByPrefix`(44-54)、`AddProvider`(56-70)、`UpdateProvider`(74-97)、`DeleteProvider`(99-116)、`UpdateProviderStrategy`(119-130)、`ReorderProvider`(133-168) | `AddProvider` 为每个 key 初始化 `KeyRuntimeState`（61-69）；`UpdateProvider` **仅更新标量字段**（含 `AllowPrivateNetwork` 写回，2026-08-22），**不触碰 Keys/Models**（注释 92-93）；`DeleteProvider` 在 `stateMu` 下清理该 provider 全部 key 的 state（103-107）；`ReorderProvider` 按避让/插值规则调整指定 provider 在列表中的索引。读返回副本（35-38、49-52） |
| `keys.go` | `HasKey`(12-26)、`AddKey`(28-48)、`DeleteKey`(50-71)、`UpdateKey`(73-93) | `AddKey`/`DeleteKey` 在 `cfgMu` 下再取 `stateMu` 增删 state（37-43、62-64）；`UpdateKey` 采用 partial update 语义：`Name`/`Priority`/`IsActive` 始终覆盖，`Key`/`Account` 仅在 `updates.Key != ""` 时覆盖（防止 UI 切换开关意外清空明文 API Key），不动运行时状态 |
| `models.go` | `ListModels`(6-17)、`AddModel`(20-36)、`DeleteModel`(39-56)、`UpdateModelQuotaType`(59-75)、`UpdateModelAlias`(86-113)、`UpdateModelNote`(117-135)、`UpdateModelNIMOverride`(136-151)、`UpdateModelKind`、`UpdateModelImgProtocol`、`ResolveModelAlias`(156-168)、`GetModelByAliasOrID`(173-185)、`ResolveModelAliasByID`(278-296) | `sanitizeAlias` 前缀自动剥离；`AddModel` 去重 + 别名冲突检查与前缀自动剥离；`UpdateModelQuotaType` 改模型 `QuotaType`；`UpdateModelAlias` 别名唯一性校验 + 前缀自动剥离；`UpdateModelKind`/`UpdateModelImgProtocol` 改模型 `Kind`/`ImgProtocol`；`ResolveModelAlias` 按别名查找真实 ID（具备容错剥离匹配）；`GetModelByAliasOrID` 按别名或 ID 查找 ModelDef；`ResolveModelAliasByID` 反向查找：给定 provider Name + model ID，返回 alias（供 quota bar、console log 显示用） |
| `combos.go` | `ListCombos`(7-13)、`GetComboByName`(15-25)、`HasCombo`(28-37)、`AddCombo`(39-43)、`UpdateCombo`(45-59)、`DeleteCombo`(61-71) | 全在 `cfgMu` 下；`UpdateCombo` 改 `Name/Strategy/Models/Disabled/DisabledModels`（combo 运行时状态由 combo 包自管，不经此处） |
| `quickslots.go` | `ListQuickSlots`(7-13)、`GetQuickSlotByName`(16-26)、`GetQuickSlot`(29-39)、`HasQuickSlot`(42-51)、`AddQuickSlot`(53-57)、`UpdateQuickSlot`(59-74)、`DeleteQuickSlot`(76-86) | `sanitizeQuickSlotModels` 自动化简 `prefix/prefix/model` 重复条目；`UpdateQuickSlot` 改 `Name/Models/Disabled/DisabledModels/Order/SelectedIndex` |

**簿记约定：** 任何会改变 `states` map 键集的写操作（Add/Delete provider、Add/Delete key）都在持 `cfgMu` 期间取 `stateMu` 同步增删 state，保证 `config.Providers` 与 `states` 键集一致。

## 11. internal/registry — 运行时状态归属（state.go）与 internal/keystate（类型）

```go
type KeyRuntimeState struct {
    mu           sync.Mutex
    BackoffLevel int
    ModelLocks   map[string]time.Time
    ModelStatus  map[string]string
    ModelErrors  map[string]string
    LastUsedAt   time.Time
    ConsecCount  int
    RotatedAt    time.Time
    ModelQuotas  map[string]*QuotaInfo
    InFlight     int
    // NIM 专用
    NIMRequestCount  int
    NIMLastSendTime  time.Time
    NIMCooldownLevel int
    NIMLast429Time   time.Time
}
```

- **`QuotaInfo`（keystate/state.go）：** `ModelLimit`/`ModelRemaining`/`GlobalLimit`/`GlobalRemaining`/`LastUpdated`，由 `UpdateQuota`/`GetQuota` 维护（方法随类型迁至 keystate）。
- **`KeyRuntimeState`（keystate/state.go）：** per-key 运行时状态**类型定义 + 自带锁纯方法**（`IncInFlight`/`DecInFlight`/`GetInFlight`/`Lock`/`Unlock`/`UpdateQuota`/`GetQuota`）已于 2026-07-25 从 `registry/state.go` 迁至 `internal/keystate`。**仅 `ModelLocks`/`ModelStatus`/`ModelErrors` 三个 map 在新建时初始化为空 map**（registry.go:50-54、providers.go:65-69、keys.go:38-42）；`ModelQuotas` 懒初始化。**这是 rotation 模块所可变的结构**（rotation-architecture.md §3.3）；rotation 经 `KeyStateProvider` 接口（selector.go）取得 `*keystate.KeyRuntimeState` 指针。
- **InFlight 计数（keystate/state.go:53-66）：** `IncInFlight` 加锁自增；`DecInFlight` 加锁自减并**钳制在 0**（57-63）；`GetInFlight` 加锁读。三者各自加锁，故可独立调用，但不可对**同一** state 在外部已加锁后再次调用（非可重入，见下）。**方法随类型定义迁至 keystate 包。**
- **`Lock`/`Unlock`（keystate/state.go:68-72）：** **直接暴露 `mu` 的加锁/解锁**，注释为"acquires/releases the state's mutex"。**该锁非可重入**（普通 `sync.Mutex`），外部已 `Lock()` 后再调用 `IncInFlight`/`DecInFlight`/`GetInFlight`/`UpdateQuota`/`GetQuota` 会死锁——测试 `TestGetKeyStateNil` 专门注释提醒（crud_test.go:247）。**方法随类型定义迁至 keystate 包。**
- **`GetKeyState`（registry/state.go:13-17）：** 在 `stateMu.RLock` 下返回 `*keystate.KeyRuntimeState`（存在的**活指针**）。
- **`SnapshotKeyStates`（registry/state.go:63-74）：** `stateMu.RLock` 下遍历 `states`，调 `snapshotKeyState` 并把 key 由 `"a/b"` 经 `convertKey`（registry/state.go:107-109）转为 `"a::b"`。
- **`snapshotKeyState`（registry/state.go:76-102）：** 先 `ks.Lock()` 再拷贝——**刻意排除** `ModelErrors`、`InFlight`、`ModelQuotas`（只拷 `BackoffLevel`/`RotatedAt`/`ConsecCount`/`LastUsedAt`/NIM 四字段/`ModelLocks`/`ModelStatus`）。**2026-07-31 增补：** 现额外持久化一个 *derived* `ExhaustedModelLimits` map（model→ModelLimit，仅含 `ModelQuotas` 中 `ModelLimit>0 && ModelRemaining==0` 的条目）。`ModelQuotas` 本身仍不持久化全量，仅 exhausted 子集的 limit 值被快照。
- **`RestoreKeyState`（registry/state.go:113-146）：** 取活指针 → `Lock` → 字段回填（不含 `ModelErrors`/`InFlight`/`ModelQuotas`——但**2026-07-31 增补**：现恢复 `ExhaustedModelLimits` 条目进 `ModelQuotas`（`Remaining=0`），仅当 `state.ModelQuotas[m]==nil` 时不覆盖实时探测数据）；key 不存在返回 error。
- **`UpdateQuota`/`GetQuota`（keystate/state.go:74-95）：** 加锁写/读 `ModelQuotas[model]`。**方法随类型定义迁至 keystate 包。**
- **`ResetAllCooldowns`（registry/state.go:151-164）：** `stateMu.RLock` 下遍历所有 state，逐一 `Lock` 后清空 `ModelLocks`/`ModelStatus`/`ModelErrors`、`BackoffLevel=0`、`NIMCooldownLevel=0`、`NIMLast429Time=零值`；**不动** `LastUsedAt`/`ConsecCount`/`RotatedAt`/`InFlight`/NIM 计数（`NIMRequestCount`/`NIMLastSendTime` 保留）。

## 12. internal/registry — Reload/merge 语义

`Reload(cfg)`（registry.go:68-73）→ `reloadStatesLocked()`（registry.go:28-54）执行 merge：

- **present key（仍存在）：** 复用原 `*KeyRuntimeState` 指针 → 冷却/锁定/退避/NIM 计数**全部保留**（40-42）。
- **new key（新增）：** 分配全新空状态（45-49）。
- **absent key（已删除）：** 自然不进入 `newStates` → 丢弃（53 整体替换）。

**merge 契约 = `KeyRuntimeState` 指针稳定性：** 只要 key 在 reload 前后都以相同 `providerID/keyID` 存在，rotation 等模块持有的指针就持续有效，且不丢失运行时记账。该契约由 `TestReload_MergesStates` 验证（reload_merge_test.go:13-83：k1 冷却保留、k2 删除后 state 消失、k3 新增为空白状态）。

## 13. internal/state — Snapshot 格式与版本（state.go）

- **`CurrentVersion=1`（state.go:11-14）：** 快照格式版本常量。
- **`Snapshot`（state.go:17-26）：** 顶层结构 `Version`/`SavedAt`/`Keys map[string]*KeySnapshot`/`Combos map[string]*ComboSnapshot`/`Probes map[string]*ProbeRecord`（`probes` 为本次新增，yaml tag `probes,omitempty`，记录每 (provider,model) 的最近多协议探测明细）。
- **`KeySnapshot`（state.go:25-38）：** 持久化子集——`BackoffLevel`/`ModelLocks`/`ModelStatus`/`RotatedAt`/`ConsecCount`/`LastUsedAt`/NIM 四字段 + **`ExhaustedModelLimits map[string]int`（yaml `exhausted_model_limits,omitempty`，2026-07-31 新增）**；**不含** `ModelErrors`/`InFlight`/`ModelQuotas`（全量 `ModelQuotas` 仍不持久化，仅 exhausted 子集的 limit 经由 `ExhaustedModelLimits` 持久化）。
- **`ComboSnapshot`（state.go:41-44）：** `Index`/`ConsecCount`。
- **`ProbeDetail`（state.go:29-37）：** 单协议探测结果的持久化子集——`Ok`/`Status`/`LatencyMs`/`Error`/`LastAt`。
- **`ProbeRecord`（state.go:38-49）：** 单模型跨协议探测聚合——`ProviderID`/`ModelID` + 四段 `ProbeDetail`（`OpenAICompat`/`OpenAIResponses`/`Anthropic`/`Google`，yaml tag `openai_compat`/`openai_responses`/`anthropic`/`google`）+ `Protocols`（`[]string` 汇总）+ `LastProbeAt`。`state.yaml` 中的 `probes` map **只持久化精简明细**（不含请求/响应 body）。
- **`Load`（state.go:48-71）：** 文件不存在返回空快照（`CurrentVersion` + 空 map，不报错）；存在则**宽松** `yaml.Unmarshal`（61），缺 `Keys`/`Combos` 时补空 map（64-69）。
- **`Save`（state.go:79-96）：** `yaml.Marshal` → 委托 `fsutil.AtomicWrite(path, data, 0600)`（确定性 `.tmp` + `os.Rename` → 失败回退直写 → 再失败返回 error 但保留 `.tmp`）。与 config.Save 同契约。

**state.yaml 文件格式：** `version` / `saved_at` / `keys`（键为 `providerID::keyID`）/ `combos`（键为 combo ID）。key 用 `::` 分隔，与 registry 内部 `stateKey` 的 `/` 不同（`convertKey`/`Restore` 负责转换）。

## 14. internal/state — Manager 与去抖+回调模式（manager.go）

```go
type Manager struct {
    path   string
    logger *console.Logger

    keySnapshotFn   func() map[string]KeySnapshot
    keyRestoreFn    func(providerID, keyID string, s KeySnapshot) error
    comboSnapshotFn func() map[string]ComboSnapshot
    comboRestoreFn  func(id string, s ComboSnapshot) error

    mu      sync.Mutex
    writeMu sync.Mutex
    pending bool
    timer   *time.Timer
    closed  bool

    debounce      time.Duration // 关键态去抖，默认 500ms
    statsDebounce time.Duration // 统计态去抖（F-08），默认 DefaultStatsDebounce=30s
}
```

- **回调选项（manager.go:36-49）：** `WithKeyStateProvider(snapshotFn, restoreFn)` 与 `WithComboStateProvider(snapshotFn, restoreFn)` 注入四处 func。app.go:164-165 把它们接到 `reg.SnapshotKeyStates`/`reg.RestoreKeyState` 与 `comboRes.SnapshotComboStates`/`comboRes.RestoreComboState`。
- **`NewManager`（manager.go）：** `debounce=500ms`、`statsDebounce=DefaultStatsDebounce`（30s）；`path` 为空则成 **noop**（所有方法安全空转，见 `TestManagerNoop`）。
- **`ScheduleWrite`（manager.go）：** 关键态通道。path 空/`closed` 直接返回；首调（非 pending）时置 `pending=true` 并启 `time.AfterFunc(debounce, flushNow)`——**窗口内多次调用被合并为一次写**。
- **`ScheduleStatsWrite`（manager.go，F-08 新增）：** 统计态通道，与 `ScheduleWrite` 同构（独立 `statsPending`/`statsTimer`，30s 窗口合并），触发 `flushStats`。**两通道定时器互不取消**：统计态去抖进行中不会推迟关键态 500ms 契约，反之亦然；任一 timer 触发都调用同一 `flushNowLocked` 写全量快照（`writeMu` 串行化，不会交叉撕裂）。
- **`flushNow`（manager.go:85-119）：** 取 `mu` 清 `pending`，建 `Snapshot{Version, SavedAt, Keys, Combos}`，通过 `keySnapshotFn`/`comboSnapshotFn` 抽取快照，落 `writeMu` 后调 `Save`；失败仅 `logger.Warn`（**不返回 error**）。
- **`flushNowLocked`（manager.go:122-148）：** 与 `flushNow` 同逻辑但**不经 pending 守卫**，供 `FlushSync` 直接调用。
- **`FlushSync`（manager.go:152-170）：** 停 timer、清 `pending`、调 `flushNowLocked`、置 `closed=true`（幂等，可多次调用）。**用于进程关闭时立即落盘**。
- **`Restore`（manager.go:173-200）：** 对 `snapshot.Keys` 按 `::` `SplitN` 拆出 `providerID`/`keyID`（179），调 `keyRestoreFn`（缺失/失败则 `logger.Debug` 跳过）；对 `Combos` 调 `comboRestoreFn`。

**回调模式打破 import 循环：** `Manager` 只依赖 `func` 签名与 `state.KeySnapshot`/`ComboSnapshot` 类型，**不 import `registry`**（`state.go` 仅依赖标准库与 `yaml.v3`；`console` 由 `manager.go` 导入）。因此依赖方向单向：`registry → state`。`state` 永远不知道具体数据持有者是谁。

## 15. 持久化流

**完整写流：** 运行时状态变更（rotation/combo）→ 上层按变更性质分流：**关键态**（冷却锁/退避/配额锁/NIM 429）触发 `ScheduleWrite()` → 500ms 去抖 → `flushNow`；**统计态**（选 key 计数/队列顺序/NIM 成功计数/combo 索引）触发 `ScheduleStatsWrite()` → 30s 去抖 → `flushStats`（F-08，2026-10-05）。两通道经回调 `SnapshotKeyStates`/`SnapshotComboStates` 抽取同一份全量快照 → `state.Save`（`.tmp` + rename）→ `state.yaml`。

```mermaid
sequenceDiagram
    participant RT as rotation / combo (运行时)
    participant M as state.Manager
    participant CB as 回调 (registry / combo)
    participant IO as state.Save

    RT->>M: ScheduleWrite()
    Note over M: 500ms 内多次调用被合并
    M->>M: timer 触发 flushNow
    M->>CB: keySnapshotFn() / comboSnapshotFn()
    CB-->>M: Snapshot (Keys / Combos 子集)
    M->>IO: Save(path, snapshot)
    IO->>IO: write .tmp(0600) -> rename
    Note over IO: 失败回退直写, 再失败保留 .tmp
    IO-->>M: 落盘 state.yaml
    RT->>M: (关闭) FlushSync()
    M->>IO: flushNowLocked -> Save 立即落盘
```

**config.yaml vs state.yaml 分工：** 前者存**定义 + 全局设置**（providers/keys/models/combos/quickslots/security/proxy/server/download/rotation + port）；后者只存**可持久化的运行时子集**（key 的冷却/锁定/退避/NIM 计数、combo 的轮转索引）。`ModelErrors`/`InFlight`/`ModelQuotas` **两处都不持久化**（snapshotKeyState 排除 + KeySnapshot 无字段）。

**关闭路径：** 进程退出经 `FlushSync` 立即落盘并 `closed=true`——**同时停关键态与统计态两个 pending timer**（F-08），保证两类 debounce 窗口内的待写数据被强制写出（统计态丢失窗口上限 30s，而非"永不落盘"）。

## 16. Reload 流

存在**两条相互独立的恢复路径**：

1. **config 恢复（定义层）：** `config.Load(path)`（persistence.go:21-70）解析 config.yaml → `finalizeConfig` 回填 → `registry.Reload(cfg)`（registry.go:68-73）→ `reloadStatesLocked` 按指针 merge（保留/新建/丢弃）。
2. **state 恢复（运行时层）：** 启动期单独调 `state.Manager.Restore(snapshot)`（manager.go:173-200）读取 `state.yaml`，按 `providerID::keyID` 拆分后调 `keyRestoreFn`/`comboRestoreFn` 回填到 registry/combo 的 live state；**对当前 config 中不存在的 key/combo 静默跳过**（logger.Debug，restore 失败不阻断）。

两条路径解耦：config reload 不读 state.yaml，state restore 不读 config.yaml；二者通过 `providerID::keyID` / combo ID 对齐协调，缺失项跳过即可。

## 17. 加密流

```mermaid
flowchart LR
    G["GenerateKey (crypto.go:13)"] -->|"32字节随机 base64"| EK["SecurityConfig.EncryptionKey (config.yaml 明文)"]
    subgraph SAVE["Save 时"]
        K["内存明文 Key"] --> EC["encryptKeysCopy (crypto.go:74)"]
        EK --> EC
        EC -->|"enc: + AES-256-GCM"| W["落盘 enc: 前缀"]
    end
    subgraph LOAD["Load 时"]
        R["读 enc: 前缀"] --> D["finalizeConfig Decrypt (defaults.go:130-144)"]
        EK --> D
        D -->|"内存恢复明文"| M2["内存明文 Key"]
    end
```

- **密钥生成与存储：** `GenerateKey` 产出 32 字节随机 base64 串，存入 `SecurityConfig.EncryptionKey`（明文，与密码/key 同文件，无 KDF/keystore）。
- **Save（crypto.go:74-91 + persistence.go:81-83）：** `encryptKeysCopy` 深拷贝并对每个 key 加 `enc:` 前缀；**原内存态 key 保持明文**。
- **Load（defaults.go:130-144）：** `finalizeConfig` 在 `PasswordEnabled && EncryptionKey!=""` 时，对 `enc:` 前缀 key 调 `Decrypt` 原地还原明文。
- **双重门控：** `Security.PasswordEnabled` 同时控制管理员登录密码 **与** key-at-rest 加密（两者都依赖同一 `EncryptionKey`）。
- **共址风险：** 加密密钥 `EncryptionKey` 以明文 base64 与受它保护的明文（解密后）/密文（加密后）API Key **同文件存储**——能读到 config.yaml 的人即可解密任何 `enc:` key。该机制仅防“明文 key 被直接读取/备份泄露”，并非强访问控制（见第 20 节 #7）。
- **会话 cookie 加固：** `setSessionCookie`（`api/auth.go:164-174`）与登出 cookie（`api/auth.go:151-162`）已设置 `Secure: true`（与 `HttpOnly`、`SameSite=Strict` 配合），`MaxAge` 从 `86400*30`（30 天）改为 `int(sessionMaxAge.Seconds())`（24h），与服务端 `sessionMaxAge` 一致，防止过期 cookie 被重放。

**AnySearch/下载凭据不在加密范围内（2026-08-03 明确）：** 第 8 节所述 key-at-rest 加密仅覆盖 `Provider.Keys`；`AnySearchConfig.APIKey` 及下载 cookies（`DownloadConfig.BrowserCookies` 或 `CookiesPath` 指向的 cookies.txt）均以**明文**存储/使用。本次审计仅记录该边界，未扩展加密。

## 17a. jethub 存储节（2026-10-01 新增，P1）

Free Hub（Jet Hub 移植，`internal/jethub`，见 PROJECT_MAP §13n）在三层归属之外引入一个**独立自管**的存储位，不占用 config.yaml 自有字段、也不进 state.yaml：

| 资产 | 位置 | 形态 | 归属 |
|---|---|---|---|
| 账号凭据（access token / refresh token / DPoP JWK…） | `{configDir}/jethub/credentials.json` | `{"enc":"<base64 AES-256-GCM 全量凭据 JSON>"}` 信封（`config.Encrypt/Decrypt` 同源），密钥 = `Security.EncryptionKey` | `internal/jethub/manager.go`（`loadCredentials`/`saveCredentialsLocked`） |
| 账号索引/昵称/启停/模型黑名单/前缀映射 | `{configDir}/jethub/accounts.json` | 明文 JSON（`fsutil.AtomicWrite` 原子写，非敏感） | 同上（`loadAccounts`/`saveAccountsLocked`） |
| 桥接 Provider（`ID=jethub-{provider}`、`APIType="jethub"`、Keys=启用账号×1） | config.yaml `providers` 段 + registry 内存态 | 标准 `config.Provider`，经 `Bridge.SyncKeys` 全量重建（Delete+Add 保 Keys/Models 同步）后走 `SaveConfigAndReload` 范式持久化 | `internal/jethub/bridge.go`（写侧）+ registry（读侧） |

**目录定位：** `config/paths.go::ResolveJetHubDir(dir, configDir)`——空→`{configDir}/jethub`、相对拼 configDir、绝对原样（与 `ResolveAssistantDir` 同款三段式）。

**边界与语义：**
- 凭据落盘**必须**走 AES-GCM 信封（比原插件明文 JSON 更严格，jethub-migration-plan §10 纪律 3）；`EncryptionKey` 未设置时 `SetCredential` 返回 error 而非静默明文落盘。
- 前缀（`Prefixes[provider]`）是桥接的开关：设置→registry 动态注册；清空/零可用 Key→`DeleteProvider` 移除（存储的前缀保留，重登录后自动重桥接，`RestoreBridges` 启动时重放）。
- 账号→Key 同步是**全量替换**：`SyncKeys` 每次以当前启用账号重建 `Keys`，rotation 侧经 registry 既有 CRUD 语义获得新的 `KeyRuntimeState`（复用 `reloadStatesLocked` 的指针保留逻辑）。
- 加密信任边界与 §17 相同：`EncryptionKey` 明文共址于 config.yaml，只防凭据文件被直接拷走，不防能读 config.yaml 的人。

## 18. 状态模型总览

| 结构体 | 位置 | 用途 |
|---|---|---|
| `RotationConfig` | config/types.go:11-19 | 轮询全局设置 |
| `Key` | config/types.go:22-29 | 单 API key |
| `ModelDef` | config/types.go:32-39 | 模型定义（scalar/mapping 双解）：`ID`、`QuotaType`、`Alias`、`Note`、`Kind`、`ImgProtocol`、`ImgSizes`、`NIMOver` |
| `Provider` | config/types.go:74-96 | 上游端点 + `IsNIM`/`IsGeminiOpenAICompat` |
| `NIMSettings` | config/types.go:121-126 | NIM 参数 |
| `Combo` / `QuickSlot` | config/types.go:129-147 | 组合路由 / 快捷槽 |
| `SecurityConfig` | config/types.go:150-154 | 密码 + `EncryptionKey` |
| `ServerConfig` | config/types.go:175-180 | HTTP 超时 |
| `ProxyConfig` | config/types.go:184-188 | 上游代理 |
| `DownloadConfig` | config/types.go:191-201 | 下载设置 |
| `Config` | config/types.go:204-218 | 顶层结构 |
| `Registry` | registry/registry.go:11-16 | `cfgMu`+`config`+`stateMu`+`states` |
| `QuotaInfo` | registry/state.go:12-18 | per-model 配额快照 |
| `KeyRuntimeState` | registry/state.go:21-45 | per-key 运行时状态（rotation 可变） |
| `Snapshot` | state/state.go:17-26 | 顶层持久化快照（含 `Probes map[string]*ProbeRecord`） |
| `KeySnapshot` | state/state.go:25-38 | key 持久化子集 |
| `ComboSnapshot` | state/state.go:41-44 | combo 持久化子集 |
| `ProbeDetail` | state/state.go:29-37 | 单协议探测明细：Ok/Status/LatencyMs/Error/LastAt |
| `ProbeRecord` | state/state.go:38-49 | 单模型三协议探测聚合：OpenAICompat/OpenAIResponses/Anthropic 三段 + Protocols + LastProbeAt |
| `Manager` | state/manager.go:14-30 | 去抖 + 回调 + 双锁 |
| `ManagerOption` | state/manager.go:33 | `func(*Manager)` 配置项 |

## 19. 并发模型

- **config：无自有锁。** `config` 全包不持有 `sync.Mutex`；`encryptKeysCopy`（crypto.go:74-91）通过**深拷贝**保证 Save 不修改调用方的 `cfg`。配置读写串行化由调用方（app 启动、`Reload` 路径）负责。
- **registry：两把锁 + 每 state 一把锁。**
  - `cfgMu`（外，registry.go:12）保护 `*config`；`stateMu`（内，registry.go:14）保护 `states` map。
  - 每个 `KeyRuntimeState` 自带 `mu sync.Mutex`（state.go:22），所有 per-key 字段读写经 `Lock`/`Unlock`（如 `IncInFlight` 48、`UpdateQuota` 167、`RestoreKeyState` 135、`ResetAllCooldowns` 195）。
  - **锁顺序：** 先 `cfgMu` 后 `stateMu`（`reloadStatesLocked` 注释 registry.go:29）；`stateMu` 期间不回取 `cfgMu`。
  - `SnapshotKeyStates`（state.go:77-88）取 `stateMu.RLock`，再对每个 state 调 `snapshotKeyState` 时分别 `ks.Lock()`（90-92）——即“外层读锁 + 内层逐 state 写锁”。
  - **非可重入：** `KeyRuntimeState.Lock/Unlock`（63-66）是裸 `sync.Mutex`；外部已加锁后不得再调 `Inc/Dec/GetInFlight`、`Update/GetQuota`（会死锁，crud_test.go:247）。
- **state：两把锁，且不锁 registry/state 结构。**
  - `Manager.mu`（manager.go:23）保护 `pending`/`timer`/`closed` 协调；`writeMu`（manager.go:24）保护磁盘 I/O 临界区。
  - `state` 包**只调用回调 func**，不持 registry/combo 的任何锁；快照抽取时的锁由回调实现方（registry/combo）在其内部负责。`ResetAllCooldowns` 在 `stateMu.RLock` 下再逐 state `Lock`，与 `SnapshotKeyStates` 的“先读锁再逐锁”顺序一致。

## 20. 已知约束与风险

1. **state 版本无迁移：** `CurrentVersion=1`（state.go:13），`Load` 不校验 `Version`（state.go:48-71 直接 `yaml.Unmarshal`），未来若改格式旧快照会被静默误读。
2. **debounce 合并丢弃中间态：** `ScheduleWrite` 在 500ms 窗口内只保留最后一次触发（manager.go），窗口内崩溃会丢失“最新一次”之前的所有待写（仅最后一次 timer 会落盘，但进程若在 fire 前崩则全丢）——属有意为之的取舍。**F-08 后统计态丢失面扩大**：旋转计数（LastUsedAt/ConsecCount/RotatedAt/NIM 计数/combo 索引）走 30s 通道，崩溃最多回退 30s 的计数；丢失后果仅为调度启发式重置，无正确性影响（rotation-architecture.md §15 #14）。
3. **flushNow 在 fire 时刻才抓拍：** 快照在 `time.AfterFunc` 回调触发时（而非 `ScheduleWrite` 调用时）经回调抽取（manager.go:101-112），故 debounce 窗口内的最新状态会被捕捉，但窗口结束后的变更需下一次 ScheduleWrite。
4. **原子 rename 的 Windows 回退语义不一致：** `config.Save` 在 rename + 直写双失败时**返回 error**（persistence.go:100），调用方会处理；`state.Save` 双失败同样**返回 error**（state.go:90），但其唯一调用方 `manager.flushNow`/`flushNowLocked` 仅 `logger.Warn`（manager.go:116/145）后丢弃——故对进程而言失败被静默记录、不向上传播，目标持续被锁时**静默丢状态**。
5. **`.tmp` 恢复基于 mtime：** Load 仅当 `.tmp.ModTime().After(path.ModTime())` 才应用（persistence.go:28）；时钟回拨/跨时区挂载可能导致较新改动被误判为过期残留而删除（47-50）。
6. **config 严格 vs state 宽松：** config.Load `KnownFields(true)` 拒绝未知字段（persistence.go:65）；state.Load 用宽松 `yaml.Unmarshal`（state.go:61）。二者对未知字段容错相反。
7. **`EncryptionKey` 共址：** 明文 base64 同文件存储，无 KDF/keystore（types.go:153、crypto.go:13-19）——只防明文 key 泄露，不防能读 config.yaml 的人（见第 17 节）。
8. **`finalizeConfig` 就地修改：** 在 `Load` 解析后直接改 `cfg`（defaults.go:69-146），包含解密 key（130-144）；若上游传的是共享对象需注意副作用（实际 Load 每次新建 `var cfg Config`，无共享问题）。
9. **重复 `Prefix` 仅告警：** `validateProviders` 发现重复前缀只 `fmt.Fprintf(os.Stderr,...)`（validate.go:22-25），不阻断、不修——存在路由歧义（首个命中者胜，见 GetProviderByPrefix）。
10. **`UpdateProvider` 不触碰 Keys/Models：** 仅更新标量字段（providers.go:74-97，注释 92-93；2026-08-22 起含 `AllowPrivateNetwork`）；key/model 需走各自 CRUD——批量整体替换 provider 会丢失 key 运行时状态指针关联（若 key ID 不变则 reload merge 仍能复用，但 UpdateProvider 本身不动 states）。
11. **`KeyRuntimeState` 指针稳定性即 merge 契约：** 若有人整体替换 `states` map（而非经 `reloadStatesLocked` 复用指针），已累积的冷却/锁定/退避会被清零（registry.go:36-53）。
12. **`InFlight`/`ModelErrors`/`ModelQuotas` 不持久化：** `snapshotKeyState`（state.go:90-116）与 `KeySnapshot`（state.go:25-38）均排除这三项；重启后 `InFlight` 归零、`ModelErrors` 丢失、`ModelQuotas` 需重新采集。

## 21. 测试与验证现状

### 21.1 config_test.go

| 测试 | 覆盖锚点 |
|---|---|
| `TestDefaultConfig` | 默认 Port/日志/ring/EnablePlayground/Rotation 全套（defaults.go:39-64） |
| `TestSaveAndLoad` | Save→Load 往返一致性（persistence.go:21-107） |
| `TestLoad_NonExistentFile` | 首跑自动生成默认配置（persistence.go:54-60） |
| `TestLoad_InvalidYAML` | 严格解析报错 “parse config”（persistence.go:66-67） |
| `TestSave_AtomicWrite` | `.tmp` 改名后清理（persistence.go:92-105） |
| `TestIsNIM` | `IsNIM` 各分支（apiType/baseURL/大小写，types.go:102-107） |
| `TestEnablePlaygroundDefault` | 未显式写时默认 true（defaults.go:82-84） |
| `TestLoad_EmptyQuotaTypeDefaulted` | 空 QuotaType 填 “limited”（defaults.go:96-102） |
| `TestLoad_ModelDefScalar` | `ModelDef` 标量字符串解析（types.go:38-51） |
| `TestSave_ReturnsNilAndLeavesTmpWhenPathLocked` | 锁定路径返回 error 且保留 `.tmp`（persistence.go:243-249） |
| `TestLoad_PendingTmpApplied` | `.tmp` 较新时应用并清理（persistence.go:65-75） |
| `TestLoad_PendingTmpFallbackDirectWrite` | rename 失败时回退直写（persistence.go:91-134） |
| `TestLoad_StaleTmpIsDiscarded` | `.tmp` 较旧则丢弃、path 胜出（persistence.go:65-75） |
| `TestLoad_RecoversFromTmpWhenPathCorrupt` | **2026-08-03 新增：** path 更新但损坏时仍从 `.tmp` 恢复（不比较 mtime） |

### 21.2 crypto_test.go


`TestEncryptDecrypt_RoundTrip`（加解密往返）、`TestDecrypt_InvalidKey`（错密钥失败）、`TestDecrypt_InvalidCiphertext`（非法 base64）、`TestEncrypt_DifferentNonces`（随机 nonce 致密文不同）、`TestGenerateKey`、`TestDecrypt_EmptyKey`、`TestEncrypt_EmptyPlaintext`（空串往返）、`TestSave_RejectsBadEncryptionKey`/`TestSave_RejectsWrongLengthKey`（**2026-08-03 新增：** 损坏 EncryptionKey → Save 拒绝落盘，绝不静默写明文）。覆盖 crypto.go:13-96 全部分支。


### 21.3 registry CRUD / merge / state 测试

| 测试文件 | 覆盖 |
|---|---|
| `crud_test.go` | `TestAddProvider`（含 key state 初始化）、`TestGetProviderReturnsCopy`（副本隔离）、`TestAddKeyAndHasKey`、`TestDeleteKey`（清 state）、`TestDeleteProvider`（清 state）、`TestUpdateProvider`（不碰 Keys/Models）、`TestUpdateKey`、`TestAddComboGetCombo`、`TestConcurrentCRUD`（20 goroutine 无 panic）、`TestGetProviderByPrefix`、`TestGetKeyStateNil`（活指针 + Inc/Dec）、`TestKeyRuntimeState_Quota`（Update/GetQuota）、`TestSnapshotAndRestoreKeyStates`（Snapshot/Restore 往返 + 缺失报错） |
| `reload_merge_test.go` | `TestReload_MergesStates`（k1 保留冷却、k2 消失、k3 新建空白，registry.go:28-54） |
| `state_test.go`（registry 包） | `TestIncInFlight`/`TestDecInFlight`/`TestDecInFlightClamp`（钳制 0）/`TestIncDecConcurrent`（100 并发对归零，state.go:48-60） |

### 21.4 state 包测试（state_test.go）

`TestLoadSaveRoundtrip`、`TestLoadMissingFile`、`TestLoadInvalidYAML`、`TestManagerNoop`（nil / 空 path 安全）、`TestManagerFlushSync`、`TestManagerScheduleWrite`（实测 500ms 去抖）、`TestRestoreRoundtrip`；**F-08 新增 `manager_stats_test.go`**：`TestManagerStatsDebounceClass`（统计态 300ms 内不落盘 + 关键态 500ms 落盘 + 纯统计态不触发关键去抖）、`TestManagerStatsWriteEventuallyFlushes`（纯统计态最终落盘）、`TestManagerFlushSyncCancelsStatsTimer`（关闭取消统计态 timer、单次快照）。覆盖 state.go:11-96 与 manager.go 全路径。

### 21.5 settings PATCH 测试（register_test.go，2026-08-03 新增）

`TestRotationPatchPreservesStatePersist`（rotation PATCH 的 5 个前端字段合并后 `StatePersist`/`StatePath` 保留，并验证 Save/Load 往返）、`TestRotationPatchPartialUpdate`（单字段 patch 不触碰其余字段——presence-aware 合并契约）。

### 21.6 已测 vs 未充分覆盖


- **已测：** config 默认/往返/首跑/严格解析/`.tmp` 三类恢复 + 损坏路径恢复（`TestLoad_RecoversFromTmpWhenPathCorrupt`）+ Save 拒绝损坏密钥（`TestSave_RejectsBadEncryptionKey`/`TestSave_RejectsWrongLengthKey`）；crypto 全分支；settings rotation PATCH presence-aware（`register_test.go`，`StatePersist`/`StatePath` 保留）；fsutil 直写回退保留 `.tmp`（`atomic_test.go` + `atomic_windows_test.go`）；registry CRUD 副本隔离/并发/key-state 簿记/snapshot-restore/merge；state 往返/缺失/manager noop/flush/schedule/restore。
- **未充分覆盖（按源码锚点）：**
  - **`validate.go` 无独立单测：** `validateProviders`（10-42）仅告警、无任何测试验证去重/前缀校验触发。
  - **`finalizeConfig` 边角分支：** 如 “enablePlayground 探测”（82-84）、“state_persist 探测”（87-89）、“download 段探测”（114-117）、“API Key 解密”（130-144）无专门单测（测试经 `DefaultConfig`/`TestSaveAndLoad` 间接覆盖部分）。
  - **`ResetAllCooldowns` 未测：** state.go:191-204 的清零语义无单测。
  - **`convertKey` 多 `/` 场景：** 仅 `p1::k1` 简单格式测（crud_test.go:286），providerID/keyID 本身含 `/` 的边界未测。
  - **`state.Save` 失败回退语义：** 与 config 不同（返回 nil），无测试验证“锁文件下静默丢状态”。
  - **`Manager.Restore` 跳过路径：** “::” 拆分失败 / 回调返回 error 的 `logger.Debug` 跳过分支（manager.go:180-188）无断言测试。

### 21.7 建议验证命令

```powershell
go test ./internal/config/...
go test ./internal/registry/...
go test ./internal/state/...
go test ./...
go build -o tinylab .
```

修改配置/注册表/状态相关逻辑时，优先跑对应包的 `_test.go`，并配合 `TestReload_MergesStates`（指针稳定性）、`TestManagerScheduleWrite`（去抖）、`TestSave_ReturnsNilAndLeavesTmpWhenPathLocked`（原子写回退）做回归。

## 22. 源码锚点

**internal/config：**

- `config.go`：包文档（1-11），说明 types/defaults/persistence/validate/crypto 分工。
- `persistence.go`：Load(28-77，主路径优先 31-49、严格解码 52-59、成功加载后清理 65-75)、tryRecoverFromTmp(91-134)、loadAfterTmpApply(119-134)、Save(234-247，加密副本 235-242、rename 回退 243-249)。
- `defaults.go`：DefaultServerConfig(11-18)、FinalizeServerConfig(22-36)、DefaultConfig(39-64)、finalizeConfig(69-146：enablePlayground 探测 82-84、state_persist 探测 87-89、quota 默认 96-102、download 段探测 114-117、key 解密 130-144)。Provider 自定义请求头无默认回填，旧配置缺省为零值。
- `crypto.go`：GenerateKey(13-19)、Encrypt(21-40)、Decrypt(42-69)、encryptKeysCopy(77-96，失败返回 error 阻断 Save)。
- `validate.go`：validateProviders(10-42)、validateModelDef(16-42，Protocols 合法值告警)、validProtocols(9-14)、splitModel(44-52)。

**internal/customheaders：**

- `customheaders.go`：`Config`/`Apply`（开关控制、名称/CRLF 校验、Set 覆盖语义）；Provider 自定义头由 config 字段持久化，经 registry/API/proxy 调用方应用。
- `customheaders_test.go`：禁用/空配置、覆盖、CR/LF 与非法名称测试。

**internal/registry：**

- `registry.go`：Registry(11-16)、New(19-26)、reloadStatesLocked(28-54)、stateKey(56-58)、Config(61-65)、Reload(68-73)。
- `providers.go`：ListProviders/HasProvider/GetProvider/GetProviderByPrefix(11-54)、AddProvider(56-70)、UpdateProvider(74-97，含 UseCustomHeaders/CustomHeaders/AllowPrivateNetwork 写回)、DeleteProvider(99-116)、UpdateProviderStrategy(119-130)。
- `keys.go`：HasKey(12-26)、AddKey(28-48)、DeleteKey(50-71)、UpdateKey(73-93)。
- `models.go`：ListModels(6-17)、AddModel(20-36)、DeleteModel(39-56)、UpdateModelQuotaType(59-75)、UpdateModelKind、UpdateModelImgProtocol、UpdateModelProtocols(177-194，写回 ModelDef.Protocols)。
- `combos.go`：ListCombos/GetComboByName/HasCombo(7-37)、AddCombo(39-43)、UpdateCombo(45-59)、DeleteCombo(61-71)。
- `quickslots.go`：ListQuickSlots/GetQuickSlotByName/GetQuickSlot/HasQuickSlot(7-51)、AddQuickSlot(53-57)、UpdateQuickSlot(59-74)、DeleteQuickSlot(76-86)。
- `state.go`：GetKeyState(13-17)、UpdateProbeRecord(26-30)、GetProbeRecord(33-37)、SnapshotProbeRecords(41-50)、RestoreProbeRecord(54-59)、SnapshotKeyStates(63-74)、snapshotKeyState(76-102)、convertKey(107-109)、RestoreKeyState(113-146)、ResetAllCooldowns(151-164)。**类型定义 `KeyRuntimeState`/`QuotaInfo` 及自带锁方法已迁出至 `internal/keystate`（见下）。**

**internal/keystate（2026-07-25 新增，叶包仅依赖 sync+time）：**

- `state.go`：QuotaInfo(17-24)、KeyRuntimeState(26-51，含 `mu`/`BackoffLevel`/`ModelLocks`/`ModelStatus`/`ModelErrors`/`LastUsedAt`/`ConsecCount`/`RotatedAt`/`ModelQuotas`/`InFlight`/NIM 四字段)、IncInFlight(54)、DecInFlight(57-63)、GetInFlight(66)、Lock(69)、Unlock(72)、UpdateQuota(75-88)、GetQuota(91-95)。**无 map、无 registry/rotation/config/state 依赖。**

**internal/state：**
- `manager.go`：Manager(14-32)、ManagerOption(33-35)、WithKeyStateProvider/WithComboStateProvider(36-51)、WithProbeStateProvider(53-59)、NewManager(63-73)、ScheduleWrite(77-92)、flushNow(95-104)、flushNowLocked(110-145，快照提取在 writeMu 内)、FlushSync(149-168)、Restore(170-240)、probeSnapshotFn/probeRestoreFn(22-23)。
- `state.go`：CurrentVersion(11-14)、Snapshot(17-26，含 Probes map)、KeySnapshot(25-38)、ComboSnapshot(41-44)、ProbeDetail(29-37)、ProbeRecord(38-49)、Load(48-71)、Save(79-96)。
- `manager.go`：Manager(17-47，含 `pending`/`timer` 关键态 + `statsPending`/`statsTimer` 统计态双通道 F-08)、ManagerOption、WithKeyStateProvider/WithComboStateProvider、WithProbeStateProvider（注入 probe 快照/恢复回调，flushNowLocked 纳入 Probes）、NewManager（debounce 500ms + statsDebounce DefaultStatsDebounce 30s）、ScheduleWrite（关键态）、ScheduleStatsWrite（统计态，F-08）、flushNow、flushStats（F-08）、flushNowLocked（快照提取在 writeMu 内）、FlushSync（停双 timer + closed）、Restore、probeSnapshotFn/probeRestoreFn。

## 23. 变更维护清单

| 变更类型 | 必查位置 |
|---|---|
| 新增配置字段 | `types.go`（结构+tag）+ `defaults.go`：`DefaultConfig` + `finalizeConfig` 回填 + `persistence.go` 严格解析（KnownFields）。`ModelDef` 现含 `Alias`/`Note`/`NIMOver`/`Kind`/`ImgProtocol`/`ImgSizes` 六个可选字段；顶层 `Config` 新增 `QuickSlotOnly bool`（`yaml/json:"quickSlotOnly"`，控制 `/v1/models` 过滤行为）；新增字段还需同步 `api/settings.go`（`getSettings` 返回 + `updateSettings` 接收）+ `api/router.go`（`quickSlotOnly atomic.Bool`）+ `proxy/handler.go`（`quickSlotOnlyProvider`）+ `proxy/models.go`（`ListModels` 门控）+ `web/static/settings.js`（前端开关）+ `web/static/i18n.js`（翻译键）；新增图片尺寸字段还需同步 `UpdateModelImgSizes`（registry/models.go）+ `updateModelImgSizes`（api/providers_models_crud.go）+ `PATCH /providers/{id}/models/imgSizes` 路由（api/router.go）+ `/api/models` `modelInfo.ImgSizes` 回显（api/models.go） |
| 修改默认值 | `defaults.go`：`DefaultConfig`(39-64) 与 `finalizeConfig`(69-146) 两处需一致 |
| 修改持久化原子性 | `fsutil/atomic.go` AtomicWrite（统一实现，`.tmp` fsync + 回退保留，见 §6）+ `persistence.go` Load(28-77)/Save(234-247) + `state.go` Save(79-96)（两者均委托 fsutil，注意错误语义不同，见第 20 节 #4） |
| 修改加密 | `crypto.go`（GenerateKey/Encrypt/Decrypt/encryptKeysCopy(77-96，失败阻断 Save)）+ `defaults.go` 解密分支(130-144) + `types.go` SecurityConfig(150-154) |
| 修改 `KeyRuntimeState` 字段 | `keystate/state.go` `KeyRuntimeState`（类型 + 自带锁方法）+ `registry/state.go` `snapshotKeyState`/`RestoreKeyState`（同步持久化子集）+ `state.go` `KeySnapshot`(25-38)（同步持久化子集）；rotation 函数签名 `*keystate.KeyRuntimeState`（cooldown.go/nim.go/strategy.go）+ `proxy/interfaces.go` `ModelResolver.GetKeyState` 返回类型 |
| 修改 reload merge | `registry.go` reloadStatesLocked(28-54) + `reload_merge_test.go`（TestReload_MergesStates） |
| 修改去抖 | `manager.go` ScheduleWrite/ScheduleStatsWrite（F-08 统计态 30s）/flushNow/flushStats/flushNowLocked/FlushSync（快照提取在 writeMu 内；双通道互不取消）；触发点分级见 rotation-architecture.md §18「修改状态持久化分级/钩子接线」 |
| 修改回调接线 | `app.go` WithKeyStateProvider/WithComboStateProvider(164-165) 与 registry/combo 的 Snapshot*/Restore* 实现 |
| Provider 自定义请求头配置 | `config/types.go`（`Provider.UseCustomHeaders`/`CustomHeaders`，YAML/JSON `useCustomHeaders`/`customHeaders`）+ `registry/providers.go::UpdateProvider` + `internal/customheaders/customheaders.go`；旧配置字段缺省为 false/nil，`omitempty` 保持旧 config.yaml 简洁 |
| 修改校验 | `validate.go` validateProviders(10-42)（仅告警，注意重复 prefix 不阻断，第 20 节 #9）+ `validatePort`(18)（端口范围 1-65535 告警，defaults.go:75 finalizeConfig 调用） |
| 新增 `ModelDef.Protocols` / 单协议探测 | `config/types.go` 新增 `Protocols` 字段(50-55)+`Protocol*` 常量(31-37)+`validate.go` `validateModelDef`(16-42)、`registry/models.go` `UpdateModelProtocols`(177-194)+`api/providers_models_crud.go` `updateModelProtocols`+`api/router.go` `PATCH /providers/{id}/models/protocols`(282)；运行态探测明细入 `state`：`state.go` `ProbeRecord`/`ProbeDetail`(29-49)+`Snapshot.Probes`(22)、`registry/state.go` `UpdateProbeRecord`/`GetProbeRecord`/`SnapshotProbeRecords`/`RestoreProbeRecord`(80-114)、`state/manager.go` `WithProbeStateProvider`(53-55)+`app.go` 注入(166)；`api/probe_model.go` `testProviderModelProto` 单协议单次探测（**不持久化**，`POST /providers/{id}/models/test-proto`）+ `probe_common.go` `normalizeProbeBaseURL`+`buildProbeURL`/`buildAnthropicURL` 归一化修复；前端 providers.js/combos.js/quickslots.js 串行调用三次实现三协议探测，O/R/A mini badges 可点击打开单协议详情 modal |
| 新增/修改快捷键（`Shortcuts`） | `config/types.go`(`ShortcutBinding`+`ShortcutsConfig`+`Config.Shortcuts`, 248-281)+`defaults.go`(`finalizeConfig` nil→空 map)+`persistence.go`（YAML `omitempty`，空 map 不渲染段）+`api/settings.go`(`getSettings` 返回 `shortcuts`、`updateSettings` 接收 `shortcuts`)；前端系统预设 + `Shortcuts.matchEvent`/`loadOverrides`/`setOverride` 实现于 `web/static/shortcuts.js`(全局单一来源)，各处硬编码 `e.key === 'F1'` 等改造为 `Shortcuts.matchEvent('<actionID>', e)` —— 涉及 `web/static/app.js`(全局 + quickslot) 与 `web/playground/static-pg/{pg-ui.js, pg-autochat.js, gallery-fullscreen.js}`(Playground 输入 + Gallery 页面 / 全屏)；UI 入口 `settings_shortcuts.js::openShortcutsModal`、`getShortcutSettingsSummary` 与 `updateShortcutSettingsSummary`（Settings 页面左侧 Shortcut Settings 行呈现已扫描快捷键总数与自定义覆盖数动态摘要，Modal 取消时 `closeShortcutsModal` 自动 restore 历史覆盖）。**Gallery 全屏内 1-9（视频音量 / 自动播放速率）与媒体控制键（Arrow/Space 倒退、暂停）刻意保留硬编码不纳入自定义，避免与全局 quickslot-cycle 1-9 产生跨区域冲突。** **2026-10-08：新增 `systray` 分区（`systray.open-browser`/`systray.open-console`，OS 级全局热键）**——配置链路零 schema 变更（复用 `ShortcutsConfig` map 与现有 GET/PATCH 流转），Go 侧消费方 `internal/hotkey/`（生效绑定 = 覆盖 ?? `defaultBindings` 内置镜像；`convergeRuntime → hotkey.SetBindings` 即时重注册），见 PROJECT_MAP §13r。 |
| 新增/修改归档配置（ArchiveConfig） | `config/types.go`（`ArchiveConfig` + `Config.Archive` tag）+ `config/paths.go`（`ResolveArchiveTempDir`）+ `internal/api/settings/register.go`（GET `archive` 对象 + presence-aware `archivePatch`/`applyArchiveUpdates` + `ArchiveSettingsFn` 推送）+ `internal/api/apibase/deps.go`（`ArchiveSettingsFn` 字段）+ `internal/app/app.go`（`archivetool.NewRunner` 装配）。**不新增 `state.yaml` 持久化**；归档字段 PATCH 必须保持 presence-aware（未发送不覆盖、空串=清除）。详见 `docs/archive-architecture.md` §6 |
| FileTransfer 上传与路径容量 | `internal/filetransfer/upload.go`（`Upload`/`PathInfo`/`PasteClipboard`/`collectParts`/`appendLocalPath`/`appendLocalFile`）+ `internal/api/router.go`（`/api/filetransfer` 路由组：feature gate、认证与 600MiB body 上限，`fileTransferHandler.Register` 内含 `owner.Middleware`）+ `web/static/filetransfer.js`（multipart 上传、剪贴板容量、接收区域拖拽保护、Clear、XHR 进度）+ `web/static/i18n.js`/`style.css`；上传成功依赖外部临时服务，路由本身不保证外部服务可用。**2026-08-09（audit F-01）：** 浏览器只提交 multipart 文件或 `pathGrantId`（`h.grants.Resolve(ownerID, id, pathgrant.OpExport)`），raw `paths` 400/410 拒绝；`/paste` 服务端剪贴板 → export grants；`path-info` 只查已登记 grant；上限 500MiB 归档/2000 文件/1GiB 总输入/深度 32/扫描 30s |
| 修改管理面认证/CSRF | `internal/api/auth/handler.go`（`AuthMiddleware`/`SetupHandler`/`AuthStatusHandler`/`SessionStore`/`CSRFToken`/`csrfChecksPass`/`originAllowed`/`requireJSONBody`）+ `rate_limit.go`（`loginGuard`/`loginResponseWriter`）+ `internal/api/router.go`（全部 `/api/*` 组经 `authHandler.AuthMiddleware`）+ `config/types.go`（`SecurityConfig`）+ `web/static/auth.js`（全局 fetch 注入 `X-CSRF-Token`，仅保护开启时显示登录屏）+ `web/static/api.js`（401/403 仅触发登录屏）；`PasswordEnabled=false` 为直接访问模式，`setupRequired` 不再阻塞管理 UI。`auth_test.go`/`api_test.go` 覆盖可选保护、密码登录、主动 setup、CSRF 与关闭保护后的页面切换。
| 修改凭证输出/Provider 私网 opt-in | `internal/api/providers/register.go`（`ProviderDTO`/`toProviderDTO`，2026-08-22 增 `allowPrivateNetwork` 字段；`validateProvider` 接受 `allowPrivate` 参数）+ `internal/api/keys/register.go`（`KeyDTO`/`MaskKey`）+ `internal/api/settings/register.go`（`anySearch` 只回 `hasApiKey`）+ `internal/config/types.go`（`Provider.AllowPrivateNetwork`）+ `internal/api/apibase/deps.go`（`ManagementClient`，outbound 策略）+ `internal/outbound/outbound.go` + `registry/providers.go::UpdateProvider`（写回 `AllowPrivateNetwork`）+ `web/static/providers.js`（编辑/新建表单 `allowPrivateNetwork` 开关）+ `web/static/i18n.js`（`allowPrivateNetwork*` 翻译键） |
| 修改 reload 运行时收敛 | `internal/api/settings/register.go::convergeRuntime(cfg)`（单一收敛点）+ `reload` handler（先 `validateProxyConfig` 再 `Reg.Reload`+`convergeRuntime`）+ `converge_test.go`；涉及回调：`SetRequestLogDir`/`SetProxy`/`ServerCfgFn`/`UpstreamTimeoutFn`/`Selector.UpdateSettings`/`pushDownloadSettings`/`ArchiveSettingsFn` |
| Local Engine Provider 类型、排序与绑定 | `config/types.go` 的 `APITypeLocalEngine`/`IsLocalEngine` + `config/validate.go` 允许空 BaseURL；`registry/providers.go::ReorderProvider` 按展示索引固定 Local Engine 在前；`api/providers/register.go` 支持空字段创建、engine 绑定和删除解绑 |
| 修改 Config() 拷贝语义 | `internal/registry/registry.go::Config`/`cloneConfig`（JSON round-trip 深拷贝）+ `deepcopy_test.go`；handler 不得再依赖浅拷贝共享切片 |
| 清理 combo/quickslot 无效引用 | `internal/registry/sweep.go`（新增：`SweepStaleComboModels`/`SweepStaleQuickSlotModels`/`SweepStaleModelRefs`，quickslot `SelectedIndex` 跟随存活模型/钳制）+ `DeleteProvider`/`DeleteModel`/`DeleteCombo` 成功路径内联 sweep（`DeleteCombo` 仅 sweep quickslot 侧 combo 名引用；handler 层 `SaveConfigAndReload` 持久化）+ `POST /api/combos/cleanup`（`api/combos/register.go::cleanupCombos`）+ `POST /api/quickslots/cleanup`（`api/quickslots/register.go::cleanupQuickSlots`）；前端 `web/static/settings/settings.js` 双 header 清理按钮 + `combos.js::cleanupStaleCombos` + `quickslots.js::cleanupStaleQuickSlots` + `quickslots.js::_qsModalSort`（弹窗标题栏排序按钮，按模型 id 字典序即 provider 缩写首字母优先，focus/selected 跟随模型）+ `i18n.js`（`cleanupStale*`/`qsSort*` en+cn）+ 删除后 header 即时刷新（`providers-models.js` 单删/批量双路径 + `providers.js::deleteProviderFromList`，成功后无条件 `renderHeaderQuickSlots()`） |
| 修改 state key 序列化 | `internal/state/state.go`（`KeySnapshot.ProviderID/KeyID` + `EncodeSnapshotKey`/`decodeSnapshotKey`）+ `internal/state/manager.go::Restore`（结构化→长度前缀→legacy `::`）+ `internal/registry/state.go`（`SnapshotKeyStates`/`probeRecordKey`）+ `state_key_test.go` |
| 新增/修改 `GalleryExcludeConfig` | `internal/config/types.go`（`GalleryExcludeConfig` + `Config.GalleryExclude` + `GalleryExcludeScopeAll`/`Head`/`Tail` + `DefaultGalleryExcludeCount=10`）+ `internal/config/defaults.go`（`DefaultConfig`/`FinalizeGalleryExcludeConfig`/`finalizeConfig` 字节级探测 `"galleryExclude"` 向后兼容）+ `internal/api/settings/register.go`（`getSettings` + `galleryExcludePatch`/`validateGalleryExcludePatch`/`applyGalleryExcludeUpdates`）+ `internal/config/gallery_exclude_test.go` + `internal/api/settings/register_test.go::TestGalleryExcludeSettingsGetAndPartialPatch` |
| 新增/修改 `AssistantAdvancedConfig` | `internal/config/types.go`（`AssistantAdvancedConfig`，默认 `Enabled=false`）+ `internal/config/defaults.go`（`FinalizeAssistantAdvancedConfig`）+ `internal/config/paths.go`（`ResolveAssistantWorkspaceRoot`、`ResolveAssistantShellOutDir` 指向 `{configDir}/assistant-shell-out`、以及 Settings API 与 `localtools/path_guard.go` 共享的 `ValidateAssistantWorkspaceRoot`）+ `internal/api/settings/register.go`（`AssistantAdvancedPatch` 校验与 `convergeRuntime` 热更新）+ `internal/harness/batch3_system.go`（本地专属 422 拦截 + `settings_get` 仅回 `enabled`/`workspaceConfigured`）+ `.gitignore`（`/workspace/`、`/assistant-shell-out/`） |
