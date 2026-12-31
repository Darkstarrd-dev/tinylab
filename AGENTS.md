# AGENTS.md

> Codex 项目指令文件。Codex 在此项目中工作时会自动读取此文件。

> **开始任何代码任务前，先读 [`PROJECT_MAP.md`](PROJECT_MAP.md) §24（常见变更任务速查表）定位涉及的文档与文件。** 下文清单为本文件内嵌的零跳摘要。

### 架构文档清单（均位于 `docs/`，含源码锚点+变更维护清单）

| 文档 | 覆盖 |
|---|---|
| `proxy-architecture.md` | `/v1/*` 代理核心：调用链、重试/故障转移状态机、SSE 透传、Gemini 签名回填、在途跟踪 |
| `rotation-architecture.md` | Key 轮询：SelectKey 算法、三种策略、两套退避系统、配额锁 CST 00:05、NIM、错误分类 |
| `download-architecture.md` | yt-dlp 下载：任务队列生命周期、参数构造、SSE 进度、与归档计划漂移 |
| `combo-architecture.md` | Combo 解析：Resolve 算法、三种策略目标排序、greedy-squirrel 配额层级 |
| `config-registry-state-architecture.md` | 基础设施：三层归属边界、原子持久化、AES-GCM 加密、双锁模型、reload merge |
|`jethub-architecture.md`|Free Hub（Jet Hub 移植）：账号池/凭据存储、registry 桥接（`APIType=jethub` 前缀 Provider + 三个可选增强接口注入）、Qoder WASM 加密推理桥、19 provider 协议族矩阵（含 R2 的 ZCode、R7 的 MiniMax 国际版/ModelScope/AutoClaw、R10 的 Codely）、备份双向兼容、登录浏览器/会话模式（§3.9：+新建账号 选浏览器×会话）、**provider/模型两级启用开关**（feat/freehub-adjust B+D：默认关闭 + 一次性 grandfather 迁移；SyncKeys 门控 = 禁用退出注册表 + 模型白名单 ∩ EnabledModels；`PUT /api/jethub/providers/{id}/enabled` + models PUT enabled 语义）、**claim 快照 + 统一 claim 分发入口**（feat/harness-claim-credit：accounts.json `claimSnapshots` 不进备份、`ClaimDailyForAccount` 21 家分发表、writeClaimOutcome 领后快照、harness 3 工具消费）|
|`playground-architecture.md`|Playground 前后端：多模型测试、群聊、Director/Narrator|
|`gamedemo-progress.md`|Demo 页游戏插件：磁盘插件契约（game.json/TRGames/host adapter）、`/api/games*`+`/games/*`+seed、热更新工作流、原生 Canvas 2D / `pet-kit` 多图集加载、边界与代价|
|`jethub-upstream-sync.md`|Free Hub 上游同步（周期性流程文档）：判定原则（搬/不搬+三条硬判据）、每轮 SOP、不搬清单、待办 R1-*、轮次日志、当前 pin|
|`harness-architecture.md`|Harness AI 管理端口（MCP Streamable HTTP + /api/harness REST）：单核 Service 双协议、独立鉴权（回环白名单+token+fail-closed）、FreeHub 只读守卫、pinnedKeyID 探活、媒体净化红线、TraceCache|
|`assistant-architecture.md`|智能助手系统基座（基于 Harness API）：7 大可扩展插件接口、全量 81 工具/17 资源动态桥接、混合分层暴露、分级审批门控、进程内流式 Tool-Calling、原子落盘 `FileSessionStore`、Desktop Pet 高优先级对话 Modal|

### 高频变更速查（完整表见 PROJECT_MAP.md §24）

| 变更任务 | 先读文档 | 涉及源码 |
|---|---|---|
| 修改重试/故障转移 | proxy、rotation | `proxy/retry.go`、`rotation/error_rules.go`+`cooldown.go`、`proxy/forward.go` |
| 新增 Key 轮询策略 | rotation | `rotation/strategy.go`+`selector.go`、`config/types.go` |
| 修改 SSE 流式透传 | proxy | `proxy/stream.go`、`proxy/forward.go` |
| 修改上游 URL/body 改写 | proxy | `proxy/upstream.go`、`proxy/forward.go` |
| 新增/修改 Combo 策略 | combo、proxy | `combo/resolver.go`、`proxy/forward.go`（`handleCombo`） |
| 修改 Gemini 签名回填 | proxy | `proxy/signature_cache.go`+`forward.go`+`stream.go` |
| 新增/修改配置字段 | config-registry-state | `config/types.go`+`defaults.go`+`persistence.go` |
| 新增/修改路径设置弹窗/浏览初始目录 | download、config-registry-state、fsutil | `web/static/download.js`（`openPathSettingsModal` 共享弹窗 + 键盘陷阱 + 浏览锁）+ `internal/api/settings/register.go`（`getSettings` + `configDir` + `trace.logDir` + 指针字段按需合并）+ `internal/fsutil/open_windows.go`（`OpenFilePickerAt`+`SetFolder`） |
| 修改运行时状态持久化 | config-registry-state | `state/manager.go`+`state.go`、`registry/state.go`（`KeySnapshot` 新增 `ExhaustedModelLimits map[string]int`，持久化 `ModelRemaining==0` 的 model→limit 子集） |
| 新增/修改 Demo 游戏插件 | gamedemo-progress | `web/games/<id>/`（manifest+入口）、`web/static/demo-games.js`（TRGames 宿主/adapter）、`internal/api/games/register.go`（列表/state KV/seed）、`internal/api/router.go`（`/games/*` 静态+seed）、`internal/config/paths.go`（`ResolveGamesDir`） |
| 执行 Free Hub 上游同步（拉取/分诊/推进 pin/新增 provider 评估） | jethub-upstream-sync、jethub-architecture | `ref/deepseek-harness-codearts`（`git fetch`/`git checkout`，禁止手工编辑）+ `docs/jethub-upstream-sync.md`（§3 SOP/§6 待办 R1-*/§7 日志）+ 落点随待办项（`internal/jethub/`、`internal/api/jethub/`、`web/static/jethub.js`） |
| 修改用量统计/配额监控显示 | proxy、config-registry-state | `proxy/recorder.go`+`entry_tracker.go`、`api/monitor/register.go`（`getQuotas` 从 per-key `ModelQuotas` 重算 `TotalUsed`/`TotalCapacity`；`getModelKeys` 含 `providerId` 与 in-use pin 感知）、`web/static/monitor_quota.js`（`formatQuotaCell` 显示 `success/capacity`+error badge；`renderQuotaKeyRows` 跳过 exhausted key、第一列 dot/timer+状态徽标并列、per-key quota/input/output 列；`quotaKeyRowClick` Ctrl+点击 pause/resume、Shift+点击 pin 活跃 Key）、`api/keys/register.go`（`activateKey`）、`usage/accumulator.go`（`KeyStatEntry.InputTokens/OutputTokens`）、`rotation/selector.go`（`manualPins`）、`web/static/style.css`（`.quota-success`/`.quota-error-badge` 类） |
| 新增/修改 Free Hub **claim/快照**（harness claim/credit 面，2026-12-21 新增） | jethub-architecture（§2.2）、harness-architecture（§5/§6） | `internal/jethub/claim_snapshot.go`（快照持久化）+ `claim_dispatch.go`（**21 家分发表——新增渠道 claim 路由必须同步 + 守卫测试**）+ `internal/api/jethub/claim_outcome.go`（writeClaimOutcome 信封点）+ `internal/harness/freehub_credit.go`（freehub_balance/claim/claim_all 3 工具）+ `internal/app/harness_freehub.go`（FreeHubView 桥接） |
| 修改 QuotaMonitor **Provider 列的余额读数**（Free Hub 渠道级合计，2026-10-06 新增） | jethub-architecture（§6.9）、proxy-architecture | `internal/jethub/balance_summary.go`（`BalanceSummaryOf`：归一单位 token/credit 分组求和、失败账号不进合计、成功 120s·全失败 15s TTL、空轮次不缓存、`InvalidateBalanceSummary` 挂账号/凭据变更）+ `internal/api/jethub/balances.go`（`GET /api/jethub/balances`，**路径不得改成 `/balance`**）+ `web/static/monitor/monitor_quota.js`（`jethubProviderIdOf` 靠 `apiType==='jethub'` 判定、`providerBalanceTick` 60s 节流搭既有 1s 节奏、格式化**复用** `jethub.js` 的 `__jethubFormatUnits`）+ `web/static/monitor/monitor_state.js`+`style-monitor.css`（`.quota-provider-balance` = `--font-badge`）+ `web/static/i18n.js`（`quotaProviderBalance*` en+cn）+ `internal/jethub/balance_summary_test.go`/`internal/api/jethub/balances_test.go`/`web/monitor-quota-balance.test.js` |
| 新增/修改 Harness（MCP + /api/harness AI 管理端口）|harness-architecture、config-registry-state、proxy|`internal/harness/`（types/auth/trace_store/service/http_handler/mcp_handler/**freehub_credit**）、`internal/app/harness_server.go`+`harness_freehub.go`、`internal/api/router.go`（根挂载）、`internal/api/settings/register.go`（harnessPatch）、`internal/proxy/{media_redact,pinned_key,multipart,trace_sink}.go`、`internal/config/types.go`（`HarnessConfig`/`ModelDef.Capabilities`）|
| 新增/修改智能助手系统基座或 Desktop Pet 对话 Modal | assistant-architecture、harness-architecture | `internal/assistant/`（`types/registry/harness_provider/exposure/policy/approval/hooks/llm_proxy/session/engine`）+ `internal/api/assistant/`（`handler/register`）+ `internal/uibridge/` + `internal/api/uibridge/` + `web/static/pet/pet-chat.{js,css}` + `web/static/pet/pet-model-picker.js` + `web/static/settings/settings_pet.js` + `web/static/app-ui-bridge.js` |
| 修改 Pet 离线制作记录指南 / GitHub Pages 发布 | assistant-architecture（§7）、`docs/pet-demo-2d-plan/phase-5-impl.md` | `docs/pet-creation-guide/{index.html,guide.css,guide.js,data.js,log.json}` + `docs/pet-creation-guide/scripts/build_guide_data.py` + `.github/workflows/pages.yml`（**严禁进 `//go:embed`**；URL 须与 `internal/api/pet/handler.go::PetCreationGuideURL` 一致） |

> 模块文件清单与 build tag 矩阵详见 PROJECT_MAP.md §1–§21；涉及结构变更时须同步更新该文件。

> **文档同步指令（强制）：** 每一轮代码变更完成后，**必须**在同一次改动中更新受影响文档：(1) 改动触及 `PROJECT_MAP.md` §1–§24 列举的文件/包时，更新对应条目；(2) 改动触及某 `docs/*-architecture.md` 覆盖的模块时，更新该文档的"最后核对"行、相关章节与"变更维护清单"涉及的锚点。**代码与文档不得脱节。**
>
> **"最后核对"行维护规则（2026-10-05 起）：** `PROJECT_MAP.md` 与各 `docs/*-architecture.md` 顶部只保留**一条**单行"最后核对"摘要——每次变更**替换**该行，**禁止追加堆叠**；变更的过程叙述（曾如何/修复来历/中间态）追加到 `docs/changelog/<同名文档>.md` 顶部（最新在上），正文只保留当前态事实、锚点与边界。

## 项目概述

TinyLab 是一个轻量级 LLM API 代理与本地工具集，单二进制交付，内置 Web 管理界面，纯本地运行无需鉴权。

### 功能模块

| 模块 | 简介 |
|---|---|
| **Proxy** | OpenAI 兼容透传代理，支持多 Provider、多 Key 轮询、重试/故障转移、SSE 流式透传、上游请求改写、Gemini 签名回填 |
| **Rotation** | Key 轮询引擎，三种策略（fill-first / round-robin / failover），指数退避冷却 + 429 日配额锁定，per-model 独立锁，NIM 限速适配 |
| **Combo** | 模型组合解析，三种策略（fallback / round-robin / greedy-squirrel），按配额层级排序尝试 |
| **Download** | 基于 yt-dlp 的视频/音频下载，任务队列、SSE 进度、播放列表、画质选择、代理、缩略图 |
| **Playground** | 多模型同时请求测试 + 多模型群聊对比，Director/Narrator 模式 |
| **Config/Registry/State** | 三层配置基础设施：YAML 持久化 + AES-GCM 加密 + 原子写入 + 双锁模型 + reload merge |

### 参考来源

| 来源 | 用途 | 仓库 |
|---|---|---|
| 9router | 代理核心业务逻辑参考（Key 选择、冷却退避、Combo、日志格式） | https://github.com/decolua/9router |
| VidBee | Download 模块参考（yt-dlp 任务管理与 SSE 进度） | https://github.com/nexmoe/VidBee |

> 本地参考副本位于 `Z:\Playground\9router`，实施过程中作为业务逻辑参考。不要修改该目录。

`ref/` 目录（theia-master、deepseek-harness-codearts）为只读第三方
参考代码，禁止修改、禁止纳入本项目构建。

> **2026-12-20（feat/freehub-adjust 阶段 A）：** Web Hub（webhub）已整包移除
> （`internal/webhub/`、`internal/api/webhub/`、前端资产、专属文档）。其参考克隆
> `ref/universal-web-api`（及 zip 旧副本 `ref/universal-web-api-main`）成为孤儿目录，
> 可手动删除；`{configDir}/webhub/` 磁盘数据（站点规则 + 浏览器 profile 登录态）
> 保留不清理，用户可自行删除。

## 技术栈

- **语言:** Go 1.25+
- **HTTP 路由:** `github.com/go-chi/chi/v5`
- **配置:** `gopkg.in/yaml.v3` → `config.yaml`
- **前端:** 原生 HTML + vanilla JS + CSS (通过 `embed.FS` 内嵌)
- **无数据库、无 ORM、无前端框架**

## 构建与运行

```bash
# 构建
go build -o tinylab .

# 运行 (首次自动生成 config.yaml)
./tinylab

# 运行测试
go test ./...

# 交叉编译
GOOS=linux GOARCH=amd64 go build -o tinylab-linux-amd64 .
GOOS=windows GOARCH=amd64 go build -o tinylab-windows-amd64.exe .
# macOS 双架构无签名、未压缩可执行文件（Windows PowerShell）
./build_mac.ps1 -OutputDir dist
```

## 构建变体

TinyLab 通过 build tag + 链接器 flag 提供 default / tray / webview / debug 四类变体，可组合 `-Playground`（内嵌 Playground 资产）和 `-Strip`（剥离符号表）开关，共 13 个产物。完整矩阵、参数说明与图标资源见 [`docs/build-variants.md`](docs/build-variants.md)。

### Windows 推荐

```powershell
# webview + playground + stripped：托盘常驻 + WebView2 独立窗口 + 最小体积
./build.ps1 -Variant webview -Playground -Strip
# 产出 dist/tinylab-webview-pg-stripped.exe（实测 ~31 MB，2026-10-01）
```

### mac/Linux

```bash
# 直接构建（无 tag = console + 自动打开浏览器）
go build -o tinylab .

# Linux 交叉编译
GOOS=linux GOARCH=amd64 go build -o tinylab-linux-amd64 .
```

### macOS 双架构（Windows 开发机）

```powershell
./build_mac.ps1 -OutputDir dist
```

生成未签名、未压缩的裸 Mach-O 文件：`dist/TinyLab_Darwin_arm64`（Apple Silicon）和 `dist/TinyLab_Darwin_amd64`（Intel，macOS 显示为 x86_64）。这两个文件不是 `.app` Bundle；不要仅修改扩展名。

## 代码结构

模块分布与文件归属详见 [`PROJECT_MAP.md`](PROJECT_MAP.md)（入口文档，含全部 `internal/` 包、`web/` 资产、build tag 矩阵、运行时文件、占位区与同步约束）。

## 关键设计决策

### 1. 纯本地，无对外鉴权
HTTP server 仅监听 localhost。任意 API Key 或无 Key 均可访问 `/v1/*`（上游代理不走应用层鉴权）。

允许实现可选的本地密码保护（`Security.PasswordEnabled`，见 commit `b99c245`）：用于防止本地 `config.yaml` 中的明文 API Key 被直接读取，进入管理 UI 需输入密码登录；初始未设置密码时仍可直接打开应用，不强制登录。密码经 AES-256-GCM 加密存储于 `config.yaml`，登录态用内存 session token + HttpOnly cookie，进程退出即失效。

### 2. 配置持久化用 YAML，不用数据库
- `config.yaml` 存储 providers + combos + settings
- `state.yaml` 存储 key/combo 运行时状态（冷却级别、模型锁、轮转索引、exhausted key 配额上限），重启恢复
- `state.yaml` 写入使用 500ms 去抖 + 临时文件 rename 保证原子性
- Usage 和 console logs 仅存内存，重启清零。请求追踪（Trace，默认关闭）持久化为
  `traces/*.jsonl`，受 retain-days / max-disk 约束（见 settings 的 Request Tracing）
- 所有文件写入均用临时文件 + rename 保证原子性

### 3. OpenAI 兼容透传
不做任何格式转换。客户端发什么 body，直接转发给上游（仅替换 model 字段）。上游响应原样回传。
例外: 当 provider.injectStreamOptions 为 true 且请求为流式时，自动注入 stream_options.include_usage。

### 4. SSE 流式透传
使用 `http.Flusher` 逐 chunk 转发上游 SSE 响应。不解析、不修改 SSE 内容；
例外：Gemini thinking 签名回填与 usage 捕获（`proxy/signature_cache.go`、
`proxy/stream.go`）需要解析并回填特定字段。

### 5. Key 轮询策略 (移植自 9router `src/sse/services/auth.js`)
- **fill-first:** 按 priority ASC 排序，取第一个可用 key
- **round-robin:** 粘性轮询，连续使用同一 key N 次 (stickyLimit) 后切换到最久未用的 key
- **failover:** 使用当前 key 直到失败（重试耗尽），失败后该 key 排到队尾，切下一个 key；成功则继续用当前 key
- **冷却:** 指数退避 (1s→2s→4s→...→240s max)，429 日配额锁定至次日 CST 00:05，per-model 独立锁

### 6. Combo 策略 (移植自 9router `open-sse/services/combo.js`)
- **fallback:** 按顺序尝试模型，失败则下一个
- **round-robin:** 轮转选择模型
- **greedy-squirrel:** 按配额层级排序(unlimited→limited→paid)，按序 fallback 尝试

### 7. NIM (NVIDIA) 支持
支持 NVIDIA NIM API 的特殊限速机制：
- per-key 请求计数，达到阈值后自动轮转 key
- 最小请求间隔 (min_interval) 控制
- 429 冷却阶梯
- 自动检测：APIType=="nim" 或 BaseURL 含 "nvidia"

## 9router 参考

业务逻辑来源、文件映射与日志格式见 [`docs/9router-reference.md`](docs/9router-reference.md)。本地参考副本位于 `Z:\Playground\9router`，不要修改。

## 编码规范

- Go 标准格式 (`gofmt` / `goimports`)
- 错误处理: 错误必须显式处理，不使用 panic。例外（均为有意为之的契约/边界）:
  init 期契约校验（`internal/feature` 的 manifest 一致性检查）、WASM 异常传播
  （`jethub` qoderwasm_bridge 的 recover 桥）、crypto/rand 失败（owner/assistant）。
- 并发: 共享状态用 `sync.RWMutex` 保护
- 日志: 使用 `internal/console.Logger`，不直接用 `log` 标准库（仅在 main.go 启动/关闭阶段 Logger 不可用时允许 `log.Fatalf` 回退）
- 注释: 导出函数需有文档注释
- 测试: 核心逻辑 (rotation, combo, usage) 需有单元测试

## 不要做的事

- 不要引入数据库 (SQLite, BoltDB, 等)
- 不要引入前端框架 (React, Vue, 等)
- 不要实现对外暴露的鉴权 (JWT, OAuth 等面向多用户的认证体系)
- 允许实现本地密码保护：用于防止本地 `config.yaml` 中的明文 API Key 被直接读取，登录应用需输入密码。初始状态未设置密码时仍可直接打开应用（`Security.PasswordEnabled=false` 时跳过登录页，参考 commit `b99c245`）
- 不要实现格式转换 (OpenAI ↔ Anthropic)。代理核心 `/v1/*` 不做格式转换；
  Free Hub（jethub）provider 协议桥按上游原生协议适配（如 minimax 的
  Anthropic Messages 桥），属上游协议差异适配而非格式转换。
- 不要实现 Token Saver (RTK, Headroom, Caveman, Ponytail)
- 不要修改 `Z:\Playground\9router` 目录中的任何文件
