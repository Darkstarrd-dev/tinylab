# docs/changelog/harness-architecture.md — 变更日志

> 本文件存放 `docs/harness-architecture.md` 顶部「最后核对」行的历史流水与变更过程叙述（最新在上）。正文只保留当前态事实。

## 2026-12-20 · 黑盒盲测补强轮（@TinyLabAPI测试员 零源码实测结论，主人批准，6 项）

- **第 1 项（自发现入口 + GET /mcp 优化）**：新增 `GET /.well-known/ai.json`（`handleWellKnownAI`：服务名/版本/mcpEndpoint/schemaEndpoint/authRequired/信任边界/`directConnectionNote` 直连提示；不泄露 token，仅布尔）与 `GET /api/harness`（含尾斜杠）根摘要路由（`handleHarnessRoot`）；`handleMCPGetStream` Accept 协商：非 SSE → 200 JSON 能力元信息，SSE → 立即 `: tinylab-mcp-ready` 首帧 + Flush + 20s 心跳（原 15s）。
- **第 2 项（Trace 字段映射）**：`service.go` 新增 `enrichTraceRecord`/`providerLookups`/`resolveProviderID`/`extractUsageTokens`/`jsonInt`——TraceGet（structured/raw-jsonl/otlp-lite 全格式）与 TraceList 摘要补齐 providerId（名称/前缀回查）与 token（respPayload usage：OpenAI/Anthropic/Google + 一层嵌套）；根因修复：`proxy/recorder.go` recordUsage 直落 `ProviderID: sel.Provider.ID`，recordNoKeyFailure 增 providerID 形参（调用方 forward_retry.go + identity_header_test.go 同步）。
- **第 3 项（生成控制参数）**：`InvokeRequest` 增 TopP/Stop(flexibleStrings，string|[]string)/Seed/MaxTokensSnake(max_tokens 别名)；`normalizeInvokeRequest`（Invoke/InvokeStreamHTTP 入口归一）；`injectGenParams` 按 `targetProtocolFor`（模型 TextProtocol → Protocols 首个文本协议 → openai-compat 缺省）注入四协议各自正确位置；buildInvokeBody 增 proto 形参（3 调用点同步）；model_invoke ToolMeta schema 声明全部新参数。
- **第 4 项（耗尽诊断 + 不可达区分）**：新错误码 `UPSTREAM_UNREACHABLE`(502)；`looksLikeExhaustion`/`enrichExhaustionDetails`/`classifyErrorCategory`/`isUnreachableCategory`/`isGenericExhaustionText`——details 增 keyCount/activeKeyCount/cooldownCount/nextRetryAfterSec（Registry KeyRuntimeState ModelLocks/ModelErrors）/lastError/lastErrorCategory；lastError 优先取本请求 trace 最近一条**非泛化**错误（跳过 recordNoKeyFailure 终态标记，现场 dial 错误不被掩盖）；connection_refused/dns_failure → UPSTREAM_UNREACHABLE。
- **第 5 项（可用性口径统一 + 健康态）**：`isModelAvailable` 单一判定入口（激活态 + FreeHub 就绪态 + Selector 键控），modelDTO/AvailabilityOverview/providerDTO 三处共用；`providerHealth` → ProviderAvailability 增 healthStatus/cooldownKeyCount/nextCooldownResetSec/lastError。
- **第 6 项（桥接 200 错误体归一）**：`detectBridgeErrorEnvelope` 保守两步判定（先错误标记：非空 error/非零 code/status>=400；再成功内容否决：choices/content/candidates/data/output 非空**数组**——Qoder 式 data 对象包装不构成成功内容）→ Invoke 非流式 200 响应归一为 UPSTREAM_ERROR（details 携原 body/traceId/retryAfter）。
- **测试**：新增 `internal/harness/blackbox_reinforce_test.go`（13 个测试函数覆盖 6 项：well-known/root/GET-mcp 协商、usage 形状表、结构化补齐+真实路径 ProviderID、四协议注入+别名集成、分类表+冷却诊断+死端口不可达、口径统一+健康态、10 组信封判定表）。
- **验收**：go build ./... 通过；目标 7 包 -race 全绿；全仓 -race 全绿（CC=C:/msys64/ucrt64/bin/gcc.exe）。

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

