# Local engine 测试流程（用户独立 harness）

> **状态（2026-12-22）：** 以下内容只供用户重启后在独立 harness 中执行。不要启动、停止、重启或探测当前 infernix、basalt，也不要访问 8080；假引擎、`TestHelperProcess` 和 `httptest` 是本阶段允许的验证方式。不假设云端或第三方服务会自动执行或回填结果。

## 1. 用户独立 harness 执行步骤

1. 用户重启后，从 `feat/local-engine-manager` 检出待验证 commit，并记录实际 commit SHA。
2. 先在隔离工作区执行假引擎验证：`go build ./...`，以及 `go test -count=1 ./internal/localengine ./internal/config ./internal/proxy ./internal/app ./internal/harness`。Windows 专用测试必须实际运行；race 仅运行上述目标包，并使用 `CC="C:/msys64/ucrt64/bin/gcc.exe" CGO_ENABLED=1`。
3. 不使用现有 infernix、basalt 或 8080 进程。若另有用户明确指定的隔离测试引擎，才填写下方实机矩阵；不得复用当前 WindowsTerminal 中的 infernix 或基线 basalt 服务。
4. 用户填写第 3 节结果字段，重启后将回填文档提交给管理员；本阶段不代为提交实机结果。

## 2. 实机矩阵（仅用户独立 harness）

| 编号 | 被测隔离目标 | 前置条件 | 预期 | 实际结果 / exit code |
|---|---|---|---|---|
| R1 | `<用户指定的隔离引擎>` | 记录 executable、workingDir、port，确认不是现有服务 | Start 后 ready，Stop 后 owned job 进程归零 | `PENDING` |
| R2 | `<同一组第二个隔离引擎>` | 目标 preflight 所需文件齐全 | 默认切换 reject，forceSwitch 后旧 job 停止 | `PENDING` |
| R3 | `<独立外部监听进程>` | 使用动态测试端口，外部 PID 记录 | Start/Stop 返回 external_occupied，外部 PID 仍存活 | `PENDING` |
| R4 | `<旧配置副本>` | 不含 localEngines 段 | Load/Save 兼容，不产生空 localEngines 段 | `PENDING` |

## 3. 结果回填字段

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

## 4. Harness 控制面独立执行步骤

1. 在用户隔离的 TinyLab 实例上配置独立 Harness 端口 `<harness-port>` 和测试 token；不得使用当前 infernix、basalt 或 8080。仅使用 fake manager、httptest 或 `TestHelperProcess` 验证控制面。
2. REST 契约：`GET /api/harness/engines`、`GET /api/harness/engines/{id}/status`、`GET /api/harness/engines/{id}/logs`；启停使用 `POST /api/harness/engines/{id}/start`、`POST /api/harness/engines/{id}/stop`、`POST /api/harness/engines/stop-all`。检查统一信封、读写守卫、幂等 Stop 和外部占用错误。
3. MCP 契约：`tools/list` 应包含 6 个 engine 工具及 `tinylab://engines` resource；`tools/call` 分别调用 `engine_list/engine_status/engine_start/engine_stop/engine_stop_all/engine_logs`，检查与 REST 相同的 `structuredContent` 和错误码。
4. 自发现与只读总览：检查 `/api/harness/schema` 的工具/资源/错误码，以及 `/api/harness/availability` 的只读 `engineState`。
5. readOnly 与控制关闭：分别验证启停为 `403 READ_ONLY_MODE` / `403 ENGINE_CONTROL_DISABLED`，列表/状态/日志仍可读；白名单越界返回 `422 VALIDATION_ERROR`。
6. 用户填写下方字段，重启后将回填文档提交给管理员。

```text
stage3_commit_sha: <回填>
stage3_rest_mcp_contract: <pass/fail + commands_and_exit_codes>
stage3_auth_readonly_disabled: <pass/fail + details>
stage3_whitelist_and_error_semantics: <pass/fail + details>
stage3_external_process_protection: <pass/fail + external_pid_alive>
stage3_idempotent_stop: <pass/fail + details>
stage3_self_discovery_engine_state: <pass/fail + details>
stage3_real_engine_targets: <仅用户明确隔离目标，否则 none>
stage3_user_submitted_to_admin_at: <用户重启后回填>
```

## 5. 阶段 4 修复回归回填字段

```text
stage4_commit_sha: <回填>
stage4_env_and_singleflight_panic: <pass/fail + details>
stage4_large_nonstream_response: <pass/fail + content_length_and_bytes>
stage4_health_port_proof: <pass/fail + details>
stage4_same_group_force_switch: <pass/fail + details>
stage4_relative_paths_and_control_validation: <pass/fail + details>
stage4_private_network_overlay_cleanup: <pass/fail + details>
stage4_start_exit_and_readonly_inference: <pass/fail + details>
stage4_control_budget_rest_mcp: <pass/fail + details>
stage4_user_submitted_to_admin_at: <用户重启后回填>
```
