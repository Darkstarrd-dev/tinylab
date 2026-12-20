# docs/changelog/harness-architecture.md — 变更日志

> 本文件存放 `docs/harness-architecture.md` 顶部「最后核对」行的历史流水与变更过程叙述（最新在上）。正文只保留当前态事实。

## 2026-12-20 · 审核返工轮（审核员结论：0 P0 / 6 P1 / 5 P2，全部修复）

- **P1-1**：`Service.sem` data race——`acquireSlot` 原无锁读 `s.sem` 且 `releaseSlot` 二次读取（与 `rebuildSemaphore` 竞争 + 跨旧/新 channel 错释放）。改为加锁取局部引用、返回捕获该通道的 `release` 闭包，6 处调用点 `defer release()`。
- **P1-2**：Invoke 4xx/5xx 分支在 `traces.Collect` 之前 return → waiters 永久泄漏 + 丢 traceId/body。Collect 前移到状态判定之前，details 补 `traceId`；`TraceCache` 新增 `Cancel`（幂等注销），三处 `Expect`（pinnedProbeOnce/Invoke/InvokeStreamHTTP）均配 `defer Cancel` 兜底一切早退；http_handler 对 details 合并而非覆盖（保留上游 body）。
- **P1-3**：FreeHub 守卫大小写/空白/精确名绕过——`IsFreeHubProvider`/`FreeHubKind`/`config.IsBridgedAPIType` 统一 ToLower+TrimSpace，且同时拦截 `id=="jethub"/"webhub"` 精确名与前缀变体。
- **P1-4**：Combo `availableModelCount` 传参错位——成员 "prefix/model" 拆出的前缀直接喂 `Selector.IsModelAvailable`（其以真实 provider ID 为键），id != prefix 时恒 0。新增 `resolveComboMemberProviderID`（前缀→ID，ID 兜底），AvailabilityOverview 与 ModelList 两处修复。
- **P1-5**：`modelMatchesProtocol` 空 TextProtocol 默认 openai-compat 误匹配图像/向量模型——增加 textLike 判定（Kind 空/text 且无 ImgProtocol 且 Protocols 无显式非 chat 协议归属）。
- **P1-6**：次级端口启动失败后 `harnessPortCur` 失同步——app.go 移除预赋值（只在监听成功后写入），`stopHarnessServerLocked` 归零，`applyHarnessConfig` 允许「port>0 且 harnessSrv==nil」热重试。
- **P2-1**：MCP——initialize 会话头按解析 method 签发；空批处理 -32600；单条/批成员严格 `jsonrpc=="2.0"`；未知方法通知不响应；resources/read 失败/未知资源 → JSON-RPC error -32002。
- **P2-2**：`X-TinyLab-Trace-Id` 响应头（setUpstreamIdentityHeaders + pinnedFinalize + CORS expose）；combo TraceID 取最后一跳成功者（pickTraceRecord）。
- **P2-3**：`buildMultipartEditBody` 按真实 data URL MIME 设置 part Content-Type/扩展名（decodeDataURLWithMime + mimeExt）；FreeHub 能力探测改走进程内 proxy（probeCapabilityFreeHub，与 model_invoke 同链路，不直连上游不弹窗）。
- **P2-4**：ProviderUpdate 校验 BaseURL http(s)://；ProviderDelete 同步清理 manualPins+QuotaTracker（与 key_delete 同口径）；processing 条目 ReqPayload 过 RedactBodyForTrace（红线 4 对齐）；非钉选 Invoke 从 trace 回填实际 KeyID；本文档指纹位数 8→12 对齐代码。
- **P2-5 测试**：新增 `internal/harness/rework_regression_test.go`（P1-1 race/P1-2 泄漏与 details/P1-3 变体/P1-5 过滤/MCP 细节）、`internal/app/harness_port_retry_test.go`（P1-6 热重试）、`model_modality_test.go` 增补 P1-4 combo 断言（审核意见指定文件）。
- **验收**：go build ./... 通过；目标包 -race 全绿；全仓 -race 全绿（race 需 CC=C:/msys64/ucrt64/bin/gcc.exe——默认 CC 指向含空格路径 cl.exe，cgo 无法执行）。

## 2026-12-20 · 首版落地

- Harness AI 友好可用性管理端口首版：internal/harness 六文件 + 5 验收测试套件 + proxy/app/config/api 接线（详见 docs/changelog/PROJECT_MAP.md 同日条目）。

