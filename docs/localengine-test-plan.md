# Local engine 阶段 1/2 测试流程（用户独立 harness）

> **状态（2026-12-22）：** 阶段 1/2 只执行假引擎/`TestHelperProcess`/httptest 测试，不启动、停止、重启或探测现有 infernix、basalt，也不访问 8080。下方实机矩阵仅供用户重启后的独立 harness 手动执行和回填；不假设云端或第三方服务会自动执行或回填。

## 1. 本阶段已执行的假引擎验证

| 验证 | 命令 | 结果 |
|---|---|---|
| 配置与内存状态机 | `go test -count=1 ./internal/localengine ./internal/config` | 通过（Windows TestHelperProcess/integration 同时运行） |
| Windows 进程树与 Job | `go test -count=1 -run 'TestWindows|TestHelperProcess' -v ./internal/localengine` | 通过：父/子/孙进程终止、KILL_ON_JOB_CLOSE、外部监听进程存活 |
| 全量编译 | `go build ./...` | 通过（exit 0） |
| Race（仅目标包） | `CC="C:/msys64/ucrt64/bin/gcc.exe" CGO_ENABLED=1 go test -race -count=1 ./internal/localengine ./internal/config` | 通过（exit 0，仅目标包） |

### 1.1 阶段 2 Proxy/App 集成验证（已执行）

| 验证 | 命令 | 结果 |
|---|---|---|
| 全量编译 | `go build ./...` | 通过（exit 0） |
| 目标包测试 | `go test -count=1 ./internal/localengine ./internal/config ./internal/proxy ./internal/app` | 通过（exit 0；localengine/config/proxy/app） |
| 覆盖点 | fake Ensurer + httptest | direct/Alias/QuickSlot/Combo、未绑定 fast path、无 active Key 且省略认证、EnsureReady 503 不写 Key 冷却、冷启动 deadline、App Shutdown hook |

## 2. 用户独立 harness 后续执行步骤

1. 用户重启后，从 `feat/local-engine-manager` 检出本阶段 commit，并记录实际 commit SHA。
2. 先运行第 1 节的假引擎命令；不要使用现有 infernix、basalt 或 8080 进程。
3. 如用户另有隔离的测试引擎，才按第 3 节填写实机矩阵。测试引擎必须是用户明确指定的隔离实例，不得复用当前 WindowsTerminal 中的 infernix 或基线 basalt 服务。
4. 用户填写第 4 节结果字段，重启后将回填文档提交给管理员；本阶段不代为提交实机结果。

## 3. 实机矩阵（仅用户独立 harness，本阶段未执行）

| 编号 | 被测隔离目标 | 前置条件 | 预期 | 实际结果 / exit code |
|---|---|---|---|---|
| R1 | `<用户指定的隔离引擎>` | 记录 executable、workingDir、port，确认不是现有服务 | Start 后 ready，Stop 后 owned job 进程归零 | `PENDING` |
| R2 | `<同一组第二个隔离引擎>` | 目标 preflight 所需文件齐全 | 默认切换 reject，forceSwitch 后旧 job 停止 | `PENDING` |
| R3 | `<独立外部监听进程>` | 使用动态测试端口，外部 PID 记录 | Start/Stop 返回 external_occupied，外部 PID 仍存活 | `PENDING` |
| R4 | `<旧配置副本>` | 不含 localEngines 段 | Load/Save 兼容，不产生空 localEngines 段 | `PENDING` |

## 4. 结果回填字段

```text
branch: feat/local-engine-manager
commit_sha: <回填>
harness_user: <用户独立 harness 标识>
executed_at: <回填>
os: <回填>
commands_and_exit_codes: <每条命令及 exit code>
real_engine_targets: <仅用户明确隔离目标，否则填写 none>
external_process_alive_verified: <yes/no/na>
failures_and_logs: <回填>
user_submitted_to_admin_at: <用户重启后回填>
```
