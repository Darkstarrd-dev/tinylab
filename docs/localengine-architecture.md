# Local engine core manager — 阶段 1 架构基线

> **最后核对（2026-12-22，阶段 1）：** `internal/config` 只定义可选 `localEngines`；`internal/localengine` 负责内存状态、所有权和 Windows Job Object runner。本阶段不接入 `internal/app`、`internal/harness` 或 `internal/proxy`，不实现 Idle Auto-Unload、Web UI，也不启动真实 infernix/basalt。

## 1. 边界与启动契約

- 引擎由 `executable`、`workingDir`、结构化 `args`/`env` 启动，不经过 `cmd.exe` 或 PowerShell。
- `Config.LocalEngines` 是可选配置；旧 `config.yaml` 不含该段时保持零值，且空段不落盘。 canonical YAML 使用 `localEngines.engines.<id>`；解码器也接受直接 ID map 和带 `id` 的 sequence。
- `EngineSpec` 包含 `executable/workingDir/providerId/exclusiveGroup/host/port/env/healthCheck/allowedOverrides/profiles/requiredPaths/startTimeoutSec/args`；`ProfileSpec` 包含 `name/args/env`。配置解码严格拒绝未知字段，port 必须显式配置，绝不默认到真实引擎端口。
- `Preflight` 在任何旧实例停止前检查可执行文件、工作目录、`requiredPaths` 和 `allowedOverrides`。相对路径基于 `workingDir` 解析。

## 2. 状态与并发

状态为 `stopped`、`starting`、`ready`、`stopping`、`error`、`external_occupied`。`Manager` 的 `managedInstances` 表是唯一的进程所有权表；快照和日志均复制后返回。

- 每个 `exclusiveGroup` 有 channel semaphore；空 group 使用 `DefaultExclusiveGroup`，实现单卡默认互斥。
- 相同 Start 请求使用单flight；不同请求同 group 串行。默认冲突返回 `ErrSwitchRejected`（`wait_then_reject`），`StartOptions.ForceSwitch` 才允许停止旧实例。
- `SetReadOnly`/`WithReadOnly` 提供 harness 后续接线点；readOnly 时 Start/Stop 直接返回 `ErrReadOnly`，不触碰进程或端口。
- 每个实例有固定容量的 `BoundedLog`， manager 也有全局环形日志。

## 3. 进程所有权与外部占用

- Windows runner 使用 `CreateProcess(CREATE_SUSPENDED|CREATE_NO_WINDOW|CREATE_NEW_PROCESS_GROUP)`，创建独立 Job，设置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 且不设置 BREAKAWAY/SILENT_BREAKAWAY，立即 `AssignProcessToJobObject`，最后 `ResumeThread`。
- 本阶段实测 Windows API 需要使用 `JOBOBJECT_EXTENDED_LIMIT_INFORMATION`/`JobObjectExtendedLimitInformation` 设置该 flag；basic class 对 KILL_ON_JOB_CLOSE 在本机返回 `ERROR_INVALID_PARAMETER`。
- 正常 Stop 只对自己保存的 `jobHandle` 调用 `TerminateJobObject`，然后等待根进程和 Job 内活跃进程数归零。`Close` 依靠 KILL_ON_JOB_CLOSE 清理自己的 Job。
- CreateProcess 分配 Job 失败时的异常回滚只针对本次 `CreateProcess` 刚创建且尚未 `ResumeThread` 的挂起进程，正常生命周期停止不使用 `TerminateProcess` 或 `taskkill`。该回滚路径确实调用 `TerminateProcess`；不会按 PID、端口、进程名或模型名 terminate 任何已有进程。
- HTTP/TCP probe 只接受 loopback address（`localhost` 也固定为 `127.0.0.1`），HTTP 不跟随重定向、不使用代理。端口占用和 `GetExtendedTcpTable` PID 查询只用于 diagnostics；外部占用返回 `ErrExternalOccupied`，绝不终止外部进程。
- 启动目标前先 preflight，再检查端口和 group；停止旧实例后重新检查端口，避免外部监听在切换窗口出现。

## 4. 测试边界

纯内存 fake starter/probeCoverage 状态机、单flight、group、readOnly、preflight顺序和 ring log。Windows 测试只使用 `TestHelperProcess` 父→子→孙进程树和动态 loopback 端口，覆盖 TerminateJobObject、KILL_ON_JOB_CLOSE 和外部独立监听进程存活。不得触碰现有 infernix、basalt 或 8080。

用户独立 harness 的后续实机步骤和结果回填字段见 [`localengine-test-plan.md`](localengine-test-plan.md)；本阶段不执行也不承诺云端自动回填。
