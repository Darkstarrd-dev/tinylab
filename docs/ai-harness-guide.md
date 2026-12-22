# TinyLab AI Harness 使用说明 — 外部 AI Agent / MCP 客户端 / 自动化接入指南

> 面向：外部 AI Agent、MCP 客户端（Claude Desktop / Cline / 任意 Streamable HTTP MCP 实现）、自动化 Harness 与脚本。
> 对应实现：`internal/harness/`（架构基线见 [`harness-architecture.md`](harness-architecture.md)）。本文所有端点、参数名、JSON 字段与错误码均与实现逐项核对，可直接照抄使用。

---

## 0. 零配置自发现入口

TinyLab 主服务默认监听 `http://127.0.0.1:20128`（跟随 `server.port` 配置；Harness 也可经 `harness.port` 独占端口）。**无需任何配置即可使用**：默认 `harness.port = 0` 时 Harness 路由直接挂载在主服务上。

> ⚠️ **直连提示**：连接本机回环端口时**请绕过系统 HTTP 代理直连**（`NO_PROXY=127.0.0.1,localhost` / `--noproxy '*'` / Python `ProxyHandler({})`）。本机代理常劫持回环请求（实测返回 Cloudflare 302），导致误判服务不可用。自发现文档中的 `directConnectionNote` 字段也携带此提示。

| 入口 | 方法 | 说明 |
|---|---|---|
| `/.well-known/ai.json` | GET | **机器可读引导文档**（惯例路径，AI Agent 第一跳）：服务名、版本、`buildCommit`（运行版本短 sha）、`mcpEndpoint`、`schemaEndpoint`、`authRequired`、信任边界、直连提示 |
| `/api/harness` | GET | 根摘要路由：指向各入口的端点地图 |
| `/api/harness/schema` | GET | **完整自发现 Schema**：39 工具/端点的参数 Schema、错误码表、modalityProfile 映射 |
| `/mcp` | GET | MCP SSE 通道协商：不带 `Accept: text/event-stream` → 立即返回 200 JSON 能力元信息（不挂起）；带该 Accept 头 → 建立 SSE（首帧 `: tinylab-mcp-ready` 注释 + 每 20s 心跳） |

`GET /.well-known/ai.json` 响应示例（统一信封包裹，字段与实现一致）：

```json
{
  "ok": true,
  "data": {
    "name": "TinyLab Harness",
    "version": "1.0.0",
    "buildCommit": "194c4b0",
    "description": "TinyLab AI 友好可用性管理端口：MCP Streamable HTTP + Harness REST API（Provider/Key/Model 管理、本地引擎控制、探测、全模态调用、Trace）。",
    "mcpEndpoint": "/mcp",
    "mcpTransport": "streamable-http",
    "mcpMethods": "POST /mcp（JSON-RPC 2.0：initialize、ping、tools/list、tools/call、resources/list、resources/read；GET /mcp 为 SSE 通道，DELETE /mcp 关闭会话）",
    "protocolVersion": "2025-03-26",
    "schemaEndpoint": "/api/harness/schema",
    "rootEndpoint": "/api/harness",
    "authRequired": false,
    "auth": {
      "type": "bearer",
      "note": "authRequired=true 时请求需携带 Authorization: Bearer <harness.token>；Host/Origin 必须为本机回环（127.0.0.1/localhost/[::1]）"
    },
    "trustBoundary": "loopback-only：仅绑定 127.0.0.1，Host/Origin 回环白名单防 DNS Rebinding，不向局域网暴露",
    "directConnectionNote": "Connect directly to loopback bypassing any system HTTP proxy",
    "tools": 39,
    "resources": 9
  }
}
```

**统一响应信封**（所有 REST 端点）：

- 成功：`{ "ok": true, "data": ... }`
- 失败：`{ "ok": false, "error": { "code": "...", "message": "...", "retryable": false, "details": {...} } }`

**统一 MCP 信封**（`POST /mcp` 的 `tools/call` 结果）：业务错误按 MCP 规范返回 `result: { "isError": true, "content": [...], "structuredContent": { "ok": false, "error": {...} } }`（结构化承载同一错误信封），协议层错误才用 JSON-RPC `error` 对象。

---

## 1. MCP Streamable HTTP 接入（协议版本 2025-03-26）

端点：`POST /mcp`（JSON-RPC 2.0，纯标准实现，零第三方 SDK）。辅助：`GET /mcp`（SSE 通道/能力元信息）、`DELETE /mcp`（会话终止，幂等返回 `{"ok":true}`）。

会话：`initialize` 成功后服务端签发 `Mcp-Session-Id` 响应头；服务端无状态处理后续请求（会话头为可选粘性提示）。

### 1.1 最小接入序列

```jsonc
// ① initialize
{ "jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
    "protocolVersion": "2025-03-26",
    "capabilities": {},
    "clientInfo": { "name": "my-agent", "version": "1.0" } } }
// → result 含 protocolVersion / capabilities / serverInfo；响应头 Mcp-Session-Id

// ② 握手完成通知（无 id，服务端不回响应）
{ "jsonrpc": "2.0", "method": "notifications/initialized" }

// ③ 列出工具（39 个，含完整 inputSchema）
{ "jsonrpc": "2.0", "id": 2, "method": "tools/list" }

// ④ 调用工具（业务错误走 result.isError，不是 JSON-RPC error）
{ "jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": {
    "name": "availability_overview", "arguments": {} } }

// ⑤ 资源
{ "jsonrpc": "2.0", "id": 4, "method": "resources/list" }
{ "jsonrpc": "2.0", "id": 5, "method": "resources/read", "params": {
    "uri": "tinylab://availability" } }

// ⑥ 心跳
{ "jsonrpc": "2.0", "id": 6, "method": "ping" }
```

支持的方法：`initialize`、`notifications/initialized`、`ping`、`tools/list`、`tools/call`、`resources/list`、`resources/read`。空批处理 `[]` 返回 `-32600`；未知方法的通知不返回响应；`resources/read` 失败返回 JSON-RPC error（`-32002`）。

### 1.2 MCP Resources（9 个，只读 JSON）

| URI | 内容 |
|---|---|
| `tinylab://availability` | 全局可用性总览（JSON） |
| `tinylab://freehub` | Free Hub 只读视图（JSON） |
| `tinylab://providers` | Provider 列表（JSON，无 Key 明文） |
| `tinylab://models` | 模型列表（JSON，含能力/协议维度） |
| `tinylab://combos` | Combo 列表（JSON） |
| `tinylab://quickslots` | QuickSlot 列表（JSON，按 order 升序） |
| `tinylab://engines` | 本地引擎只读状态列表（JSON） |
| `tinylab://traces/recent` | 最近 Trace 列表（JSON） |
| `tinylab://traces/{id}` | 单条 Trace 详情（JSON） |

---

## 2. 安全边界与鉴权策略

| 机制 | 行为 |
|---|---|
| **仅回环** | 只绑定 `127.0.0.1`；`Host` 与（若存在）`Origin` 必须为 `127.0.0.1` / `localhost` / `[::1]`，否则 `401 UNAUTHORIZED`（防 DNS Rebinding）。独立于 Web UI 的 Cookie/CSRF 体系 |
| **Bearer Token** | `harness.token` 非空时须携带 `Authorization: Bearer <token>`（常量时间校验）；token 纳入 `config.yaml` 静态加密，`GET /api/settings` 仅回 `hasToken: bool` |
| **Fail-Closed** | `security.passwordEnabled == true` 且未配置 `harness.token` → 所有 Harness 端点 `401 AUTH_TOKEN_REQUIRED`（管理 UI 有密码时 AI 端口绝不裸奔） |
| **零配置直连** | 未开密码且未配 token → 本机回环直接可用（`authRequired: false`） |
| **只读模式** | `harness.readOnly == true` → 配置写操作 `403 READ_ONLY_MODE`（invoke/probe/freehub_claim* 有真实副作用但不拦，见下两行） |
| **FreeHub claim 例外** | `freehub_claim`/`freehub_claim_all` 是上游「领取收益」操作：不过 `FREEHUB_READ_ONLY`（该守卫只拦配置写）、也不受 readOnly 拦（与 invoke/probe 同先例）；门控 = provider 已启用 + 账号启用∧有凭据。`freehub_balance` 只读。三工具响应均无 key 材料字段；balance 响应无模型可用性字段（两维度分离） |
| **API Key 只写不读** | 任何接口/Trace **绝不返回 Key 明文**：`key_list` 等仅回掩码 + 指纹 + 健康元数据；`key_add`/`key_update` 的 `key` 字段只进不出 |
| **FreeHub 严格只读** | JetHub（`APIType=jethub`，前缀 `jethub-`）的一切 Provider/Key/Model 写操作 → `403 FREEHUB_READ_ONLY`；仅开放状态/模型展示与经由真实代理的调用/测试/Trace |
| **FreeHub 不弹窗** | FreeHub Provider 未就绪时调用返回 `503 FREEHUB_NOT_READY`，**绝不自动启动浏览器/触发登录** |
| **Trace 媒体净化** | 多模态/图像/视频/multipart/二进制在写入 Trace 与请求日志前统一净化截断（`internal/proxy/media_redact.go`） |
| **资源限制** | CRUD / MCP body 上限 1 MiB；`/api/harness/invoke` 上限 8 MiB（`harness.maxInvokeBodyMB` 可配）；探测与调用共享并发 semaphore（默认 8，超限 `429 RATE_LIMITED`） |

---

## 3. 39 个核心工具 / REST 端点速查表

MCP `tools/call` 的 `name` 与下表工具名一一对应；REST 路径与之等价（`{id}` 等占位符替换为实际值）。

### A. 全局可用性与 FreeHub 只读视图

| 工具 | REST | 说明 |
|---|---|---|
| `availability_overview` | `GET /api/harness/availability` | 每个 Provider 的 Key/模型计数、可用模型数、FreeHub 就绪状态、运行时健康（`healthStatus`: ready/degraded/exhausted/unready、`cooldownKeyCount`、`nextCooldownResetSec`、`lastError`）与 Combo 摘要 |
| `freehub_list` | `GET /api/harness/freehub` | JetHub 只读视图：桥接 Provider、前缀、模型清单（仅**已启用** provider 与**已开启**模型）、就绪状态（已启用 + ≥1 可路由账号）。绝不返回凭据 |
| `freehub_balance` | `GET /api/harness/freehub/balance?providerId=` | Free Hub 余额：渠道级当前值（credit 维度聚合，120s/15s TTL 缓存）+ 领后快照 `lastClaim` + `claimable` 能力位。**两维度分离**：响应不含任何模型可用性字段（模型可用性用 `availability_overview`）。providerId 省略 = 全部已启用且有余额数据面的渠道 |
| `freehub_claim` | `POST /api/harness/freehub/claim` | 单渠道每日领取（与 web 面板同一套 core claim 函数；already-claimed 幂等）。accountId 省略 = 该渠道全部启用+凭据账号串行（≥500ms）；`dryRun` 零上游调用；`includeOnboardingTasks` opt-in 附加一次性新人任务（默认关）。zcode → 结构化 skipped（需真实浏览器载体页，引导面板手动）。**不受 readOnly 拦**（上游领取收益操作；见 §2 claim 例外行） |
| `freehub_claim_all` | `POST /api/harness/freehub/claim-all` | 全部已启用可领渠道批量每日领取：串行 ≥500ms + 120s 总预算（超预算 skipped reason=budget-exhausted）；单账号失败不阻断；禁用渠道不可见；无 claim 能力渠道与 zcode 列入 skipped。`dryRun` 零上游调用。部分成功是正常态（summary 计数 + 逐条明细） |

### B. Provider CRUD（FreeHub 严禁写操作）

| 工具 | REST | 关键参数 |
|---|---|---|
| `provider_list` | `GET /api/harness/providers` | —（不含 Key 明文） |
| `provider_get` | `GET /api/harness/providers/{id}` | `id` |
| `provider_create` | `POST /api/harness/providers` | `name`、`prefix`*、`baseUrl`*、`apiType`（openai/anthropic/nim/空）、`isActive`、`rotationStrategy`（fill-first/round-robin/failover） |
| `provider_update` | `PATCH /api/harness/providers/{id}` | `id`* + 任意字段 |
| `provider_delete` | `DELETE /api/harness/providers/{id}` | `id`*（同步清理 Combo/QuickSlot 陈旧引用） |

（`*` = 必填）

### C. API Key 增删与健康闭环（只写不读明文，仅限普通 Provider）

| 工具 | REST | 关键参数 |
|---|---|---|
| `key_list` | `GET /api/harness/providers/{providerId}/keys` | `providerId`*（掩码 + 指纹 + 健康状态，绝不含明文） |
| `key_add` | `POST /api/harness/providers/{providerId}/keys` | `providerId`*、`key`*（明文仅写入，永不回显）、`name`、`priority`、`isActive`、`account` |
| `key_update` | `PATCH /api/harness/providers/{providerId}/keys/{keyId}` | `providerId`*、`keyId`*（部分更新/轮换） |
| `key_delete` | `DELETE /api/harness/providers/{providerId}/keys/{keyId}` | `providerId`*、`keyId`（缺省 + `keyIds` 数组 = 批量；同步清理 `Selector.manualPins` 与 `QuotaTracker`） |

### D. Model CRUD 与多维筛选（协议 × 能力正交）

| 工具 | REST | 关键参数 |
|---|---|---|
| `model_list` | `GET /api/harness/models` | `providerId`、`managementMode`（manual/freehub/all）、`onlyAvailable`、`protocol`、`capability`、`modalityProfile`、`kind`（text/image/embedding）、`quotaType`、`includeCombos`；jethub provider 仅列**已启用**的（其模型清单 = 已开启模型） |
| `model_upsert` | `PUT /api/harness/providers/{providerId}/models/{modelId}` | `providerId`*、`modelId`*、`modalityProfile`（展开为 capabilities + kind）、`capabilities`（原子标签，显式覆盖） |
| `model_delete` | `DELETE /api/harness/providers/{providerId}/models/{modelId}` | `providerId`*、`modelId`* |

**请求协议**（传输格式）：文本侧 `openai-compat` / `openai-responses` / `anthropic` / `google` / `openai-embedding`；图像侧 `image:gpt` / `image:xai` / `image:modelscope` / `image:sensenova`。

**原子能力标签**：`text` / `vision` / `video` / `audio` / `image-generate` / `image-edit` / `embedding` / `reasoning` / `tools`。

**`modalityProfile` 快捷映射**（7 个，与协议正交）：

| profile | 展开 capabilities | kind |
|---|---|---|
| `text-only` | `[text]` | text |
| `text+image` | `[text, vision]` | text |
| `text+image+video` | `[text, vision, video]` | text |
| `image-generate` | `[image-generate]` | image |
| `image-edit` | `[image-edit]` | image |
| `image-generate+edit` | `[image-generate, image-edit]` | image |
| `embedding` | `[embedding]` | embedding |

### E. 探测、单 Key 测活与全模态调用

| 工具 | REST | 说明 |
|---|---|---|
| `model_probe` | `POST /api/harness/probe` | `mode`: `validate` \| `key-test` \| `protocol` \| `capability` \| `fetch-models`；`providerId`* + `modelId`（key-test/protocol/capability 必填）；`keyId`/`keyIds` 钉选（key-test 缺省 = 全部活跃 Key 逐个钉选）；`capability` 模式内置极小合法 PNG 探针 |
| `model_invoke` | `POST /api/harness/invoke` | 全模态调用，见 §4.3 |

**`key-test` 语义**：走进程内 `pinnedKeyID`——绕过轮询、单次尝试不 failover、不污染生产冷却态；返回 `recommendedAction` 与 `traceId`：

| recommendedAction | 含义（探活状态映射） |
|---|---|
| `keep` | 健康（2xx），或瞬时错误（网络错误/408/504/其他 4xx-5xx）可重试 |
| `cooldown_wait` | 429 限流，等待冷却 |
| `disable` | 401/403/402 凭据被拒或余额耗尽 |
| `delete` | 404 上游资源永久消失 |

### F. 完整链路 Trace 查询与导出

| 工具 | REST | 关键参数 |
|---|---|---|
| `trace_list` | `GET /api/harness/traces` | `limit`（缺省 50）、`provider`、`model`、`status`（success/error）、`q`（全文模糊） |
| `trace_get` | `GET /api/harness/traces/{id}` | `id`*、`format`: `structured`（缺省）\| `raw-jsonl` \| `otlp-lite`；内存 TraceCache 0ms 优先 + 磁盘兜底 |

`structured` 格式含 `providerId`、`inputTokens`/`outputTokens`/`totalTokens`（底层为 0 但响应含 usage 时自动回填，兼容 OpenAI/Anthropic/Google 三种 usage 形状）。

**Trace 关联**：代理响应头 `X-TinyLab-Trace-Id` 与 Harness 的 traceId 同源；`model_invoke` 流式响应末尾附 `event: tinylab_trace` 尾事件（traceId + 摘要，`includeTrace` 时附完整记录）。

### G. Combo 管理（读取、增删、开关、排序）

| 工具 | REST | 关键参数 |
|---|---|---|
| `combo_list` | `GET /api/harness/combos` | —（按配置顺序返回全部 Combo，含策略、模型顺序、开关、单模型禁用列表与 `availableModelCount`） |
| `combo_get` | `GET /api/harness/combos/{id}` | `id`* |
| `combo_create` | `POST /api/harness/combos` | `name`*（唯一调用名）、`id`（省略自动生成）、`strategy`（`fallback` \| `round-robin` \| `greedy-squirrel`，缺省 `fallback`）、`models`（有序 `prefix/modelId` 列表）、`disabled`、`disabledModels` |
| `combo_update` | `PATCH /api/harness/combos/{id}` | `id`* + 部分更新：`name`、`strategy`、`models`（覆盖，用于组内模型增删与重排）、`disabled`（组合级开关）、`disabledModels`（单模型级开关） |
| `combo_delete` | `DELETE /api/harness/combos/{id}` | `id`*（同步清理 QuickSlot 中指向该 Combo 的陈旧引用） |
| `combo_reorder` | `POST /api/harness/combos/reorder` | `ids`*（按目标顺序排列的 Combo ID 数组；未列出的既有项保序追加末尾） |

### H. QuickSlot 管理（读取、增删、开关、排序与活跃模型切换）

| 工具 | REST | 关键参数 |
|---|---|---|
| `quickslot_list` | `GET /api/harness/quickslots` | —（按 `order` 升序返回全部 QuickSlot，含 `selectedIndex` 与当前活跃模型 `selectedModel`） |
| `quickslot_get` | `GET /api/harness/quickslots/{id}` | `id`* |
| `quickslot_create` | `POST /api/harness/quickslots` | `name`*（唯一调用名）、`id`（省略自动生成）、`models`（有序 `prefix/modelId` 或 Combo 名列表）、`disabled`、`disabledModels`、`order`（省略自动取 `maxOrder+1`）、`selectedIndex` / `selectedModel` |
| `quickslot_update` | `PATCH /api/harness/quickslots/{id}` | `id`* + 部分更新：`name`、`models`（覆盖，用于槽内模型增删与重排，自动跟随原选中模型）、`disabled`（槽位级开关）、`disabledModels`（单模型级开关）、`order`、`selectedIndex`（越界钳制）、`selectedModel`（按模型名切换） |
| `quickslot_delete` | `DELETE /api/harness/quickslots/{id}` | `id`* |
| `quickslot_reorder` | `POST /api/harness/quickslots/reorder` | `ids`*（按目标顺序重排 QuickSlot 并重赋连续 `1..N` 的 `order`；未列出的既有项按原序顺延追加末尾） |

> 所有 Combo / QuickSlot 写操作受 `harness.readOnly` 全局只读守卫保护（开启时返回 `403 READ_ONLY_MODE`）。

### I. 本地引擎控制面（阶段 3）

| 工具 | REST | 关键参数 / 行为 |
|---|---|---|
| `engine_list` | `GET /api/harness/engines` | 只读列表，含 `enabled`、`controlEnabled`、`readOnly` 和按 ID 排序的引擎快照 |
| `engine_status` | `GET /api/harness/engines/{id}/status` | `engineId`（MCP） / 路径 `{id}`（REST），只读状态 |
| `engine_start` | `POST /api/harness/engines/{id}/start` | 白名单 `engineId/profile/modelId/forceSwitch/overrides`；复用 Manager preflight、互斥组和单flight |
| `engine_stop` | `POST /api/harness/engines/{id}/stop` | 只停止本 Manager 拥有的 Job；`ErrNotRunning` 幂等成功，外部占用返回错误且不 terminate |
| `engine_stop_all` | `POST /api/harness/engines/stop-all` | 复用 Manager `ShutdownAll`，不探测或终止外部进程 |
| `engine_logs` | `GET /api/harness/engines/{id}/logs` | 读取有界环形日志；MCP `engineId` 可省略读全局日志 |

`availability_overview` 附带只读 `engineState`，与 `engine_list` 同源。`harness.readOnly` 或 `localEngines.enabled=false` 时，列表/状态/日志仍可读，启停返回 `403 READ_ONLY_MODE` 或 `403 ENGINE_CONTROL_DISABLED`。

---

## 4. 典型 AI 工作流与最小调用示例

### 4.1 发现服务与查看可用性

```bash
# 直连（绕过系统代理）
curl --noproxy '*' http://127.0.0.1:20128/.well-known/ai.json
curl --noproxy '*' http://127.0.0.1:20128/api/harness/schema
```

```bash
# 可用性总览 + 按协议/模态筛选可用模型（两者 available 判定同一口径）
curl --noproxy '*' http://127.0.0.1:20128/api/harness/availability
curl --noproxy '*' "http://127.0.0.1:20128/api/harness/models?onlyAvailable=true&protocol=openai-compat&modalityProfile=text%2Bimage"
```

MCP 等价：`tools/call` → `availability_overview`；`model_list`（arguments 同 REST query 字段）。

### 4.2 API Key 可用性闭环（增删不读明文 → 单 Key 测活 → 按建议处置）

```bash
# ① 列出 Key 元数据（掩码 + 指纹，绝无明文）
curl --noproxy '*' http://127.0.0.1:20128/api/harness/providers/<providerId>/keys

# ② 对单个/全部 Key 精准测活（pinnedKeyID，不 failover）
curl --noproxy '*' -X POST http://127.0.0.1:20128/api/harness/probe \
  -H 'Content-Type: application/json' \
  -d '{"mode":"key-test","providerId":"<providerId>","modelId":"<modelId>","keyId":"<keyId>"}'
# → data.recommendedAction: keep | cooldown_wait | disable | delete；data.traceId

# ③ 按 recommendedAction 处置：delete → 删除失效 Key；disable → 停用
curl --noproxy '*' -X DELETE http://127.0.0.1:20128/api/harness/providers/<providerId>/keys/<keyId>

# ④ 用 traceId 回看完整调用链路
curl --noproxy '*' http://127.0.0.1:20128/api/harness/traces/<traceId>?format=structured
```

### 4.3 受控调用测试（生成控制参数 + 流式 + 全模态）

```bash
# 文本调用：限制输出长度/成本/延迟（maxTokens 兼容 max_tokens 别名；topP 兼容 top_p 别名，camelCase 优先）
# 注意：推理模型会将 reasoning tokens 计入 maxTokens 预算。
curl --noproxy '*' -X POST http://127.0.0.1:20128/api/harness/invoke \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "<prefix>/<modelId>",
    "prompt": "用一句话介绍自己",
    "maxTokens": 256,
    "temperature": 0.7,
    "topP": 0.9,
    "stop": ["END"],
    "seed": 42,
    "includeTrace": true
  }'
```

生成控制参数按目标模型协议自动注入正确位置：`openai-compat`→`max_tokens`/`temperature`/`top_p`/`stop`/`seed`；`openai-responses`→`max_output_tokens`/`temperature`/`top_p`；`anthropic`→`max_tokens`/`temperature`/`top_p`/`stop_sequences`；`google`→`generationConfig.{maxOutputTokens,temperature,topP,stopSequences}`。显式参数与 payload 并存时显式参数优先。

```bash
# 流式 SSE：逐块转发 + tinylab_trace 尾事件（响应头另有 X-TinyLab-Trace-Id）
curl --noproxy '*' -N -X POST http://127.0.0.1:20128/api/harness/invoke \
  -H 'Content-Type: application/json' \
  -d '{"model":"<prefix>/<modelId>","prompt":"讲个笑话","stream":true,"maxTokens":128}'
# → text/event-stream；结尾 event: tinylab_trace
```

```bash
# 多模态（图 + 文）
-d '{"model":"<prefix>/<vlModel>","kind":"multimodal",
     "messages":[{"role":"user","content":[
       {"type":"text","text":"图里有什么？"},
       {"type":"image_url","image_url":{"url":"data:image/png;base64,..."}}]}]}'

# 文生图 / 图像编辑
-d '{"model":"<prefix>/<imgModel>","kind":"image-generate","prompt":"a cat","size":"1024x1024"}'
-d '{"model":"<prefix>/<editModel>","kind":"image-edit",
     "prompt":"make it blue","images":["data:image/png;base64,..."]}'

# 向量
-d '{"model":"<prefix>/<embModel>","kind":"embedding","input":"hello"}'
```

`keyId` 字段可钉选单个 Key 调用；`includeMediaBase64` 控制响应是否保留媒体 base64（默认净化）。

### 4.4 完整调用链路获取

```bash
# 每次代理调用（含 /v1/* 透传与 harness invoke）都产生 trace；
# X-TinyLab-Trace-Id 响应头 / SSE tinylab_trace 尾事件 / includeTrace 均可拿到 traceId
curl --noproxy '*' "http://127.0.0.1:20128/api/harness/traces/<id>?format=structured"   # 结构化（含 providerId/tokens）
curl --noproxy '*' "http://127.0.0.1:20128/api/harness/traces/<id>?format=raw-jsonl"    # 原始 JSONL
curl --noproxy '*' "http://127.0.0.1:20128/api/harness/traces/<id>?format=otlp-lite"    # OTLP-lite 导出
```

### 4.5 Combo 与 QuickSlot 管理（增删、开关、排序）

```bash
# ① 创建 Combo（有序模型列表）
curl --noproxy '*' -X POST http://127.0.0.1:20128/api/harness/combos \
  -H 'Content-Type: application/json' \
  -d '{"name":"fast-chat","strategy":"fallback","models":["p1/model-a","p2/model-b"]}'

# ② 修改 Combo：重排组内模型 + 禁用单个模型 + 开关整个 Combo
curl --noproxy '*' -X PATCH http://127.0.0.1:20128/api/harness/combos/<comboId> \
  -H 'Content-Type: application/json' \
  -d '{"models":["p2/model-b","p1/model-a"],"disabledModels":["p1/model-a"],"disabled":false}'

# ③ 重排 Combo 列表顺序
curl --noproxy '*' -X POST http://127.0.0.1:20128/api/harness/combos/reorder \
  -H 'Content-Type: application/json' \
  -d '{"ids":["<comboId2>","<comboId1>"]}'

# ④ 更新 QuickSlot：重排槽内模型（自动跟随原选中模型）、按名切换活跃模型、开关槽位
curl --noproxy '*' -X PATCH http://127.0.0.1:20128/api/harness/quickslots/<qsId> \
  -H 'Content-Type: application/json' \
  -d '{"models":["p2/model-b","p1/model-a"],"selectedModel":"p2/model-b","disabled":false}'

# ⑤ 批量重排 QuickSlot（同时重赋连续 1..N order）
curl --noproxy '*' -X POST http://127.0.0.1:20128/api/harness/quickslots/reorder \
  -H 'Content-Type: application/json' \
  -d '{"ids":["<qsId2>","<qsId1>"]}'
```

---

## 5. 常见错误码与可操作诊断字段速查

| 错误码 | HTTP | 含义与处置 |
|---|---|---|
| `UNAUTHORIZED` | 401 | Host/Origin 非本机回环或 token 校验失败 → 直连回环 + 正确 Bearer token |
| `AUTH_TOKEN_REQUIRED` | 401 | `passwordEnabled` 已开启但未配置 `harness.token`（fail-closed）→ 在设置中配置 token 后以 `Authorization: Bearer` 访问 |
| `READ_ONLY_MODE` | 403 | `harness.readOnly` 全局只读守卫拦截写操作 → 关闭只读或改走只读工具 |
| `FREEHUB_READ_ONLY` | 403 | FreeHub（JetHub）Provider 写操作一律拦截 → 改用普通 Provider；FreeHub 仅支持状态/模型展示与真实调用测试 |
| `NOT_FOUND` | 404 | 目标资源不存在 |
| `CONFLICT` | 409 | 资源冲突（如重复 ID/前缀） |
| `VALIDATION_ERROR` | 422 | 请求参数校验失败（message 含具体字段） |
| `FREEHUB_NOT_READY` | 503 | FreeHub Provider 未就绪（未启用或无可路由账号）（**不会自动弹窗启动浏览器**）→ 先在 Free Hub 面板开启 provider / 添加账号 |
| `RATE_LIMITED` | 429 | 并发 semaphore 超限（默认 8）→ 退避重试（`retryable: true`） |
| `NO_AVAILABLE_KEY` | 502 | 无可用 Key |
| `UPSTREAM_UNREACHABLE` | 502 | **上游网络不可达**（connection refused / DNS 失败 / 端口未监听），区别于 Key 配额耗尽 |
| `UPSTREAM_ERROR` | 502 | 上游错误（含桥接层 200 外壳包错误信封的归一化） |
| `UPSTREAM_TIMEOUT` | 504 | 上游超时（`retryable: true`） |
| `INTERNAL_ERROR` | 500 | 内部错误 |
| `ENGINE_CONTROL_DISABLED` | 403 | 本地引擎控制未启用，仅列表/状态/日志只读 |
| `ENGINE_BUSY` | 409 | 互斥组忙或 `wait_then_reject` 切换被拒绝 |
| `ENGINE_EXTERNAL_NOT_MANAGED` | 409 | 停止目标不是本 Manager 拥有的进程；外部进程不会被终止 |
| `ENGINE_PORT_OCCUPIED_EXTERNAL` | 409 | 启动目标端口被外部进程占用 |
| `ENGINE_START_FAILED` | 500 | 本地引擎启动失败 |
| `ENGINE_STOP_FAILED` | 500 | 本地引擎停止失败 |
| `ENGINE_NOT_READY` | 503 | 本地引擎健康探活未就绪 |
| `ENGINE_PREFLIGHT_FAILED` | 422 | executable/workingDir/requiredPaths/allowedOverrides preflight 失败 |

**`error.details` 可操作诊断字段**（`UPSTREAM_ERROR` / `UPSTREAM_UNREACHABLE` / 耗尽类错误时携带）：

| 字段 | 说明 |
|---|---|
| `keyCount` / `activeKeyCount` / `cooldownCount` | Key 总数 / 活跃数 / 冷却中数量（与 availability_overview 同一口径） |
| `nextRetryAfterSec` | 最短冷却剩余秒数（存在冷却锁时稳定输出） |
| `lastErrorCategory` | 最近错误类别：`connection_refused` / `dns_failure` / `timeout` / `rate_limit` / `auth_invalid` / `quota_exceeded` / `upstream_5xx` 等 |
| `lastError` | 最近一次真实错误文本（已脱敏；跳过泛化终态标记） |
| `retryAfterSec` / `retryAfter` | 上游排队/限速等待秒数（Qoder 类桥接信封自动提取，含 `waitTime` 兜底） |
| `subCode` | 桥接层子码（如 `RESOURCE_LIMIT`，命中时 `retryable: true`） |
| `body` | 原响应体片段（截断，已净化） |
| `traceId` | 本次调用的 Trace ID → 直接 `trace_get` 回看完整链路 |

**处置建议**：`retryable: true`（RATE_LIMITED / UPSTREAM_TIMEOUT / 桥接排队）→ 按 `retryAfterSec` 退避重试；`UPSTREAM_UNREACHABLE` → 检查上游进程/端口而非换 Key；`lastErrorCategory: auth_invalid` → 走 §4.2 Key 闭环（disable/delete）。

---

## 6. 配置摘要（config.yaml）

```yaml
harness:
  port: 0            # 0 = 复用主服务端口；>0 = 独立 127.0.0.1 端口（仅挂载 /mcp + /api/harness/*）
  token: ""          # 非空 = Bearer 鉴权（静态加密存储；settings API 仅回 hasToken）
  readOnly: false    # true = 一切写操作 403 READ_ONLY_MODE
  maxInvokeBodyMB: 8   # /api/harness/invoke body 上限（默认 8，钳制 1-64）
  maxConcurrency: 8    # 探测/调用并发 semaphore（默认 8，钳制 ≤64；超限 429 RATE_LIMITED）
  streamTimeoutSec: 120 # SSE 流式调用 context 超时（默认 120s，上限 300s；豁免 Server.WriteTimeout）
```

完整字段与默认值见 [`harness-architecture.md`](harness-architecture.md) 与 `GET /api/harness/schema`。