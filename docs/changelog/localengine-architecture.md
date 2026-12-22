## 2026-12-22 — local engine 阶段 3：Harness 控制面

- 新增 `internal/harness/engines.go` 的窄接口 `LocalEngineView` 和 6 个共享 Service 方法，REST 与 MCP 共用同一实现；app 在 Manager 实现该接口时注入，未启用控制时保持 nil。
- 新增 `/api/harness/engines*`、MCP `engine_list/engine_status/engine_start/engine_stop/engine_stop_all/engine_logs`、只读资源 `tinylab://engines` 和 `availability_overview.engineState`。
- 启停复用 Manager 的 preflight、exclusiveGroup、singleflight、Job Object 和外部进程保护；readOnly/控制关闭守卫、严格白名单参数、幂等 Stop 和错误语义均有 fake/httptest/TestHelperProcess 测试。
- 同步 `PROJECT_MAP.md`、`docs/harness-architecture.md`、`docs/ai-harness-guide.md` 和 `docs/localengine-test-plan.md`。不触碰 infernix、basalt、8080 或 `C:/Tools/TinyLab`。
