# Local engine core manager — 阶段 1/2/3/4/5/6/7 架构基线

> **最后核对（2026-12-23，统一 `localengine` 网关闭环、单引擎开关与即时模型刷新）：** 所有 Local Engine 统一通过虚拟 Provider `localengine` 暴露为 `localengine/<engineId>`（不再需要 `prov1`/`prov2` 绑定）；`proxy.LocalEngineTargetResolver` 按引擎配置动态解析各自回环端口与可选 `upstreamModel`，未启动时 `EnsureReady` 自动拉起；每个引擎支持独立 `enabled` 开关（关闭后隐藏且拒绝访问，Web UI + Harness `engine_set_enabled` 同步）；Playground `Select Model` 每次打开实时拉取 `/api/models`。过程叙述见 docs/changelog/localengine-architecture.md。

## 1. 边界与启动契約

- 引擎由 `executable`、`workingDir`、结构化 `args`/`env` 启动，不经过 `cmd.exe` 或 PowerShell。
- `Config.LocalEngines` 是可选配置；旧 `config.yaml` 不含该段时保持零值，且空段不落盘。 canonical YAML 使用 `localEngines.engines.<id>`；解码器也接受直接 ID map 和带 `id` 的 sequence。
- `EngineSpec` 包含 `executable/workingDir/providerId/exclusiveGroup/host/port/env/healthCheck/allowedOverrides/profiles/requiredPaths/startTimeoutSec/args`；`ProfileSpec` 包含 `name/args/env`。配置解码严格拒绝未知字段，port 必须显式配置，绝不默认到真实引擎端口。
- `Preflight` 在任何旧实例停止前检查可执行文件、工作目录、`requiredPaths` 和 `allowedOverrides`。相对 `workingDir` 先相对 TinyLab cwd 转为绝对路径，再将相对 `executable`/`requiredPaths` 基于该绝对 workingDir 解析，避免 `bin` 重复拼成 `cwd/bin/bin`。`modelId`、profile 和 override 的 key/value 在停旧前拒绝控制字符。

## 2. 状态与并发

状态为 `stopped`、`starting`、`ready`、`stopping`、`error`、`external_occupied`。`Manager` 的 `managedInstances` 表是唯一的进程所有权表；快照和日志均复制后返回。

- 每个 `exclusiveGroup` 有 channel semaphore；空 group 使用 `DefaultExclusiveGroup`，实现单卡默认互斥。
- 相同 Start 请求使用单flight；不同请求同 group 串行。默认冲突返回 `ErrSwitchRejected`（`wait_then_reject`），`StartOptions.ForceSwitch` 才允许停止旧实例。
- `SetReadOnly`/`WithReadOnly` 只限制启停等控制面；readOnly 时 Start/Stop 直接返回 `ErrReadOnly`，但已经 ready 且具有有效进程/健康证明的引擎仍可供 `EnsureReady` 推理。Start/EnsureReady 的 ready 返回还要求进程未退出；singleflight panic 会清理 flight 并释放等待者。
- 每个实例有固定容量的 `BoundedLog`， manager 也有全局环形日志。

## 3. 进程所有权与外部占用

- Windows runner 使用 `CreateProcess(CREATE_SUSPENDED|CREATE_NO_WINDOW|CREATE_NEW_PROCESS_GROUP)`，创建独立 Job，设置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 且不设置 BREAKAWAY/SILENT_BREAKAWAY，立即 `AssignProcessToJobObject`，最后 `ResumeThread`。
- 本阶段实测 Windows API 需要使用 `JOBOBJECT_EXTENDED_LIMIT_INFORMATION`/`JobObjectExtendedLimitInformation` 设置该 flag；basic class 对 KILL_ON_JOB_CLOSE 在本机返回 `ERROR_INVALID_PARAMETER`。
- 正常 Stop 只对自己保存的 `jobHandle` 调用 `TerminateJobObject`，然后等待根进程和 Job 内活跃进程数归零。`Close` 依靠 KILL_ON_JOB_CLOSE 清理自己的 Job。
- CreateProcess 分配 Job 失败时的异常回滚只针对本次 `CreateProcess` 刚创建且尚未 `ResumeThread` 的挂起进程，正常生命周期停止不使用 `TerminateProcess` 或 `taskkill`。该回滚路径确实调用 `TerminateProcess`；不会按 PID、端口、进程名或模型名 terminate 任何已有进程。
- HTTP/TCP probe 只接受 loopback address（`localhost` 也固定为 `127.0.0.1`），HTTP 不跟随重定向、不使用代理。端口占用和 `GetExtendedTcpTable` PID 查询只用于 diagnostics；外部占用返回 `ErrExternalOccupied`，绝不终止外部进程。
- 启动目标前先 preflight，再检查端口和 group；停止旧实例后重新检查端口，避免外部监听在切换窗口出现。
- 健康成功后必须再次取得端口状态：probe 错误、未占用或 PID 不属于本 Job 都返回非 ready 错误，不把 nil 当作就绪证明。同 exclusiveGroup、同端口的其他 managed 实例属于 forceSwitch 的停止集合，不会被误判为外部占用；外部 PID 仍是硬 barriers。

## 4. 测试边界

纯内存 fake starter/probeCoverage 状态机、单flight、group、readOnly、preflight顺序和 ring log。Windows 测试只使用 `TestHelperProcess` 父→子→孙进程树和动态 loopback 端口，覆盖 TerminateJobObject、KILL_ON_JOB_CLOSE 和外部独立监听进程存活。不得触碰现有 infernix、basalt 或 8080。

用户独立 harness 的后续实机步骤和结果回填字段见 [`localengine-test-plan.md`](localengine-test-plan.md)；本阶段不执行也不承诺云端自动回填。

## 5. 阶段 2 集成契约

- `internal/app` 仅在 `localEngines.enabled=true` 时创建管理器，注入 `proxy.LocalEngineEnsurer`，并把 `harness.readOnly` 同步给管理器；`App.Shutdown` 在 `forceExitIfNeeded` 之前调用 `ShutdownAll`。
- direct、Alias、QuickSlot 和 Combo 最终都经过 `forwardWithRetry`。绑定 provider 的请求先 `EnsureReady`，未绑定 provider 由 `IsLocalEngineProvider` 快路径跳过；失败返回 503，不进入 Key 选择或冷却写入。
- 托管 provider 没有 active Key 时使用合成身份，不发送 Authorization/x-api-key/x-goog-api-key，也不写 Key 冷却/配额状态；真实 Key 即使 ID 与占位 ID 相同也保留认证。
- 只有已绑定且 BaseURL 为 loopback 的 provider 才开启私网管理探测；该权限是进程内 overlay，不写入 `AllowPrivateNetwork`。Harness provider_update 保存并 reload 同一快照，BaseURL 变更后由 reload hook 重算并清除残留。
- 冷启动的 EnsureReady 仅使用 `context.WithTimeout` budget，不修改非流式 WriteDeadline；http.Server 的原始 WriteTimeout 契约完整保留，EnsureReady 失败可直接写 503。流式路径仍明确清除 WriteDeadline 以豁免长 SSE。删除 `originalServerWriteDeadline` 合成绝对 deadline 和 ServerManager 启动/重启同步 machinery。本地无 Key 非流式响应完整拷贝，copy 错误记录为失败 usage/trace，仅捕获前段有界，不截断 body 或改变 Content-Length。

## 6. 阶段 3 Harness 控制面契约

- `internal/harness.LocalEngineView` 由 `*localengine.Manager` 直接实现；app 仅在 Manager 存在且实现该接口时注入，未启用 `localEngines.enabled` 时保持 nil。
- REST 与 MCP 共用 `EngineGuide/EngineList/EngineStatus/EngineStart/EngineStop/EngineStopAll/EngineLogs`，并挂载 `tinylab://engines` 与 `tinylab://engines/guide` 只读资源；`availability_overview.engineState` 是同一只读快照；生命周期错误在 `details.hint`/`details.guideEndpoint` 中附带 AI 恢复指引。
- MCP 请求 context 经 `CallToolContext` 传入共享方法；Start/Stop/StopAll 及 Manager 内部操作都受同一控制预算约束，MCP 的 Background 只是兼容入口的父 context。
- `engine_start` 白名单为 `engineId/profile/modelId/forceSwitch/overrides`，严格拒绝未知 JSON 字段；`overrides` 的 allowedOverrides 校验和目标 preflight 由 Manager 执行，Harness 不绕过。
- `harness.readOnly` 返回 `403 READ_ONLY_MODE`；控制未启用返回 `403 ENGINE_CONTROL_DISABLED`。列表/状态/日志不触发启停守卫。
- 错误语义：`ENGINE_BUSY`、`ENGINE_EXTERNAL_NOT_MANAGED`、`ENGINE_PORT_OCCUPIED_EXTERNAL`、`ENGINE_START_FAILED`、`ENGINE_STOP_FAILED`、`ENGINE_NOT_READY`、`ENGINE_PREFLIGHT_FAILED`。Stop 的 `ErrNotRunning` 是幂等成功；外部占用绝不转换为进程终止。

## 7. Settings 独立管理入口与多引擎配置

- Settings 左侧边栏 `QuickSlot Only` 下方提供 `Local Engine` 行：右侧 Toggle 开关通过 `PATCH /api/settings {localEngines:{enabled}}` 热启停 `localengine.Manager`（无需重启 TinyLab）；点击左侧文字打开独立管理弹窗（不再复用 Providers 卡片）。
- 管理弹窗经 `/api/local-engines*` 复用 `harness.Service` 的同一套实现，与 Harness `GET /api/harness/engines/config`、`PUT/DELETE /api/harness/engines/{id}` 及启停/日志 API 100% 双向同步：支持多端口引擎的完整 `EngineSpec` 人工配置、热重载、启停参数编辑、日志查看与 API 调用。
