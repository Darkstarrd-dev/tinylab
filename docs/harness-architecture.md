# TinyLab Harness 架构 — AI 友好可用性管理端口（MCP + REST API）

> **最后核对（2026-12-20，三轮黑盒精修轮：P1 根因修复 + P2-1/P2-2 + P3）：** 桥接信封 SSE 透传形态检测根因修复——Qoder 加密端点对非流式客户端原样透传 `data:` 信封帧流（永不以 `{` 开头，二轮 JSON 嗅探整体绕过）：`detectBridgeErrorEnvelope` 增 SSE 帧扫描分支（`detectSSEBridgeEnvelope`：全局成功内容否决优先 → 逐 `data:` 帧判定、错误帧恒在首帧首个命中即返回；`detectPayloadEnvelope` 对 Qoder 信封帧先查 `statusCodeValue`≥400 再**递归**探测内层 body 并逐层合并 retry 提示），`detectEnvelopeFromMap` 状态键增 `statusCodeValue`，Retry-After 响应头经 `parseRetryAfterHeader`（秒数/HTTP-date）兜底 `retryAfterSec`；命中归一 UPSTREAM_ERROR + retryable + details(retryAfterSec/retryAfter/traceId/body) + `MarkError` 把 Trace 改判 error。Invoke 失败路径凡非泛化 `lastError` 统一 `MarkError` 回写内存 Trace（P2-1，不再仅不可达分支同步）。`enrichExhaustionDetails` 增超时特征兜底（P2-2）：①harness ctx 到期（`context.DeadlineExceeded`）②耗时达请求超时期限（±1s）且 status≥500 ③≥20s 且 status≥500 绝对下限——稳定输出 `lastError`+`lastErrorCategory: "timeout"`（覆盖 ZCode 30s 超时外层 502、超时错误未落入 ModelErrors/trace 的形态；failover 策略 RotateToBack 不写错误态属设计语义，proxy 侧不改）。自发现入口暴露 `buildCommit`（`buildCommitID`：`vcs.revision` 前 7 位，无戳 `"dev"`）。回归测试 `refine_round3_test.go`。过程叙述见 docs/changelog/harness-architecture.md。

## 1. 范围与结论

Harness 是 TinyLab 面向 AI 代理（而非人类用户）的管理端口：把 Web UI 背后的可用性管理面（Provider/Key/Model CRUD、健康探测、全模态调用、Trace）以机器可读契约暴露，供外部 AI 编排系统直接操作 TinyLab 实例。

- **单核双协议**：`internal/harness.Service` 是唯一实现；REST（`http.Handler`）与 MCP（JSON-RPC 2.0）都是它的薄外壳。
- **零新增第三方依赖**：MCP Streamable HTTP 用标准库 `encoding/json` + `net/http` 实现（`mcp_handler.go`）。
- **安全红线**（违反即返工级）：
  1. 任何接口/Trace 不返回明文 API Key（DTO 只有掩码 + 12 位 SHA-256 指纹）；
  2. FreeHub（JetHub/WebHub）写操作一律 `403 FREEHUB_READ_ONLY`；WebHub 未就绪 `503 FREEHUB_NOT_READY`，绝不弹窗启动浏览器；
  3. `config.yaml` 落盘跳过 jethub/webhub 动态桥接 Provider（`config.stripBridgedProviders`）；
  4. 多模态数据进入 RingBuffer/TraceCache/落盘前必经 `proxy.RedactBodyForTrace` 净化。

## 2. 端口模式

| 模式 | 条件 | 行为 |
|---|---|---|
| 复用主服务（默认） | `harness.port = 0` | `/mcp` + `/api/harness/*` 挂载在 chi 根（`router.go`，静态路由优先于 `/api` 挂载通配），跟随 `server.port` 热切换 |
| 独立端口 | `harness.port > 0` | 次级 `http.Server` 强制 `127.0.0.1:<port>`（`app/harness_server.go`），接入 `resolvePortConflict`；`WriteTimeout=0`（SSE 由 handler context 超时控制）；`App.Shutdown` 500ms 优雅关闭 |

## 3. 鉴权与防 DNS Rebinding（`auth.go`）

独立于 Web UI Cookie/CSRF：

1. **Host/Origin 回环白名单**：`Host` 必须为 `127.0.0.1[:port]`/`localhost[:port]`/`[::1][:port]`；`Origin` 存在时同理（scheme 任意，host 回环即可）。非回环 → `401 UNAUTHORIZED`。
2. **token**：`harness.token != ""` → `Authorization: Bearer <token>` `subtle.ConstantTimeCompare` 校验；错误/缺失 → `401 UNAUTHORIZED`。
3. **fail-closed**：`security.passwordEnabled == true && harness.token == ""` → `401 AUTH_TOKEN_REQUIRED`（密码开启而 token 未设时拒绝一切 Harness 访问，防止本地端口被同机其他进程利用）。
4. 零配置：`passwordEnabled == false && token == ""` → 本机回环直连放行。
5. token 静态加密（`config.encryptKeysCopy`，`enc:` 前缀）；`GET /api/settings` 仅回显 `hasToken: bool`。

## 4. 能力建模（`types.go`，与协议正交）

- **请求协议类型**（传输格式）：文本侧 `openai-compat`/`openai-responses`/`anthropic`/`google`/`openai-embedding`；图像侧 `image:gpt`/`image:xai`/`image:modelscope`/`image:sensenova`。
- **原子能力标签**（功能）：`text`/`vision`/`video`/`audio`/`image-generate`/`image-edit`/`embedding`/`reasoning`/`tools`（`ModelDef.Capabilities`，`capabilities,omitempty`）。
- **`modalityProfile` 快捷映射**（7 个）：`text-only`→[text]、`text+image`→[text,vision]、`text+image+video`→[text,vision,video]、`image-generate`→[image-generate]、`image-edit`→[image-edit]、`image-generate+edit`→[image-generate,image-edit]、`embedding`→[embedding]；写入时展开为标签，读取时归并。
- **历史配置推断**：无 `Capabilities` 时 `InferCapabilities` 按 `Kind` + `Note` 关键词只读推断（`capabilitySource="inferred"`），不破坏原配置；显式声明 → `"explicit"`。

## 5. 18 工具 / REST 端点

统一信封：成功 `{"ok":true,"data":...}`，失败 `{"ok":false,"error":{"code","message","retryable","details"}}`；MCP 业务错误 → `result:{isError:true, content, structuredContent}`。错误码 14 个：`UNAUTHORIZED`(401)/`AUTH_TOKEN_REQUIRED`(401)/`READ_ONLY_MODE`(403)/`FREEHUB_READ_ONLY`(403)/`NOT_FOUND`(404)/`CONFLICT`(409)/`VALIDATION_ERROR`(422)/`FREEHUB_NOT_READY`(503)/`RATE_LIMITED`(429)/`NO_AVAILABLE_KEY`(502)/`UPSTREAM_ERROR`(502)/`UPSTREAM_UNREACHABLE`(502，上游网络不可达——connection refused/DNS 失败/端口未监听，区别于 Key 配额耗尽；details 含 keyCount/lastErrorCategory 等诊断)/`UPSTREAM_TIMEOUT`(504)/`INTERNAL_ERROR`(500)。

| 组 | 工具 | REST |
|---|---|---|
| A 可用性 | `availability_overview`（每 Provider 附运行时健康态 healthStatus ready/degraded/exhausted/unready + cooldownKeyCount + nextCooldownResetSec + lastError；模型可用判定与 `model_list?onlyAvailable` 共用 `isModelAvailable` 单一入口：Provider 激活态 + 普通 Provider 活跃未全冷却 Key + FreeHub 桥接就绪态；Key 冷却统计经 `keyCooldownStats` 与 Invoke 错误 details 完全同口径，FreeHub Provider 就绪后同样按 Key 冷却判定 degraded/exhausted） | `GET /api/harness/availability` |
| A FreeHub | `freehub_list` | `GET /api/harness/freehub` |
| B Provider | `provider_list/get/create/update/delete` | `GET/POST /api/harness/providers`、`GET/PATCH/DELETE /api/harness/providers/{id}` |
| C Key | `key_list/add/update/delete` | `GET/POST /api/harness/providers/{pid}/keys`、`PATCH/DELETE .../keys/{kid}`（删除同步清理 `Selector.manualPins` + `QuotaTracker`） |
| D Model | `model_list/upsert/delete` | `GET /api/harness/models`（providerId/managementMode/onlyAvailable/protocol/capability/modalityProfile/kind/quotaType/includeCombos 筛选）、`PUT/DELETE /api/harness/providers/{pid}/models/{mid}` |
| E 探测/调用 | `model_probe`（validate/key-test/protocol/capability/fetch-models）、`model_invoke`（text/multimodal/image-generate/image-edit/embedding，keyId 锁定，SSE 流 + `tinylab_trace` 尾事件；生成控制参数 maxTokens（兼容 max_tokens 别名；推理模型将 reasoning tokens 计入该预算）/temperature/topP（兼容 top_p 别名，topP 优先）/stop/seed 按目标模型协议自动注入正确位置：openai-compat→max_tokens/temperature/top_p/stop/seed，openai-responses→max_output_tokens/temperature/top_p，anthropic→max_tokens/temperature/top_p/stop_sequences，google→generationConfig.{maxOutputTokens,temperature,topP,stopSequences}） | `POST /api/harness/probe`、`POST /api/harness/invoke` |
| F Trace | `trace_list`、`trace_get`（structured/raw-jsonl/otlp-lite） | `GET /api/harness/traces`、`GET /api/harness/traces/{id}` |

自发现：`GET /api/harness/schema`（工具/资源/错误码/能力词表全量 JSON）+ `GET /.well-known/ai.json`（机器可读引导文档：mcpEndpoint/schemaEndpoint/authRequired/信任边界/直连提示，不泄露 token）+ `GET /api/harness`（根摘要，指引各端点）；MCP Resources：`tinylab://availability|freehub|providers|models|traces/recent|traces/{id}`。

**资源控制**：CRUD/MCP body 1 MiB；invoke body `MaxInvokeBodyMB`（默认 8）；探测/调用共享 semaphore（`MaxConcurrency`，默认 8，超限 `429 RATE_LIMITED`）；SSE 经 `ResponseController.SetWriteDeadline(0)` 豁免 WriteTimeout，context 超时 `StreamTimeoutSec`（默认 120s，上限 300s）。 Invoke 失败契约（返工轮定型）：上游 4xx/5xx 时仍返回结果对象，`error.details` 同时携带 `status`/`body`（捕获的响应体）/`traceId`（失败路径同样 Collect，waiters 不泄漏）；REST 层对 details 合并而非覆盖。combo fallback 时 `TraceID` 取最后一跳成功者（全失败取最后一跳，`pickTraceRecord`）；非钉选调用从 trace 记录回填实际使用的 `KeyID`。

## 6. FreeHub 只读守卫

`IsFreeHubProvider(p)`：`APIType∈{jethub,webhub}` 或 ID 前缀 `jethub-`/`webhub-`。

- 写操作（provider/key/model create/update/delete/upsert）→ `403 FREEHUB_READ_ONLY`（在 Service 层第一道拦截）。
- 探测/调用：JetHub 经进程内 ProxyHandler 真实桥接；WebHub 就绪（`ResolveSite` 成功）走真实调用，未就绪 → `503 FREEHUB_NOT_READY`，**绝不启动浏览器**（webhub 缺陷 24 约束）。
- `freehub_list` 只读视图：JetHub 账号池状态/余额摘要 + WebHub 站点就绪态 + 各自可用模型列表。

## 7. pinnedKeyID 探活闭环（`proxy/pinned_key.go` + `service.go`）

`key-test` / `keyId` 锁定经 `WithPinnedKey(ctx, keyID)` 注入：

1. `forwardWithRetry` 检测 ctx 钉选 → 绕过轮转/冷却/排除直接取该 Key；
2. 单次尝试不 failover；`retryState.pinned=true` 守卫 `handleNetworkError`/`handle429`/`handleUpstreamError` —— 钉选请求的失败**不写生产冷却态**（可选不污染）；
3. `errPinnedKeyNotFound` 终态 400（Key 不存在/不属于该 Provider）；
4. 结果映射 `recommendedAction: keep|cooldown_wait|disable|delete` + `traceId`（关联 TraceCache）。

## 8. Trace 链路（`trace_store.go` + `proxy/trace_sink.go` + `media_redact.go`）

- 生产面：`recordUsage`/`writeRequestLog` 落盘前统一 `RedactBodyForTrace`（二进制占位/JSON 结构化遍历/正则扫荡/multipart 占位/1 MiB 截断）——红线第 4 条。
- 内存面：proxy 净化后把 `usage.Entry` 经 `TraceSink` 投递 `TraceCache`（有界环形，记录已在 proxy 侧净化，缓存不再二次净化）；callID 经 `X-TinyLab-Trace-Call` 关联，`WaitCall` 安静窗口提前收口。
- 读取面：`trace_get` 内存 0ms 优先（`trace.enabled=false` 亦命中）+ 磁盘兜底（`FlushTraces` + `traces/req/<id>.jsonl`）；导出 structured/raw-jsonl/otlp-lite。 字段映射补齐（黑盒补强第 2 项）：providerId 为空时按 Provider 名称/前缀从 Registry 回查；inputTokens/outputTokens 为 0 而 respPayload 存在 usage（OpenAI prompt_tokens/completion_tokens、Anthropic input_tokens/output_tokens、Google usageMetadata）时自动回填（`extractUsageTokens`，trace_get 与 trace_list 摘要同口径；proxy recorder 已同步直落 `ProviderID`，回查仅兜历史/磁盘记录）。 响应头关联：携带 `X-TinyLab-Trace-Call` 的请求，proxy 响应带 `X-TinyLab-Trace-Id`（= reqID，正常路径与 pinnedFinalize 均设置；CORS expose 已暴露），客户端可免轮询直接关联 trace。

## 9. MCP Streamable HTTP（`mcp_handler.go`）

- `POST /mcp`：JSON-RPC 2.0 单条/批处理；通知返回 202；方法：`initialize`（协议版本 2025-03-26 + `Mcp-Session-Id` 下发——按**解析后的 method** 判定签发，参数含 "initialize" 字符串不误签）、`notifications/initialized`、`ping`、`tools/list`、`tools/call`（业务错误 → `result.isError`+`structuredContent`）、`resources/list`、`resources/read`（`tinylab://availability|freehub|providers|models|traces/recent|traces/{id}`）。协议错误：未知方法 `-32601`（**通知不响应**）、非法 JSON `-32700`、参数错误 `-32602`、`jsonrpc` 字段缺失/非 "2.0" 与空批处理 `-32600`（严格校验）、`resources/read` 目标不存在/读取失败 `-32002`（JSON-RPC error，非 result）。
- `GET /mcp`：Accept 协商——未含 `text/event-stream` → 直接 200 JSON 能力元信息（mcpEndpoint/schemaUrl/protocolVersion + 调用提示，不挂起）；明确含 → SSE 流，立即写 `: tinylab-mcp-ready` 注释帧并 Flush（首字节零等待），随后每 20s 心跳注释直至 context 取消。
- `DELETE /mcp`：会话关闭（幂等，恒 200）。
- 鉴权与 REST 同一中间件；body 1 MiB。

## 10. 变更维护清单

| 变更 | 同步点 |
|---|---|
| 新增工具/端点 | `service.go`（操作实现）+ `types.go`（`ToolMeta`/路由表）+ `http_handler.go`/`mcp_handler.go`（挂载）+ 本文 §5 表 + PROJECT_MAP §13s |
| 错误码增减 | `types.go` 错误码表 + schema 自发现输出 + 本文 §5 |
| 能力标签/profile 增减 | `types.go` 词表 + `model_modality_test.go` + 本文 §4 |
| 鉴权策略 | `auth.go` + `auth_mcp_test.go` + 本文 §3 |
| Trace 格式 | `trace_store.go` + `multimodal_trace_test.go` + 本文 §8 |
| 配置字段 | `config/types.go`+`defaults.go` + `config-registry-state-architecture.md` + 本文 §2/§5 |