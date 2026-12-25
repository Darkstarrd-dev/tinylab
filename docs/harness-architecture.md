# TinyLab Harness 架构 — AI 友好可用性管理端口（MCP + REST API）

> **最后核对（2026-12-25，Harness Batch 1 高危操作 UI 弹窗确认底座与 48→52 工具安全加固）：** 新增共享审批内核 `internal/approval/`（L0~L3 四级风险分级、`DefaultTimeout=120s`、活跃 UI 感知与 fail-closed `APPROVAL_NO_UI_CLIENT`、128-bit `uiConfirmNonce` 防 AI 自批）；新增 Web UI 专用端点 `internal/api/approvals/`（`GET /api/approvals/events`、`GET /api/approvals/pending`、`POST /api/approvals/{id}/resolve`，三道防线拒绝 `Authorization` 头、校验同源、ConstantTimeCompare 校验 nonce）；Harness 新增 4 个审批辅助工具（`approval_list`/`approval_status`/`approval_wait`/`approval_cancel`，总计 52 工具）与 5 个审批错误码（`APPROVAL_REQUIRED`/`APPROVAL_PENDING`/`APPROVAL_DENIED`/`APPROVAL_TIMEOUT`/`APPROVAL_NO_UI_CLIENT`），并对 12 个高危操作完成 L2/L3 加固；前端新增 `web/static/app-approval.js` 全局高优先级确认弹窗。历史轮次见 docs/changelog/harness-architecture.md。

## 1. 范围与结论

Harness 是 TinyLab 面向 AI 代理（而非人类用户）的管理端口：把 Web UI 背后的可用性管理面（Provider/Key/Model CRUD、健康探测、全模态调用、Trace）以机器可读契约暴露，供外部 AI 编排系统直接操作 TinyLab 实例。

- **单核双协议**：`internal/harness.Service` 是唯一实现；REST（`http.Handler`）与 MCP（JSON-RPC 2.0）都是它的薄外壳。
- **零新增第三方依赖**：MCP Streamable HTTP 用标准库 `encoding/json` + `net/http` 实现（`mcp_handler.go`）。
- **安全红线**（违反即返工级）：
  1. 任何接口/Trace 不返回明文 API Key（DTO 只有掩码 + 12 位 SHA-256 指纹）；
  2. FreeHub（JetHub）写操作一律 `403 FREEHUB_READ_ONLY`；未就绪 `503 FREEHUB_NOT_READY`，绝不触发登录/浏览器；
  3. `config.yaml` 落盘跳过 jethub 动态桥接 Provider（`config.stripBridgedProviders`）；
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

## 5. 48 工具 / REST 端点

统一信封：成功 `{"ok":true,"data":...}`，失败 `{"ok":false,"error":{"code","message","retryable","details"}}`；MCP 业务错误 → `result:{isError:true, content, structuredContent}`。错误码 22 个：原 14 个及 `ENGINE_CONTROL_DISABLED`(403)/`ENGINE_BUSY`(409)/`ENGINE_EXTERNAL_NOT_MANAGED`(409)/`ENGINE_PORT_OCCUPIED_EXTERNAL`(409)/`ENGINE_START_FAILED`(500)/`ENGINE_STOP_FAILED`(500)/`ENGINE_NOT_READY`(503)/`ENGINE_PREFLIGHT_FAILED`(422)。

| 组 | 工具 | REST |
|---|---|---|
| A 可用性 | `availability_overview`（每 Provider 附运行时健康态 healthStatus ready/degraded/exhausted/unready + cooldownKeyCount + nextCooldownResetSec + lastError；模型可用判定与 `model_list?onlyAvailable` 共用 `isModelAvailable` 单一入口：Provider 激活态 + 普通 Provider 活跃未全冷却 Key + FreeHub 桥接就绪态；Key 冷却统计经 `keyCooldownStats` 与 Invoke 错误 details 完全同口径，FreeHub Provider 就绪后同样按 Key 冷却判定 degraded/exhausted） | `GET /api/harness/availability` |
| A FreeHub | `freehub_list` | `GET /api/harness/freehub` |
| A FreeHub claim/credit | `freehub_balance`（渠道级聚合 + lastClaim 快照（空 unit 归一 credit）+ claimable 能力位；**两维度分离**——响应无任何模型可用性字段，note 明示口径；providerId 前缀/裸形均可内部归一）、`freehub_claim`（单渠道每日领取；accountId 省略 = 全部启用+凭据账号串行 ≥500ms；dryRun 零上游；includeOnboardingTasks opt-in；zcode 结构化 skipped）、`freehub_claim_all`（全部已启用可领渠道批量；≥500ms 串行 + 120s 预算；单账号失败不阻断；already-claimed 幂等） | `GET /api/harness/freehub/balance`、`POST /api/harness/freehub/claim`、`POST /api/harness/freehub/claim-all`（claim-all 空 body 合法） |
| B Provider | `provider_list/get/create/update/delete` | `GET/POST /api/harness/providers`、`GET/PATCH/DELETE /api/harness/providers/{id}` |
| C Key | `key_list/add/update/delete` | `GET/POST /api/harness/providers/{pid}/keys`、`PATCH/DELETE .../keys/{kid}`（删除同步清理 `Selector.manualPins` + `QuotaTracker`） |
| D Model | `model_list/upsert/delete` | `GET /api/harness/models`（providerId/managementMode/onlyAvailable/protocol/capability/modalityProfile/kind/quotaType/includeCombos 筛选）、`PUT/DELETE /api/harness/providers/{pid}/models/{mid}` |
| E 探测/调用 | `model_probe`（validate/key-test/protocol/capability/fetch-models）、`model_invoke`（text/multimodal/image-generate/image-edit/embedding，keyId 锁定，SSE 流 + `tinylab_trace` 尾事件；生成控制参数 maxTokens（兼容 max_tokens 别名；推理模型将 reasoning tokens 计入该预算）/temperature/topP（兼容 top_p 别名，topP 优先）/stop/seed 按目标模型协议自动注入正确位置：openai-compat→max_tokens/temperature/top_p/stop/seed，openai-responses→max_output_tokens/temperature/top_p，anthropic→max_tokens/temperature/top_p/stop_sequences，google→generationConfig.{maxOutputTokens,temperature,topP,stopSequences}） | `POST /api/harness/probe`、`POST /api/harness/invoke` |
| F Monitor & Trace | `monitor_snapshot`（总览/在途含 `stuckSuspected`/配额/冷却锁/最近错误，绝不暴露本地脱敏开关或宿主机路径）、`trace_dates`、`trace_diagnose`（窗口/按日错误聚类 + p50/p95 + 关联 Key 实时锁态 + 排查建议）、`trace_session`（会话时间线与切换点）、`trace_list`（`source=memory\|disk\|all` + `origin/provider/model/keyId/sessionKey/provenance/onlyErrors/includeInflight/dedup/q`）、`trace_get`（`structured\|raw-jsonl\|otlp-lite`，含 `attempts[]`、`bodyView=preview\|raw\|none` SSE 折叠摘要与 8KiB/64KiB 上限） | `GET /api/harness/monitor/snapshot`、`GET /api/harness/traces`、`GET /api/harness/traces/dates`、`GET /api/harness/traces/diagnose`、`GET /api/harness/traces/sessions/{sessionKey}`、`GET /api/harness/traces/{id}` |
| G Combo | `combo_list/get/create/update/delete/reorder`（update 支持改名、策略、模型增删与排序 `models`、组合级开关 `disabled`、单模型开关 `disabledModels`；delete 同步清理 QuickSlot 陈旧引用；reorder 按 `ids` 重排列表顺序） | `GET/POST /api/harness/combos`、`GET/PATCH/DELETE /api/harness/combos/{id}`、`POST /api/harness/combos/reorder` |
| H QuickSlot | `quickslot_list/get/create/update/delete/reorder`（list 按 `order` 升序；update 支持改名、模型增删与排序 `models` [自动跟随原选中模型]、槽位级开关 `disabled`、单模型开关 `disabledModels`、`order` 与活跃模型 `selectedIndex`/`selectedModel` 切换；reorder 重排并重赋 1..N `order`） | `GET/POST /api/harness/quickslots`、`GET/PATCH/DELETE /api/harness/quickslots/{id}`、`POST /api/harness/quickslots/reorder` |
| I 本地引擎 | `engine_guide/engine_config/engine_upsert/engine_delete/engine_list/engine_status/engine_start/engine_stop/engine_stop_all/engine_logs`；`engine_upsert`/`engine_delete` 支持热重载 Manager 无需重启；`engine_guide` 面向无文档 AI 智能体返回实时使用指南与调用示例；`engine_list` 附带 `guideEndpoint`/`usageHint`，生命周期错误附带 `details.hint`；启停复用 Manager 的 preflight、exclusiveGroup、singleflight、Job Object 和外部进程保护；readOnly 或控制未启用时仅指南/配置/列表/状态/日志，写操作 403 | `GET /api/harness/engines/guide`、`GET /api/harness/engines/config`、`PUT/DELETE /api/harness/engines/{id}`、`GET /api/harness/engines`、`GET /api/harness/engines/{id}/status`、`POST /api/harness/engines/{id}/start`、`POST /api/harness/engines/{id}/stop`、`POST /api/harness/engines/stop-all`、`GET /api/harness/engines/{id}/logs` |

自发现：`GET /api/harness/schema`（工具/资源/错误码/能力词表全量 JSON）+ `GET /.well-known/ai.json`（机器可读引导文档：mcpEndpoint/schemaEndpoint/enginesGuideEndpoint/authRequired/信任边界/直连提示，不泄露 token）+ `GET /api/harness`（根摘要，指引各端点含 `enginesGuide`）；MCP Resources（14 个）：`tinylab://availability|freehub|providers|models|combos|quickslots|engines|engines/guide|monitor/snapshot|monitor/inflight|traces/dates|traces/errors|traces/recent|traces/{id}`。`availability_overview` 的 `engineState` 是同一只读列表视图。

**资源控制**：CRUD/MCP body 1 MiB；invoke body `MaxInvokeBodyMB`（默认 8）；探测/调用共享 semaphore（`MaxConcurrency`，默认 8，超限 `429 RATE_LIMITED`）；SSE 经 `ResponseController.SetWriteDeadline(0)` 豁免 WriteTimeout，context 超时 `StreamTimeoutSec`（默认 120s，上限 300s）。 Invoke 失败契约（返工轮定型）：上游 4xx/5xx 时仍返回结果对象，`error.details` 同时携带 `status`/`body`（捕获的响应体）/`traceId`（失败路径同样 Collect，waiters 不泄漏）；REST 层对 details 合并而非覆盖。combo fallback 时 `TraceID` 取最后一跳成功者（全失败取最后一跳，`pickTraceRecord`）；非钉选调用从 trace 记录回填实际使用的 `KeyID`。

## 6. FreeHub 只读守卫

`IsFreeHubProvider(p)`：`APIType==jethub` 或 ID 为 `jethub`/前缀 `jethub-`（大小写/空白归一；webhub 已移除）。

- 写操作（provider/key/model create/update/delete/upsert）→ `403 FREEHUB_READ_ONLY`（在 Service 层第一道拦截）。
- 探测/调用：JetHub 经进程内 ProxyHandler 真实桥接；未就绪 → `503 FREEHUB_NOT_READY`，**绝不触发登录/浏览器**。
- `freehub_list` 只读视图：JetHub 桥接 Provider 的前缀/可用模型列表/就绪状态（webhub 条目已随模块移除）。
- **枚举口径（feat/freehub-adjust B+D+E）**：`model_list` / `availability_overview` / `freehub_list` 仅列**已启用**的 jethub provider——`FreeHubView.JethubEnabled` 以 manager 真相复核（防 SyncKeys 异步 hook 的毫秒级注册表残留窗口）；其模型列表本身已是「目录 ∩ EnabledModels」（D 门控在 SyncKeys 收口）。`JethubReady` = 已启用 + ≥1 可路由账号（SyncKeys 选号池口径）。`provider_list`/`provider_get` 是管理视图，不做启用态过滤（决策 3 管理面保留）。
- **claim/credit 工具例外（feat/harness-claim-credit，决策 a）**：`freehub_claim`/`freehub_claim_all` 是上游「领取收益」操作——**不过 checkFreeHubWrite**（该守卫防「写 TinyLab 配置」；claim 不写 config.yaml，过了会恒 403 误杀全部目标渠道），也**不受 harness.readOnly 拦**（与 probe/invoke 有真实副作用不拦的先例一致）。门控 = `JethubEnabled` + 账号级 enabled∧有凭据（**不用 JethubReady 前置**——HasRoutableAccount 口径过严：永久锁/policyBlocked 账号不能推理但可能可 claim）。禁用 provider 在 balance 面不可见、claim 返回 503 `FREEHUB_NOT_READY` reason=disabled。`freehub_balance` 只读。响应红线：无任何 key 材料字段；`freehub_balance` 无任何模型可用性字段（两维度分离——渠道级 credit ≠ 模型级可用性，note 明示口径）。claim 走与 web handler **同一套 core claim 函数**（jethub 统一分发入口，继承 already-claimed 幂等/设备代次/Cap PoW/时区/refresh 前置/余额缓存失效副作用）；zcode 是唯一 AI 不可控 claim（真实浏览器载体页），结构化 skipped reason=requiresBrowserCarrier（决策 c）。
- **providerId 口径与摘桥态（P2 修复轮，2026-12-21）**：三工具 providerId 统一接受 `jethub-` 前缀与裸渠道 id 两形态（`freeHubCanonicalProviderID` 内部归一：注册表命中或 FreeHubView 认得该产品——含摘桥/禁用态；types.go schema 描述与行为同步）。禁用 provider 会被摘桥（移出注册表）——`freeHubResolveForClaim` 的 `!found` 分支经 `FreeHubView.ProviderClaimMeta`（manager 真相，摘桥态仍可用）区分：已知产品且禁用 → `503 FREEHUB_NOT_READY` reason=disabled（设计 §2.3，与 invoke 口径一致，AI 客户端不会把「被禁用」误读为「不存在」，P2-1）；真不存在 → 404。`lastClaim` 视图把空快照 unit 归一为 `"credit"`（`effectiveClaimUnit`，与 `balance.groups[].unit` 同口径，P2-2）；`coversToday` **视图层**按契约 nil→true 显式化（`effectiveCoversToday`，裁决 a：存储层如实、显式 false 保留——面向 AI 消费显式值比「字段缺失+约定」更不易误读）。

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

- `POST /mcp`：JSON-RPC 2.0 单条/批处理；通知返回 202；方法：`initialize`（协议版本 2025-03-26 + `Mcp-Session-Id` 下发——按**解析后的 method** 判定签发，参数含 "initialize" 字符串不误签）、`notifications/initialized`、`ping`、`tools/list`、`tools/call`（业务错误 → `result.isError`+`structuredContent`）、`resources/list`、`resources/read`（`tinylab://availability|freehub|providers|models|combos|quickslots|engines|traces/recent|traces/{id}`）。协议错误：未知方法 `-32601`（**通知不响应**）、非法 JSON `-32700`、参数错误 `-32602`、`jsonrpc` 字段缺失/非 "2.0" 与空批处理 `-32600`（严格校验）、`resources/read` 目标不存在/读取失败 `-32002`（JSON-RPC error，非 result）。
- `tools/call` 经 `CallToolContext(r.Context(), ...)` 传播取消/截止时间；engine Start/Stop/StopAll 在共享方法内再施加 Manager 或 fake view 提供的有限控制预算，不绕过该边界。
- `GET /mcp`：Accept 协商——未含 `text/event-stream` → 直接 200 JSON 能力元信息（mcpEndpoint/schemaUrl/protocolVersion + 调用提示，不挂起）；明确含 → SSE 流，立即写 `: tinylab-mcp-ready` 注释帧并 Flush（首字节零等待），随后每 20s 心跳注释直至 context 取消。
- `DELETE /mcp`：会话关闭（幂等，恒 200）。
- 鉴权与 REST 同一中间件；body 1 MiB。

## 10. 变更维护清单

| 变更 | 同步点 |
|---|---|
| 新增工具/端点 | `service.go`（操作实现）+ `types.go`（`ToolMeta`/路由表）+ `http_handler.go`/`mcp_handler.go`（挂载）+ 本文 §5 表 + PROJECT_MAP §13s |
| 新增本地引擎控制面 | `engines.go`（LocalEngineView/REST/MCP Shared methods/控制预算）+ `service.go`（Deps/CallTool/CallToolContext/availability engineState）+ `mcp_handler.go`（请求 context 传播）+ `types.go`（6 工具/资源/错误码）+ app `localEngineView` 装配 + `engines_test.go` |
| provider_update 运行时覆盖重算 | `service.go::saveConfigAndReload` 在持久化后 reload 同一配置快照，触发 app registry reload hook；`local_engine_provider_test.go` 覆盖 BaseURL 非 loopback/loopback 切换与权限重算 |
| 新增/修改 FreeHub claim/快照 | `freehub_credit.go`（3 工具 + FreeHubView 本地类型）+ `service.go`（接口扩展 + CallTool）+ `types.go`（工具表）+ `http_handler.go`（挂载）+ app 桥接 `harness_freehub.go` + jethub 数据面 `claim_snapshot.go`/`claim_dispatch.go`（**21 家分发表——新增渠道 claim 路由必须同步**）+ 本文 §5/§6 + jethub-architecture §2.2 |
| 错误码增减 | `types.go` 错误码表 + schema 自发现输出 + 本文 §5 |
| 能力标签/profile 增减 | `types.go` 词表 + `model_modality_test.go` + 本文 §4 |
| 鉴权策略 | `auth.go` + `auth_mcp_test.go` + 本文 §3 |
| Trace 格式 | `trace_store.go` + `multimodal_trace_test.go` + 本文 §8 |
| 配置字段 | `config/types.go`+`defaults.go` + `config-registry-state-architecture.md` + 本文 §2/§5 |