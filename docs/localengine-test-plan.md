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
| R1 | `basalt-muse`（`C:/Basalt/basalt-v0.10.0-windows-x64/bin/basalt.exe`, workingDir=`C:/Basalt`, port=`19881`, model=`Muse-Glimmer-1.5-30B-NVFP4.basalt`） | 隔离 TinyLab（`19870` / Harness `19871`），非现有 8080 服务 | Start 后 ready，Proxy 推理 200，Stop 后 owned job 进程归零 | `PASS (exit 0)`（Start `2.05s` ready PID=`130544`；Proxy `/v1/chat/completions` HTTP 200 真实推理 16 tokens @ 166.3 t/s；Stop HTTP 200，`basaltPidAlive=False`, `basaltProcessCount=0`） |
| R2 | `infernix-m5nano`（`C:/Infernix/infernix-2026.12.21-windows-x64/infernix-serve.exe`, workingDir=`C:/Infernix`, port=`19882`, model=`Mistral-5-Nano-95B-A7B-Infernix-00001-of-00002.infernix`，与 `basalt-muse` 同组 `exclusiveGroup=gpu0`） | 目标 preflight 所需文件齐全，`basalt-muse` 运行中（PID=`171364`） | 默认切换 reject，forceSwitch 后旧 job 停止，新引擎 ready 推理并可关闭 | `PASS (exit 0)`（默认切换 HTTP 409 `ENGINE_BUSY`，旧 basalt 存活；`forceSwitch=true` HTTP 200 耗时 `23.89s` ready PID=`161636`，旧 basalt 归零 `oldBasaltCount=0`；Proxy `/v1/chat/completions` HTTP 200 真实推理 16 tokens @ 166.4 t/s；`stop-all` 后 `infernixAlive=False`, `anyEngineCount=0`） |
| R3 | `TestHelperProcess -- listen`（动态端口 `127.0.0.1:0`） | 使用动态测试端口，外部 PID 记录 | Start/Stop 返回 external_occupied，外部 PID 仍存活 | `PASS (exit 0)`（`TestWindowsManagerExternalPortStaysAlive` PASS，外部 PID 存活） |
| R4 | 旧配置副本（不含 `localEngines` 段） | 不含 localEngines 段 | Load/Save 兼容，不产生空 localEngines 段 | `PASS (exit 0)`（`TestLocalEnginesLegacyConfigIsInert` PASS） |

## 3. 结果回填字段

```text
branch: feat/local-engine-manager
commit_sha: d7a11339fec14025afc0058a8d877d704d1a5aa1 (+ local real-engine fixes: probe_windows.go WSAECONNREFUSED & ensure.go fixed-model engine)
harness_user: isolated-worktree-local-engine-manager (windows/amd64)
executed_at: 2026-12-23T00:58:24+08:00
os: Microsoft Windows NT 10.0.26300.0 (go1.26.5 windows/amd64)
commands_and_exit_codes:
  - go build ./... => exit 0
  - go test -count=1 ./internal/localengine ./internal/config ./internal/proxy ./internal/app ./internal/harness => exit 0
  - CC="C:/msys64/ucrt64/bin/gcc.exe" CGO_ENABLED=1 go test -race -count=1 ./internal/localengine ./internal/config ./internal/proxy ./internal/app ./internal/harness => exit 0
  - go test -v -count=1 ./internal/localengine => exit 0 (incl. TestWindowsRunnerTerminatesOwnedTree, TestWindowsRunnerKillOnJobClose, TestWindowsManagerExternalPortStaysAlive, TestWindowsSystemProbeUnusedPortIsNotOccupied, TestManagerEnsureReadyFixedModelEngineWithoutOverride)
  - pwsh -File scratch/real-engine-e2e/run_real_e2e.ps1 (isolated TinyLab 19870/19871 + Basalt 19881 + Infernix 19882) => exit 0
real_engine_targets:
  - basalt-muse: C:/Basalt/basalt-v0.10.0-windows-x64/bin/basalt.exe (workingDir=C:/Basalt, port=19881, model=Muse-Glimmer-1.5-30B-NVFP4.basalt)
  - infernix-m5nano: C:/Infernix/infernix-2026.12.21-windows-x64/infernix-serve.exe (workingDir=C:/Infernix, port=19882, model=Mistral-5-Nano-95B-A7B-Infernix-00001-of-00002.infernix)
external_process_alive_verified: yes (TestWindowsManagerExternalPortStaysAlive via TestHelperProcess listen on 127.0.0.1:0)
failures_and_logs: none after fixing Windows WSAECONNREFUSED probe handling (probe_windows.go) and fixed-model EnsureReady without --model override (ensure.go); final cleanup remaining engine processes = 0
user_submitted_to_admin_at: 2026-12-23T00:59:00+08:00
```

## 4. Harness 控制面独立执行步骤

1. 在用户隔离的 TinyLab 实例上配置独立 Harness 端口 `<harness-port>` 和测试 token；不得使用当前 infernix、basalt 或 8080。仅使用 fake manager、httptest 或 `TestHelperProcess` 验证控制面。
2. REST 契约：`GET /api/harness/engines`、`GET /api/harness/engines/{id}/status`、`GET /api/harness/engines/{id}/logs`；启停使用 `POST /api/harness/engines/{id}/start`、`POST /api/harness/engines/{id}/stop`、`POST /api/harness/engines/stop-all`。检查统一信封、读写守卫、幂等 Stop 和外部占用错误。
3. MCP 契约：`tools/list` 应包含 6 个 engine 工具及 `tinylab://engines` resource；`tools/call` 分别调用 `engine_list/engine_status/engine_start/engine_stop/engine_stop_all/engine_logs`，检查与 REST 相同的 `structuredContent` 和错误码。
4. 自发现与只读总览：检查 `/api/harness/schema` 的工具/资源/错误码，以及 `/api/harness/availability` 的只读 `engineState`。
5. readOnly 与控制关闭：分别验证启停为 `403 READ_ONLY_MODE` / `403 ENGINE_CONTROL_DISABLED`，列表/状态/日志仍可读；白名单越界返回 `422 VALIDATION_ERROR`。
6. 用户填写下方字段，重启后将回填文档提交给管理员。

```text
stage3_commit_sha: d7a11339fec14025afc0058a8d877d704d1a5aa1
stage3_rest_mcp_contract: pass (go test -v -count=1 -run "TestEngine|TestProviderUpdateReloadsRuntimePrivateNetworkOverlay" ./internal/harness => exit 0; TestEngineRESTAndMCPContract PASS: REST 6 endpoints + MCP 6 tools structuredContent)
stage3_auth_readonly_disabled: pass (TestEngineReadOnlyDisabledAndValidationGuards PASS + internal/harness full suite & -race PASS: readOnly 403 READ_ONLY_MODE, disabled 403 ENGINE_CONTROL_DISABLED, read endpoints 200 OK)
stage3_whitelist_and_error_semantics: pass (TestEngineReadOnlyDisabledAndValidationGuards / TestEngineLifecycleErrorSemanticsAndIdempotentStop / TestEngineUnknownIDIsNotFound PASS: 422 VALIDATION_ERROR, 422 ENGINE_PREFLIGHT_FAILED, 409 ENGINE_BUSY, 409 ENGINE_PORT_OCCUPIED_EXTERNAL, 503 ENGINE_NOT_READY, 404 NOT_FOUND)
stage3_external_process_protection: pass (external_pid_alive=yes; TestEngineHarnessReusesManagerExternalProtection + TestWindowsManagerExternalPortStaysAlive PASS: 409 ENGINE_EXTERNAL_NOT_MANAGED without stopping external listener)
stage3_idempotent_stop: pass (TestEngineLifecycleErrorSemanticsAndIdempotentStop PASS: ErrNotRunning maps to 200 OK)
stage3_self_discovery_engine_state: pass (TestEngineRESTAndMCPContract + TestEngineReadOnlyDisabledAndValidationGuards PASS: /api/harness/schema lists 6 engine tools & tinylab://engines; /api/harness/availability returns read-only engineState)
stage3_real_engine_targets: basalt-muse (port 19881, Muse-Glimmer-1.5-30B-NVFP4) + infernix-m5nano (port 19882, Mistral-5-Nano-95B-A7B) — Harness start/stop/stop-all/forceSwitch + Proxy inference PASS
stage3_user_submitted_to_admin_at: 2026-12-23T00:59:00+08:00
```

## 5. 阶段 4 修复回归回填字段

```text
stage4_commit_sha: d7a11339fec14025afc0058a8d877d704d1a5aa1
stage4_env_and_singleflight_panic: pass (TestMakeLaunchProfileEnvWithEmptySpecEnv + TestManagerDoFlightPanicReleasesWaiters PASS)
stage4_large_nonstream_response: pass (TestLocalEngineNoKeyNonStreamPassesLargeResponse PASS: Content-Length=2097152, received=2097152 bytes; TestLocalEngineNoKeyNonStreamSlowUpstreamPreservesServerDeadline PASS: 65536 bytes + server write deadline preserved; TestLocalEngineReadyNoKeyNonStreamPreservesServerDeadline PASS)
stage4_health_port_proof: pass (TestManagerHealthPortProbeFailuresAreNotReady/probe_error + /not_occupied PASS)
stage4_same_group_force_switch: pass (TestManagerSameGroupSamePortForceSwitch PASS)
stage4_relative_paths_and_control_validation: pass (TestManagerRelativeWorkingDirAndRequiredPaths + TestManagerControlCharactersRejectBeforeOldStop/{model_NUL,model_newline,override_value,override_key} PASS)
stage4_private_network_overlay_cleanup: pass (TestEnableManagedLocalProviderNetwork + TestProviderUpdateReloadsRuntimePrivateNetworkOverlay PASS)
stage4_start_exit_and_readonly_inference: pass (TestManagerStartFailsWhenProcessExitsDuringStartup + TestManagerEnsureReadyReadyInstanceIgnoresReadOnlyForInference PASS)
stage4_control_budget_rest_mcp: pass (TestEngineLifecycleBudgetBoundsRESTAndMCP/{REST_start,REST_stop,REST_stop-all,MCP_engine_start,MCP_engine_stop,MCP_engine_stop_all} + TestLocalEngineColdStartBudgetBoundsEnsureReadyForStreamAndNonStream/{false,true} PASS)
stage4_user_submitted_to_admin_at: 2026-12-23T00:50:27+08:00
```
