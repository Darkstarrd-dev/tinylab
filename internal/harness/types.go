// Package harness 实现 TinyLab 的 AI 友好可用性管理端口：MCP
// Streamable HTTP（规范 2025-03-26，纯 Go 标准库 JSON-RPC 2.0，零第三方
// SDK）与 Harness REST API（/api/harness/*），双协议共享本包单核
// Service。81 个工具/端点一一映射，另提供 GET /api/harness/schema
// 自发现与 MCP Resources。
//
// 安全红线（违反即返工）：
//  1. 任何接口/Trace 不返回明文 API Key（独立 KeyDTO，绝不复用
//     internal/api/keys 的明文 KeyDTO）。
//  2. FreeHub（JetHub）写操作一律 403 FREEHUB_READ_ONLY；
//     未就绪 503 FREEHUB_NOT_READY，绝不自动弹窗启动浏览器/触发登录。
//  3. 多模态/二进制数据依赖 proxy.RedactBodyForTrace 在进入本包
//     TraceCache 前完成净化（净化发生在 proxy 记录路径，见
//     internal/proxy/media_redact.go）。
package harness

import (
	"strings"

	"github.com/tinylab/tinylab/internal/config"
)

// ---------------------------------------------------------------------------
// 错误码与信封
// ---------------------------------------------------------------------------

// 统一错误码（REST HTTP 状态映射见 ErrCodeStatus）。
const (
	ErrCodeUnauthorized               = "UNAUTHORIZED"                  // 401 Host/Origin/token 校验失败
	ErrCodeAuthTokenRequired          = "AUTH_TOKEN_REQUIRED"           // 401 passwordEnabled 且未配置 token（fail-closed）
	ErrCodeReadOnlyMode               = "READ_ONLY_MODE"                // 403 harness.readOnly 全局只读守卫
	ErrCodeFreeHubReadOnly            = "FREEHUB_READ_ONLY"             // 403 FreeHub Provider 写操作拦截
	ErrCodeNotFound                   = "NOT_FOUND"                     // 404
	ErrCodeConflict                   = "CONFLICT"                      // 409
	ErrCodeValidation                 = "VALIDATION_ERROR"              // 422
	ErrCodeFreeHubNotReady            = "FREEHUB_NOT_READY"             // 503 FreeHub Provider 未就绪等
	ErrCodeRateLimited                = "RATE_LIMITED"                  // 429 并发 semaphore 超限
	ErrCodeNoAvailableKey             = "NO_AVAILABLE_KEY"              // 502 无可用 Key
	ErrCodeUpstreamError              = "UPSTREAM_ERROR"                // 502 上游错误
	ErrCodeUpstreamUnreachable        = "UPSTREAM_UNREACHABLE"          // 502 上游网络不可达（端口未监听/连接拒绝/DNS 失败），区别于 Key 配额耗尽
	ErrCodeUpstreamTimeout            = "UPSTREAM_TIMEOUT"              // 504 上游超时
	ErrCodeInternal                   = "INTERNAL_ERROR"                // 500
	ErrCodeEngineControlDisabled      = "ENGINE_CONTROL_DISABLED"       // 403 本地引擎控制未启用
	ErrCodeEngineDisabled             = "ENGINE_DISABLED"               // 403 单个本地引擎已禁用
	ErrCodeEngineBusy                 = "ENGINE_BUSY"                   // 409 互斥组或模型切换忙
	ErrCodeEngineExternalNotManaged   = "ENGINE_EXTERNAL_NOT_MANAGED"   // 409 停止目标不是本管理器拥有的进程
	ErrCodeEnginePortOccupiedExternal = "ENGINE_PORT_OCCUPIED_EXTERNAL" // 409 外部进程占用目标端口
	ErrCodeEngineStartFailed          = "ENGINE_START_FAILED"           // 500 启动失败
	ErrCodeEngineStopFailed           = "ENGINE_STOP_FAILED"            // 500 停止失败
	ErrCodeEngineNotReady             = "ENGINE_NOT_READY"              // 503 健康探活未就绪
	ErrCodeEnginePreflightFailed      = "ENGINE_PREFLIGHT_FAILED"       // 422 preflight 失败
	ErrCodeApprovalRequired           = "APPROVAL_REQUIRED"             // 409 高危操作需要 UI 弹窗审批
	ErrCodeApprovalPending            = "APPROVAL_PENDING"              // 202 审批单等待用户确认中
	ErrCodeApprovalDenied             = "APPROVAL_DENIED"               // 403 用户拒绝执行
	ErrCodeApprovalTimeout            = "APPROVAL_TIMEOUT"              // 504 审批等待超时
	ErrCodeApprovalNoUIClient         = "APPROVAL_NO_UI_CLIENT"         // 409 无活跃 Web UI 客户端（fail-closed）
	ErrCodeUINoClient                 = "UI_NO_CLIENT"                  // 409 无活跃 UI 客户端
	ErrCodeUITargetUnavailable        = "UI_TARGET_UNAVAILABLE"         // 422 目标页面/弹窗不可用
	ErrCodeUIForbiddenTarget          = "UI_FORBIDDEN_TARGET"           // 403 禁止访问的安全目标
	ErrCodeUICommandTimeout           = "UI_COMMAND_TIMEOUT"            // 504 等待 UI 回执超时
)

// ErrCodeStatus 是错误码 → HTTP 状态码映射。
var ErrCodeStatus = map[string]int{
	ErrCodeUnauthorized:               401,
	ErrCodeAuthTokenRequired:          401,
	ErrCodeReadOnlyMode:               403,
	ErrCodeFreeHubReadOnly:            403,
	ErrCodeNotFound:                   404,
	ErrCodeConflict:                   409,
	ErrCodeValidation:                 422,
	ErrCodeFreeHubNotReady:            503,
	ErrCodeRateLimited:                429,
	ErrCodeNoAvailableKey:             502,
	ErrCodeUpstreamError:              502,
	ErrCodeUpstreamUnreachable:        502,
	ErrCodeUpstreamTimeout:            504,
	ErrCodeInternal:                   500,
	ErrCodeEngineControlDisabled:      403,
	ErrCodeEngineDisabled:             403,
	ErrCodeEngineBusy:                 409,
	ErrCodeEngineExternalNotManaged:   409,
	ErrCodeEnginePortOccupiedExternal: 409,
	ErrCodeEngineStartFailed:          500,
	ErrCodeEngineStopFailed:           500,
	ErrCodeEngineNotReady:             503,
	ErrCodeEnginePreflightFailed:      422,
	ErrCodeApprovalRequired:           409,
	ErrCodeApprovalPending:            202,
	ErrCodeApprovalDenied:             403,
	ErrCodeApprovalTimeout:            504,
	ErrCodeApprovalNoUIClient:         409,
	ErrCodeUINoClient:                 409,
	ErrCodeUITargetUnavailable:        422,
	ErrCodeUIForbiddenTarget:          403,
	ErrCodeUICommandTimeout:           504,
}

// APIError 是 Harness 统一业务错误（REST 信封 error 字段 / MCP
// structuredContent.error 字段）。
type APIError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	Details   any    `json:"details,omitempty"`
}

// Error 实现 error 接口。
func (e *APIError) Error() string { return e.Code + ": " + e.Message }

// NewAPIError 按错误码构造业务错误。
func NewAPIError(code, message string) *APIError {
	return &APIError{
		Code:    code,
		Message: message,
		Retryable: code == ErrCodeRateLimited ||
			code == ErrCodeUpstreamTimeout ||
			code == ErrCodeUINoClient ||
			code == ErrCodeUICommandTimeout,
	}
}

// WithDetails 附加错误细节（就地返回自身便于链式调用）。
func (e *APIError) WithDetails(details any) *APIError { e.Details = details; return e }

// WithRetryable 覆盖可重试标记。
func (e *APIError) WithRetryable(retryable bool) *APIError { e.Retryable = retryable; return e }

// Status 返回该错误对应的 HTTP 状态码。
func (e *APIError) Status() int {
	if st, ok := ErrCodeStatus[e.Code]; ok {
		return st
	}
	return 500
}

// Envelope 是 REST 统一响应信封：成功 {"ok":true,"data":...}，
// 失败 {"ok":false,"error":{code,message,retryable,details}}。
type Envelope struct {
	OK    bool      `json:"ok"`
	Data  any       `json:"data,omitempty"`
	Error *APIError `json:"error,omitempty"`
}

// ---------------------------------------------------------------------------
// FreeHub 判定
// ---------------------------------------------------------------------------

// IsFreeHubProvider 统一识别 Free Hub Provider：JetHub（APIType="jethub"，
// ID 前缀 jethub-）。FreeHub Provider 的一切写操作被守卫拦截。
// APIType 与 ID 先做 ToLower+TrimSpace 归一，且同时拦截精确名
// （"jethub"）与前缀（"jethub-"），杜绝大小写/空白/精确名变体绕过写保护。
func IsFreeHubProvider(p config.Provider) bool {
	apiType := strings.ToLower(strings.TrimSpace(p.APIType))
	id := strings.ToLower(strings.TrimSpace(p.ID))
	if apiType == "jethub" {
		return true
	}
	return id == "jethub" || strings.HasPrefix(id, "jethub-")
}

// FreeHubKind 返回 Provider 的 FreeHub 家族（"jethub"/""）。
func FreeHubKind(p config.Provider) string {
	apiType := strings.ToLower(strings.TrimSpace(p.APIType))
	id := strings.ToLower(strings.TrimSpace(p.ID))
	if apiType == "jethub" || id == "jethub" || strings.HasPrefix(id, "jethub-") {
		return "jethub"
	}
	return ""
}

// ---------------------------------------------------------------------------
// 能力建模：原子能力标签 × modalityProfile × 协议（正交）
// ---------------------------------------------------------------------------

// 原子能力标签（ModelDef.Capabilities 合法值）。
const (
	CapText          = "text"
	CapVision        = "vision"
	CapVideo         = "video"
	CapAudio         = "audio"
	CapImageGenerate = "image-generate"
	CapImageEdit     = "image-edit"
	CapEmbedding     = "embedding"
	CapReasoning     = "reasoning"
	CapTools         = "tools"
)

// ValidCapabilities 是全部合法原子能力标签。
var ValidCapabilities = []string{
	CapText, CapVision, CapVideo, CapAudio,
	CapImageGenerate, CapImageEdit, CapEmbedding,
	CapReasoning, CapTools,
}

// 请求协议类型词表（与能力标签正交）。文本/多模态/向量协议来自
// config 协议常量；图像协议以 "image:" 前缀呈现（对应 ModelDef.ImgProtocol）。
const (
	ProtoOpenAICompat    = config.ProtocolOpenAICompat
	ProtoOpenAIResponses = config.ProtocolOpenAIResponses
	ProtoAnthropic       = config.ProtocolAnthropic
	ProtoGoogle          = config.ProtocolGoogle
	ProtoOpenAIEmbedding = config.ProtocolOpenAIEmbedding

	ProtoImageGpt        = "image:gpt"
	ProtoImageXai        = "image:xai"
	ProtoImageModelscope = "image:modelscope"
	ProtoImageSensenova  = "image:sensenova"
)

// ProtocolVocabulary 是 schema 自发现暴露的完整协议词表。
var ProtocolVocabulary = []string{
	ProtoOpenAICompat, ProtoOpenAIResponses, ProtoAnthropic,
	ProtoGoogle, ProtoOpenAIEmbedding,
	ProtoImageGpt, ProtoImageXai, ProtoImageModelscope, ProtoImageSensenova,
}

// modalityProfile 快捷映射。
const (
	ProfileTextOnly          = "text-only"
	ProfileTextImage         = "text+image"
	ProfileTextImageVideo    = "text+image+video"
	ProfileImageGenerate     = "image-generate"
	ProfileImageEdit         = "image-edit"
	ProfileImageGenerateEdit = "image-generate+edit"
	ProfileEmbedding         = "embedding"
)

// ModalityProfileCapabilities 是 profile → 能力标签集合映射。
var ModalityProfileCapabilities = map[string][]string{
	ProfileTextOnly:          {CapText},
	ProfileTextImage:         {CapText, CapVision},
	ProfileTextImageVideo:    {CapText, CapVision, CapVideo},
	ProfileImageGenerate:     {CapImageGenerate},
	ProfileImageEdit:         {CapImageEdit},
	ProfileImageGenerateEdit: {CapImageGenerate, CapImageEdit},
	ProfileEmbedding:         {CapEmbedding},
}

// ModalityProfileKind 是 profile → 建议 ModelDef.Kind 映射。
var ModalityProfileKind = map[string]string{
	ProfileTextOnly:          "text",
	ProfileTextImage:         "text",
	ProfileTextImageVideo:    "text",
	ProfileImageGenerate:     "image",
	ProfileImageEdit:         "image",
	ProfileImageGenerateEdit: "image",
	ProfileEmbedding:         "embedding",
}

// ValidModalityProfiles 是全部合法 profile 名。
var ValidModalityProfiles = []string{
	ProfileTextOnly, ProfileTextImage, ProfileTextImageVideo,
	ProfileImageGenerate, ProfileImageEdit, ProfileImageGenerateEdit,
	ProfileEmbedding,
}

// CapabilitiesForProfile 把 modalityProfile 展开为能力标签集合；
// profile 非法返回 ok=false。
func CapabilitiesForProfile(profile string) (caps []string, kind string, ok bool) {
	caps, ok = ModalityProfileCapabilities[profile]
	if !ok {
		return nil, "", false
	}
	return append([]string(nil), caps...), ModalityProfileKind[profile], true
}

// InferCapabilities 对模型做**只读**能力推断（capabilitySource）。
// 显式声明了 Capabilities 时原样返回（source="explicit"）；否则按
// Kind/ImgProtocol/Protocols/Note 关键词兜底推断（source="inferred"），
// 绝不写回原配置。
func InferCapabilities(m config.ModelDef) (caps []string, source string) {
	if len(m.Capabilities) > 0 {
		return append([]string(nil), m.Capabilities...), "explicit"
	}
	note := strings.ToLower(m.Note)
	// 图像模型：Kind=image 或声明了 ImgProtocol。
	if m.Kind == "image" || m.ImgProtocol != "" {
		caps := []string{CapImageGenerate}
		if containsAny(note, []string{"edit", "编辑", "图生图", "inpaint"}) {
			caps = append(caps, CapImageEdit)
		}
		return caps, "inferred"
	}
	// 向量模型：探测协议集合含 openai-embedding。
	for _, p := range m.Protocols {
		if p == config.ProtocolOpenAIEmbedding {
			return []string{CapEmbedding}, "inferred"
		}
	}
	// 文本模型 + Note 关键词增强。
	caps = []string{CapText}
	if containsAny(note, []string{"vision", "视觉", "多模态", "multimodal", "图像理解", "image input", "ocr"}) {
		caps = append(caps, CapVision)
	}
	if containsAny(note, []string{"video", "视频"}) {
		caps = append(caps, CapVideo)
	}
	if containsAny(note, []string{"audio", "音频", "语音", "asr", "tts"}) {
		caps = append(caps, CapAudio)
	}
	if containsAny(note, []string{"reasoning", "thinking", "推理", "深度思考"}) {
		caps = append(caps, CapReasoning)
	}
	if containsAny(note, []string{"tool", "function calling", "function-calling", "工具调用", "函数调用"}) {
		caps = append(caps, CapTools)
	}
	return caps, "inferred"
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// ProfileForCapabilities 反推最接近的 modalityProfile（展示用）；
// 无匹配返回 ""。
func ProfileForCapabilities(caps []string) string {
	set := make(map[string]bool, len(caps))
	for _, c := range caps {
		set[c] = true
	}
	for _, profile := range ValidModalityProfiles {
		want := ModalityProfileCapabilities[profile]
		match := len(want) == len(caps)
		for _, w := range want {
			if !set[w] {
				match = false
				break
			}
		}
		if match {
			return profile
		}
	}
	return ""
}

// NormalizeProtocol 把 image:<p> 形式映射回 ModelDef.ImgProtocol 值。
func NormalizeProtocol(proto string) string {
	return strings.TrimPrefix(proto, "image:")
}

// ---------------------------------------------------------------------------
// DTO（严禁明文字段）
// ---------------------------------------------------------------------------

// ProviderDTO 是 Provider 的只读/写入视图：不含任何 Key 明文，Keys 仅
// 以 KeyMetaDTO 元数据呈现。
type ProviderDTO struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Prefix           string       `json:"prefix"`
	BaseURL          string       `json:"baseUrl"`
	APIType          string       `json:"apiType"`
	IsActive         bool         `json:"isActive"`
	FreeHub          bool         `json:"freeHub"`
	FreeHubKind      string       `json:"freeHubKind,omitempty"`
	RotationStrategy string       `json:"rotationStrategy,omitempty"`
	Keys             []KeyMetaDTO `json:"keys"`
	Models           []ModelDTO   `json:"models,omitempty"`
	ModelCount       int          `json:"modelCount"`
	ActiveKeyCount   int          `json:"activeKeyCount"`
	KeyCount         int          `json:"keyCount"`
	AvailableModels  int          `json:"availableModelCount"`
}

// KeyMetaDTO 是 Key 的元数据视图：只含掩码与指纹，绝不含明文
// （安全红线 1）。Fingerprint 为 sha256(key) 前 12 位，用于跨接口
// 识别同一 Key 而不泄露内容。
type KeyMetaDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Account     string `json:"account,omitempty"`
	Priority    int    `json:"priority"`
	IsActive    bool   `json:"isActive"`
	MaskedKey   string `json:"maskedKey"`
	Fingerprint string `json:"fingerprint"`
	KeyLength   int    `json:"keyLength"`
	// 健康观测（来自 KeyRuntimeState，只读）。
	InFlight     int        `json:"inFlight"`
	BackoffLevel int        `json:"backoffLevel"`
	LockedModels []LockInfo `json:"lockedModels,omitempty"`
}

// LockInfo 描述一个 Key 在某模型上的冷却/锁定状态。
type LockInfo struct {
	Model     string `json:"model"`
	Status    string `json:"status"`
	UnlocksAt string `json:"unlocksAt,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

// ModelDTO 是模型的完整视图：协议维度 + 能力维度正交呈现。
type ModelDTO struct {
	ID                  string   `json:"id"`
	QuotaType           string   `json:"quotaType,omitempty"`
	Alias               string   `json:"alias,omitempty"`
	Note                string   `json:"note,omitempty"`
	Kind                string   `json:"kind,omitempty"`
	ImgProtocol         string   `json:"imgProtocol,omitempty"`
	TextProtocol        string   `json:"textProtocol,omitempty"`
	Protocols           []string `json:"protocols,omitempty"`
	Capabilities        []string `json:"capabilities,omitempty"`
	CapabilitySource    string   `json:"capabilitySource"` // "explicit" | "inferred"
	ModalityProfile     string   `json:"modalityProfile,omitempty"`
	ChatResponsesCompat bool     `json:"chatResponsesCompat,omitempty"`
	ImgSizes            []string `json:"imgSizes,omitempty"`
	Available           bool     `json:"available"`
	ProviderID          string   `json:"providerId,omitempty"`
	ProviderName        string   `json:"providerName,omitempty"`
	CallName            string   `json:"callName"` // prefix/modelID 调用名
}

// ---------------------------------------------------------------------------
// MCP 工具与资源元数据（tools/list、resources/list、schema 自发现共用）
// ---------------------------------------------------------------------------

// ToolREST 描述工具对应的 REST 端点（一一映射）。
type ToolREST struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

// ToolMeta 是一个 Harness 工具的完整元数据。
type ToolMeta struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	REST        ToolREST       `json:"rest"`
	RiskLevel   string         `json:"riskLevel,omitempty"`
	DynamicRisk bool           `json:"dynamicRisk,omitempty"`
}

// ResourceMeta 是一个 MCP Resource 的元数据。
type ResourceMeta struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
}

// obj 构造 JSON Schema 对象（减少样板）。
func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func arr(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func integer(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func number(desc string) map[string]any {
	return map[string]any{"type": "number", "description": desc}
}

// HarnessTools 是 81 个核心工具的元数据表（顺序即文档顺序）。
var HarnessTools = []ToolMeta{
	{
		Name:        "availability_overview",
		Description: "全局可用性总览：每个 Provider 的 Key/模型计数、可用模型数、FreeHub 就绪状态与 Combo 摘要。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/availability"},
	},
	{
		Name:        "freehub_list",
		Description: "Free Hub（JetHub）只读视图：桥接 Provider、前缀、模型清单、就绪状态。绝不返回凭据。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/freehub"},
	},
	{
		Name:        "freehub_balance",
		Description: "Free Hub 余额查询：渠道级当前值（credit 维度聚合，120s/15s TTL 缓存）+ 领后快照 lastClaim（claimable/supportsOnboardingTasks/browserCarrierOnly 能力位）。两维度分离：响应不含任何模型可用性字段——模型可用性用 availability_overview 查询。providerId 省略 = 全部已启用且有余额数据面的渠道。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID（jethub- 前缀或裸渠道 id，如 minimax / jethub-minimax，内部归一；省略 = 全部已启用且有余额数据面的渠道）"),
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/freehub/balance"},
	},
	{
		Name:        "freehub_claim",
		Description: "Free Hub 单渠道每日领取（与 web 面板同一套 core claim 函数：继承 already-claimed 幂等/设备代次/Cap PoW/时区/refresh 前置；真领到才查领后余额并落快照）。accountId 省略 = 该渠道全部启用且有凭据账号串行（≥500ms）；dryRun 只返回计划、零上游调用；includeOnboardingTasks opt-in 附加一次性新人任务（默认关）。zcode 结构化跳过（需真实浏览器载体页）。不受 harness.readOnly 拦（领取收益类上游操作，与 invoke 先例一致）。",
		InputSchema: obj(map[string]any{
			"providerId":             str("Provider ID（必填；jethub- 前缀或裸渠道 id，内部归一）"),
			"accountId":              str("账号 ID（省略 = 该渠道全部启用且有凭据账号）"),
			"includeOnboardingTasks": boolean("附加一次性新人任务（opt-in，默认 false；仅 loomy/raccoon/magicrew 有效）"),
			"dryRun":                 boolean("试运行（默认 false；零上游调用）"),
		}, "providerId"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/freehub/claim"},
	},
	{
		Name:        "freehub_claim_all",
		Description: "Free Hub 全部已启用可 claim 渠道批量每日领取：串行、账号间 ≥500ms、总预算 120s（超预算剩余渠道 skipped reason=budget-exhausted）；单账号失败不阻断；already-claimed 幂等；dryRun 零上游调用。禁用渠道不可见；无 claim 能力渠道（cline/opencode/deveco/qurwork/accio/qiniu）与 zcode 列入 skipped。部分成功是正常态（summary 计数 + 逐条明细）。",
		InputSchema: obj(map[string]any{
			"dryRun":                 boolean("试运行（默认 false；零上游调用）"),
			"includeOnboardingTasks": boolean("附加一次性新人任务（opt-in，默认 false）"),
		}),
		REST: ToolREST{Method: "POST", Path: "/api/harness/freehub/claim-all"},
	},
	{
		Name:        "provider_list",
		Description: "列出全部 Provider（不含 Key 明文，Key 仅元数据）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/providers"},
	},
	{
		Name:        "provider_get",
		Description: "按 ID 获取单个 Provider 详情（含模型与 Key 元数据）。",
		InputSchema: obj(map[string]any{"id": str("Provider ID")}, "id"),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/providers/{id}"},
	},
	{
		Name:        "provider_create",
		Description: "创建 Provider（FreeHub APIType 被 403 FREEHUB_READ_ONLY 拦截）。",
		InputSchema: obj(map[string]any{
			"name":             str("显示名"),
			"prefix":           str("调用前缀（prefix/model）"),
			"baseUrl":          str("上游 Base URL"),
			"apiType":          str("openai | anthropic | nim | 空=openai 兼容"),
			"isActive":         boolean("是否启用"),
			"rotationStrategy": str("fill-first | round-robin | failover"),
		}, "prefix", "baseUrl"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/providers"},
	},
	{
		Name:        "provider_update",
		Description: "更新 Provider 字段（FreeHub 写操作被拦截）。",
		InputSchema: obj(map[string]any{"id": str("Provider ID")}, "id"),
		REST:        ToolREST{Method: "PATCH", Path: "/api/harness/providers/{id}"},
	},
	{
		Name:        "provider_delete",
		Description: "删除 Provider（FreeHub 写操作被拦截；同步清理 Combo/QuickSlot 陈旧引用）。",
		InputSchema: obj(map[string]any{"id": str("Provider ID")}, "id"),
		REST:        ToolREST{Method: "DELETE", Path: "/api/harness/providers/{id}"},
	},
	{
		Name:        "provider_reorder",
		Description: "按目标显示索引（1-based）重排普通 Provider 并持久化，返回脱敏后的 ProviderDTO 列表（local-engine Provider 固定排在前面不可重排）。",
		InputSchema: obj(map[string]any{
			"id":    str("Provider ID"),
			"index": integer("目标显示位置索引（1-based）"),
		}, "id", "index"),
		REST: ToolREST{Method: "PUT", Path: "/api/harness/providers/{id}/reorder"},
	},
	{
		Name:        "provider_validate",
		Description: "校验未落盘的 Provider 配置连通性（只探活不写入配置；临时 apiKey 绝不在响应、错误详情、审批预览或 Trace 中回显；纯公网直连走严格 SSRF/重定向/DNS-Rebinding 防护，开启 allowPrivate 或 useProxy 时受 readOnly 拦截并升级为 L2_HIGH 审批确认）。",
		InputSchema: obj(map[string]any{
			"baseUrl":      str("上游 Base URL"),
			"apiKey":       str("临时 API Key（仅用于探测，永不落盘或回显）"),
			"modelId":      str("可选：/v1/models 失败时回退探测 /v1/chat/completions 的模型 ID"),
			"useProxy":     boolean("是否走全局代理（开启时受 readOnly 拦截并触发 L2_HIGH 审批；allowPrivate=false 时仍拦截私网/回环目标）"),
			"allowPrivate": boolean("是否允许探测私网/回环地址（默认 false；开启时受 readOnly 拦截并触发 L2_HIGH 审批）"),
		}, "baseUrl", "apiKey"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/providers/validate"},
	},
	{
		Name:        "provider_bind_local_engine",
		Description: "将 local-engine Provider 绑定到指定本地引擎（不启停引擎，需要重启或重载 Manager 生效；L2 高危审批操作）。",
		InputSchema: obj(map[string]any{
			"id":       str("local-engine Provider ID"),
			"engineId": str("目标本地引擎 ID"),
		}, "id", "engineId"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/providers/{id}/local-engine/bind"},
	},
	{
		Name:        "key_list",
		Description: "列出 Provider 的 Key 元数据（掩码 + 指纹 + 健康状态，绝不含明文）。",
		InputSchema: obj(map[string]any{"providerId": str("Provider ID")}, "providerId"),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/providers/{providerId}/keys"},
	},
	{
		Name:        "key_add",
		Description: "为普通 Provider 添加 Key（只写不读：响应仅回元数据）。FreeHub 拦截。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID"),
			"key":        str("Key 明文（仅写入，永不回显）"),
			"name":       str("显示名"),
			"priority":   integer("优先级"),
			"isActive":   boolean("是否启用"),
			"account":    str("账号备注"),
		}, "providerId", "key"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/providers/{providerId}/keys"},
	},
	{
		Name:        "key_update",
		Description: "更新 Key 元数据/轮换 Key 值（部分更新；FreeHub 拦截）。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID"),
			"keyId":      str("Key ID"),
		}, "providerId", "keyId"),
		REST: ToolREST{Method: "PATCH", Path: "/api/harness/providers/{providerId}/keys/{keyId}"},
	},
	{
		Name:        "key_delete",
		Description: "删除/停用 Key，同步清理 Selector.manualPins 与 QuotaTracker（FreeHub 拦截）。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID"),
			"keyId":      str("Key ID（缺省 + keyIds 数组 = 批量）"),
			"keyIds":     arr(str("Key ID")),
		}, "providerId"),
		REST: ToolREST{Method: "DELETE", Path: "/api/harness/providers/{providerId}/keys/{keyId}"},
	},
	{
		Name:        "key_state",
		Description: "查询单 Key 的冷却状态、失败次数、在途计数与模型锁运行态（绝不返回明文 Key，仅掩码与指纹）。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID"),
			"keyId":      str("Key ID"),
		}, "providerId", "keyId"),
		REST: ToolREST{Method: "GET", Path: "/api/harness/providers/{providerId}/keys/{keyId}/state"},
	},
	{
		Name:        "key_activate",
		Description: "手动重置单 Key 的冷却状态并钉选为当前活跃 Key（受 harness.readOnly 与 FREEHUB_READ_ONLY 拦截）。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID"),
			"keyId":      str("Key ID"),
		}, "providerId", "keyId"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/providers/{providerId}/keys/{keyId}/activate"},
	},
	{
		Name:        "model_list",
		Description: "模型列表 + 多维筛选（providerId/managementMode/onlyAvailable/protocol/capability/modalityProfile/kind/quotaType/includeCombos）。",
		InputSchema: obj(map[string]any{
			"providerId":      str("按 Provider 过滤"),
			"managementMode":  str("manual | freehub | all（缺省 all）"),
			"onlyAvailable":   boolean("仅返回当前可用模型"),
			"protocol":        str("协议过滤（openai-compat 等 / image:gpt 等）"),
			"capability":      str("能力标签过滤（vision 等）"),
			"modalityProfile": str("模态 profile 过滤"),
			"kind":            str("Kind 过滤（text/image/embedding）"),
			"quotaType":       str("配额类型过滤"),
			"includeCombos":   boolean("附带 Combo 列表"),
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/models"},
	},
	{
		Name:        "model_upsert",
		Description: "创建或更新模型定义（capabilities 与 modalityProfile 正交写入；FreeHub 拦截）。",
		InputSchema: obj(map[string]any{
			"providerId":      str("Provider ID"),
			"modelId":         str("模型 ID"),
			"modalityProfile": str("写入时展开为 capabilities + kind"),
			"capabilities":    arr(str("原子能力标签")),
		}, "providerId", "modelId"),
		REST: ToolREST{Method: "PUT", Path: "/api/harness/providers/{providerId}/models/{modelId}"},
	},
	{
		Name:        "model_delete",
		Description: "删除模型定义（FreeHub 拦截）。",
		InputSchema: obj(map[string]any{
			"providerId": str("Provider ID"),
			"modelId":    str("模型 ID"),
		}, "providerId", "modelId"),
		REST: ToolREST{Method: "DELETE", Path: "/api/harness/providers/{providerId}/models/{modelId}"},
	},
	{
		Name:        "model_probe",
		Description: "探测：validate | key-test（pinnedKeyID 单次尝试不 failover，返回 recommendedAction 与 traceId）| protocol | capability（内置极小 PNG 探针）| fetch-models。",
		InputSchema: obj(map[string]any{
			"mode":       str("validate | key-test | protocol | capability | fetch-models"),
			"providerId": str("Provider ID"),
			"modelId":    str("模型 ID（key-test/protocol/capability 必填）"),
			"keyId":      str("钉选 Key ID（key-test；缺省=全部活跃 Key 逐个钉选）"),
			"keyIds":     arr(str("Key ID 列表")),
			"capability": str("capability 模式的目标能力（vision/video/image-generate/image-edit/embedding/text）"),
		}, "mode", "providerId"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/probe"},
	},
	{
		Name:        "model_invoke",
		Description: "全模态调用：text/multimodal/image-generate/image-edit/embedding；支持 keyId 钉选、REST SSE 实时流 + tinylab_trace 尾事件、includeTrace、includeMediaBase64；生成控制参数（maxTokens/max_tokens、temperature、topP、stop、seed）按目标模型协议自动注入正确位置（openai-compat/openai-responses/anthropic/google）。",
		InputSchema: obj(map[string]any{
			"model":              str("调用名（prefix/model 或 combo 名；与 providerId+modelId 二选一）"),
			"providerId":         str("Provider ID"),
			"modelId":            str("模型 ID"),
			"kind":               str("text | multimodal | image-generate | image-edit | embedding（缺省自动推断）"),
			"messages":           arr(map[string]any{"description": "OpenAI 形状消息（text/multimodal）"}),
			"prompt":             str("文本提示（text/image-generate）"),
			"input":              str("embedding 输入"),
			"images":             arr(str("data: URL 或 base64（multimodal/image-edit）")),
			"stream":             boolean("SSE 实时流"),
			"keyId":              str("钉选 Key ID"),
			"includeTrace":       boolean("响应附带 trace 记录"),
			"includeMediaBase64": boolean("响应保留媒体 base64（默认净化）"),
			"maxTokens":          integer("最大输出 token（text/multimodal；推理模型会将 reasoning tokens 计入该预算；兼容 max_tokens 别名，二者同用时 maxTokens 优先）"),
			"max_tokens":         integer("maxTokens 的 snake_case 别名"),
			"temperature":        number("采样温度（0-2）"),
			"topP":               number("top_p 核采样（0-1）"),
			"top_p":              number("topP 的 snake_case 别名（二者同用时 topP 优先）"),
			"stop":               str("停止序列（字符串或字符串数组；anthropic/google 目标映射为 stop_sequences/stopSequences）"),
			"seed":               integer("确定性采样种子（仅 openai-compat 支持）"),
		}),
		REST: ToolREST{Method: "POST", Path: "/api/harness/invoke"},
	},
	{
		Name:        "monitor_snapshot",
		Description: "Monitor 实时运行态快照：总请求/成功/错误/在途计数、在途请求清单（含 elapsedMs 与疑似卡死标记）、配额状态、冷却/锁定 Key、最近错误（强制脱敏）与 Trace 落盘保留策略。",
		InputSchema: obj(map[string]any{
			"includePlayground": boolean("是否附带 Playground 专用 ring 统计（默认 false）"),
			"recentErrorLimit":  integer("返回最近错误条数上限（默认 10，最大 50）"),
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/monitor/snapshot"},
	},
	{
		Name:        "monitor_clear_usage",
		Description: "清空 Monitor 内存用量统计环形缓冲（L2 高危审批操作，不可逆）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "DELETE", Path: "/api/harness/monitor/usage"},
	},
	{
		Name:        "monitor_reset_quota",
		Description: "重置 Key 冷却与配额锁并持久化状态（L2 高危审批操作；provider 与 model 均省略时全量重置）。",
		InputSchema: obj(map[string]any{
			"provider": str("可选：仅重置指定 Provider（ID 或名称）"),
			"model":    str("可选：仅重置指定模型 ID 的冷却锁"),
		}),
		REST: ToolREST{Method: "POST", Path: "/api/harness/monitor/reset-quota"},
	},
	{
		Name:        "trace_dates",
		Description: "列出磁盘 Request Trace 已落盘的日期列表（每日去重请求数、原始行数与文件大小）及保留策略（不含宿主机路径或本地脱敏开关）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/traces/dates"},
	},
	{
		Name:        "trace_diagnose",
		Description: "智能体排障聚合诊断：按时间窗口或指定日期聚类错误（按 Provider/Model/HTTP 状态/根因类别），计算延迟与 TTFT 的 p50/p95 分位、关联受影响 Key 的实时冷却/锁定态、最慢请求与排查建议。",
		InputSchema: obj(map[string]any{
			"windowMinutes": integer("统计时间窗口（分钟，默认 60，最大 1440；指定 date 时忽略）"),
			"date":          str("按磁盘日期诊断（YYYY-MM-DD 或 YYYYMMDD）"),
			"provider":      str("按 Provider 名称或 ID 过滤"),
			"model":         str("按模型过滤"),
			"limit":         integer("最大扫描条数（默认 200，最大 500）"),
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/traces/diagnose"},
	},
	{
		Name:        "trace_session",
		Description: "按 sessionKey 还原同一会话的请求时间线（按时间正序）、累计 Token 增长、以及跨请求的 Provider/Model/Key 切换记录。",
		InputSchema: obj(map[string]any{
			"sessionKey": str("会话标识（必填）"),
			"date":       str("可选磁盘日期（YYYY-MM-DD 或 YYYYMMDD）"),
			"limit":      integer("最多返回条数（默认 100，最大 200）"),
		}, "sessionKey"),
		REST: ToolREST{Method: "GET", Path: "/api/harness/traces/sessions/{sessionKey}"},
	},
	{
		Name:        "trace_list",
		Description: "请求 Trace 列表：支持内存/磁盘/合并数据源（source=memory|disk|all）、按日期与多维筛选（origin/provider/model/keyId/sessionKey/provenance/status/onlyErrors/includeInflight/dedup/q）与分页，输出一律强制脱敏。",
		InputSchema: obj(map[string]any{
			"source":          str("memory（默认）| disk | all"),
			"date":            str("磁盘日期（YYYY-MM-DD 或 YYYYMMDD）"),
			"origin":          str("proxy | playground | harness | all（默认 all）"),
			"provider":        str("按 Provider 名称或 ID 过滤"),
			"model":           str("按模型或原始模型过滤"),
			"keyId":           str("按 Key ID 或名称过滤"),
			"sessionKey":      str("按会话标识过滤"),
			"provenance":      str("按来源归因过滤（子串匹配）"),
			"status":          str("按状态过滤（success/error/processing）"),
			"onlyErrors":      boolean("仅返回失败请求"),
			"includeInflight": boolean("是否合并当前在途 processing 请求"),
			"dedup":           boolean("磁盘索引按 reqID 去重仅保留最新尝试（默认 true）"),
			"limit":           integer("条数上限（默认 50，最大 200）"),
			"offset":          integer("分页偏移（默认 0，最大 5000）"),
			"q":               str("全文模糊匹配"),
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/traces"},
	},
	{
		Name:        "trace_get",
		Description: "单条 Trace 详情：内存 TraceCache 0ms 优先 + 磁盘 FlushTraces 完整还原（含多尝试 attempts[] 时间线）；支持 bodyView=preview（SSE 自动折叠摘要）/raw/none、maxBodyBytes（默认 8KiB，最大 64KiB）、includeHeaders 与 attempt 指定；所有输出强制脱敏。",
		InputSchema: obj(map[string]any{
			"id":             str("Trace/请求 ID"),
			"format":         str("structured（默认）| raw-jsonl | otlp-lite"),
			"includeHeaders": boolean("是否附带脱敏后的 reqHeaders/respHeaders（默认 false）"),
			"includeBodies":  boolean("是否附带请求/响应载荷（默认 true）"),
			"bodyView":       str("preview（默认，SSE 折叠摘要）| raw | none"),
			"maxBodyBytes":   integer("单段载荷最大字节数（默认 8192，最大 65536）"),
			"attempt":        integer("仅展开指定第 N 次尝试（0=全部）"),
		}, "id"),
		REST: ToolREST{Method: "GET", Path: "/api/harness/traces/{id}"},
	},
	{
		Name:        "trace_clear",
		Description: "清空全部请求追踪记录（磁盘 Trace 文件与内存 TraceCache，L2 高危审批操作，不可逆；响应绝不暴露宿主机路径）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/traces/clear"},
	},
	{
		Name:        "console_logs_list",
		Description: "分页读取服务端控制台日志（最新优先；支持 level/q/limit/offset 过滤；强制脱敏所有明文凭据、Bearer/API Key、带密码 URL 与 Cookie）。",
		InputSchema: obj(map[string]any{
			"level":  str("日志等级过滤：ALL（默认）| ERROR | WARN | INFO | DEBUG（大小写宽容）"),
			"q":      str("大小写不敏感关键字过滤（在脱敏后的文本上匹配）"),
			"limit":  integer("返回条数上限（默认 100，最小 1，最大 500）"),
			"offset": integer("非负分页偏移（默认 0）"),
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/console-logs"},
	},
	{
		Name:        "console_logs_clear",
		Description: "清空服务端控制台日志缓冲（L2 高危审批操作，不可逆）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "DELETE", Path: "/api/harness/console-logs"},
	},
	{
		Name:        "combo_list",
		Description: "列出全部 Combo（含策略、模型顺序、组合开关、单模型禁用清单与可用模型数）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/combos"},
	},
	{
		Name:        "combo_get",
		Description: "按 ID 获取单个 Combo 详情。",
		InputSchema: obj(map[string]any{"id": str("Combo ID")}, "id"),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/combos/{id}"},
	},
	{
		Name:        "combo_create",
		Description: "创建 Combo（支持策略 fallback | round-robin | greedy-squirrel、有序模型列表、开关与禁用模型）。",
		InputSchema: obj(map[string]any{
			"id":             str("自定义 ID（省略自动生成）"),
			"name":           str("Combo 名称（必填，唯一调用名）"),
			"strategy":       str("fallback | round-robin | greedy-squirrel（缺省 fallback）"),
			"models":         arr(str("有序模型引用（prefix/modelId）")),
			"disabled":       boolean("是否禁用该 Combo（缺省 false）"),
			"disabledModels": arr(str("单模型禁用列表")),
		}, "name"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/combos"},
	},
	{
		Name:        "combo_update",
		Description: "部分更新 Combo：支持改名、切策略、模型增删与重排（models）、组合级开关（disabled）、单模型级开关（disabledModels）。",
		InputSchema: obj(map[string]any{
			"id":             str("Combo ID"),
			"name":           str("Combo 名称"),
			"strategy":       str("fallback | round-robin | greedy-squirrel"),
			"models":         arr(str("有序模型引用列表（覆盖，用于增删或重排模型顺序）")),
			"disabled":       boolean("组合级禁用开关"),
			"disabledModels": arr(str("单模型禁用列表（覆盖，用于开关单个模型）")),
		}, "id"),
		REST: ToolREST{Method: "PATCH", Path: "/api/harness/combos/{id}"},
	},
	{
		Name:        "combo_delete",
		Description: "删除 Combo（同步清理 QuickSlot 中指向该 Combo 的陈旧引用）。",
		InputSchema: obj(map[string]any{"id": str("Combo ID")}, "id"),
		REST:        ToolREST{Method: "DELETE", Path: "/api/harness/combos/{id}"},
	},
	{
		Name:        "combo_reorder",
		Description: "按 ids 顺序重排 Combo 列表；未列出的既有 Combo 保持相对顺序追加在末尾。",
		InputSchema: obj(map[string]any{
			"ids": arr(str("按目标顺序排列的 Combo ID 列表")),
		}, "ids"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/combos/reorder"},
	},
	{
		Name:        "combo_cleanup",
		Description: "清理所有 Combo 中失效的 Provider/Model 引用并持久化（L2 高危审批操作）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/combos/cleanup"},
	},
	{
		Name:        "combo_speed_test",
		Description: "并发对指定 Combo 的所有模型进行流式测速，按得分重排并持久化（受总超时与并发名额控制）。",
		InputSchema: obj(map[string]any{"id": str("Combo ID")}, "id"),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/combos/{id}/speed-test"},
	},
	{
		Name:        "combo_speed_results",
		Description: "查询指定 Combo 最近一次测速结果。",
		InputSchema: obj(map[string]any{"id": str("Combo ID")}, "id"),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/combos/{id}/speed-results"},
	},
	{
		Name:        "quickslot_list",
		Description: "列出全部 QuickSlot（按 order 升序，含模型列表、开关状态、单模型禁用清单、order 与当前选中模型）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/quickslots"},
	},
	{
		Name:        "quickslot_get",
		Description: "按 ID 获取单个 QuickSlot 详情。",
		InputSchema: obj(map[string]any{"id": str("QuickSlot ID")}, "id"),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/quickslots/{id}"},
	},
	{
		Name:        "quickslot_create",
		Description: "创建 QuickSlot（预设模型切换槽；order 省略时自动排在末尾）。",
		InputSchema: obj(map[string]any{
			"id":             str("自定义 ID（省略自动生成）"),
			"name":           str("QuickSlot 名称（必填，唯一调用名）"),
			"models":         arr(str("有序模型引用列表（prefix/modelId 或 combo 名）")),
			"disabled":       boolean("是否禁用该 QuickSlot（缺省 false）"),
			"disabledModels": arr(str("单模型禁用列表")),
			"order":          integer("展示排序序号（缺省自动取 maxOrder+1）"),
			"selectedIndex":  integer("当前选中模型索引（0-based，越界自动钳制）"),
			"selectedModel":  str("按模型名指定当前选中模型（须存在于 models 中）"),
		}, "name"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/quickslots"},
	},
	{
		Name:        "quickslot_update",
		Description: "部分更新 QuickSlot：支持改名、模型增删与重排（models，自动跟随原选中模型）、槽位级开关（disabled）、单模型级开关（disabledModels）、展示序号（order）与活跃模型切换（selectedIndex / selectedModel）。",
		InputSchema: obj(map[string]any{
			"id":             str("QuickSlot ID"),
			"name":           str("QuickSlot 名称"),
			"models":         arr(str("有序模型引用列表（覆盖，用于增删或重排槽内模型顺序）")),
			"disabled":       boolean("槽位级禁用开关"),
			"disabledModels": arr(str("单模型禁用列表（覆盖，用于开关单个模型）")),
			"order":          integer("展示排序序号"),
			"selectedIndex":  integer("切换当前选中模型索引（0-based，越界自动钳制）"),
			"selectedModel":  str("按模型名切换当前选中模型（selectedIndex 缺省时生效）"),
		}, "id"),
		REST: ToolREST{Method: "PATCH", Path: "/api/harness/quickslots/{id}"},
	},
	{
		Name:        "quickslot_delete",
		Description: "删除 QuickSlot。",
		InputSchema: obj(map[string]any{"id": str("QuickSlot ID")}, "id"),
		REST:        ToolREST{Method: "DELETE", Path: "/api/harness/quickslots/{id}"},
	},
	{
		Name:        "quickslot_reorder",
		Description: "按 ids 顺序重排 QuickSlot 并重新分配连续的 1..N order 序号；未列出的既有槽位按原 order 顺延追加在末尾。",
		InputSchema: obj(map[string]any{
			"ids": arr(str("按目标顺序排列的 QuickSlot ID 列表")),
		}, "ids"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/quickslots/reorder"},
	},
	{
		Name:        "quickslot_select",
		Description: "原子切换 QuickSlot 当前选中槽位索引并触发即时重路由。",
		InputSchema: obj(map[string]any{
			"id":            str("QuickSlot ID"),
			"selectedIndex": integer("目标选中索引（0-based，越界自动钳制）"),
		}, "id", "selectedIndex"),
		REST: ToolREST{Method: "PATCH", Path: "/api/harness/quickslots/{id}/selected-index"},
	},
	{
		Name:        "quickslot_cleanup",
		Description: "清理所有 QuickSlot 中失效的 Provider/Model/Combo 引用并持久化（L2 高危审批操作）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/quickslots/cleanup"},
	},
	{
		Name:        "quickslot_preset_list",
		Description: "列出全部已保存的 QuickSlot 预设。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/quickslots/presets"},
	},
	{
		Name:        "quickslot_preset_save",
		Description: "将当前 QuickSlot 配置快照保存为命名预设（同名覆盖）。",
		InputSchema: obj(map[string]any{
			"name": str("预设名称（必填）"),
		}, "name"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/quickslots/presets"},
	},
	{
		Name:        "quickslot_preset_apply",
		Description: "应用指定 QuickSlot 预设，覆盖当前槽位模型路由并触发即时重路由（L2 高危审批操作）。",
		InputSchema: obj(map[string]any{
			"id":   str("预设名称（与 name 等价）"),
			"name": str("预设名称（与 id 等价）"),
		}),
		REST: ToolREST{Method: "POST", Path: "/api/harness/quickslots/presets/{id}/apply"},
	},
	{
		Name:        "quickslot_preset_delete",
		Description: "删除指定的 QuickSlot 预设（L2 高危审批操作）。",
		InputSchema: obj(map[string]any{
			"id":   str("预设名称（与 name 等价）"),
			"name": str("预设名称（与 id 等价）"),
		}),
		REST: ToolREST{Method: "DELETE", Path: "/api/harness/quickslots/presets/{id}"},
	},
	{
		Name:        "engine_guide",
		Description: "本地引擎使用指南（面向无文档 AI 智能体）：返回统一网关调用格式 localengine/<engineId>、模型命名规范（enginename-modelname-ctx，如 llama-qwen35-256）、启停开关、工作流、规则约束、每个引擎的实时状态与启动/调用示例。",
		InputSchema: obj(map[string]any{"engineId": str("可选本地引擎 ID；省略返回全部已配置引擎的使用指南")}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/engines/guide"},
	},
	{
		Name:        "engine_config",
		Description: "读取完整本地引擎配置（enabled、所有 EngineSpec 的 enabled/executable/workingDir/args/env/port/upstreamModel/healthCheck/profiles/allowedOverrides）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/engines/config"},
	},
	{
		Name:        "engine_upsert",
		Description: "新增或更新一个本地引擎配置（EngineSpec），写入 config.yaml 并热重载 Manager 与网关 localengine/* 模型列表，无需重启 TinyLab。引擎 ID 请遵循命名规范 enginename-modelname-ctx（如 llama-qwen35-256、strata-qwen4-384），调用方式统一为 localengine/<id>。",
		InputSchema: obj(map[string]any{
			"id":               str("本地引擎 ID（必填，命名规范：enginename-modelname-ctx，例如 llama-qwen35-256）"),
			"enabled":          boolean("是否启用该引擎（默认 true；关闭后不可通过网关 localengine/<id> 访问）"),
			"executable":       str("可执行文件路径（必填）"),
			"workingDir":       str("工作目录"),
			"upstreamModel":    str("可选：转发给本地推理服务时的上游 model 字段（留空则直接传引擎 ID）"),
			"exclusiveGroup":   str("互斥组名（同组引擎互斥）"),
			"host":             str("监听回环地址（默认 127.0.0.1）"),
			"port":             integer("监听端口（必填，1-65535）"),
			"startTimeoutSec":  integer("启动超时秒数"),
			"args":             arr(str("结构化命令行参数列表")),
			"requiredPaths":    arr(str("启动前必须存在的路径列表")),
			"allowedOverrides": arr(str("允许 engine_start.overrides 覆盖的参数白名单")),
			"env":              map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "环境变量键值映射"},
			"healthCheck":      map[string]any{"type": "object", "description": "健康探活配置（type/path/timeoutSec/intervalMs/expectedStatus）"},
			"profiles":         map[string]any{"type": "object", "description": "命名启动档案（name -> {args, env}）"},
		}, "id", "executable", "port"),
		REST: ToolREST{Method: "PUT", Path: "/api/harness/engines/{id}"},
	},
	{
		Name:        "engine_set_enabled",
		Description: "开启或关闭单个已注册本地引擎的可用开关，立即更新网关 localengine/* 模型列表与访问权限（关闭后不可访问）。",
		InputSchema: obj(map[string]any{
			"engineId": str("本地引擎 ID"),
			"enabled":  boolean("true 启用，false 禁用"),
		}, "engineId", "enabled"),
		REST: ToolREST{Method: "PUT", Path: "/api/harness/engines/{id}/enabled"},
	},
	{
		Name:        "engine_delete",
		Description: "删除已停止的本地引擎配置并热重载 Manager；运行中引擎须先 engine_stop。",
		InputSchema: obj(map[string]any{"engineId": str("本地引擎 ID")}, "engineId"),
		REST:        ToolREST{Method: "DELETE", Path: "/api/harness/engines/{id}"},
	},
	{
		Name:        "engine_list",
		Description: "本地引擎只读列表：启用/控制状态、readOnly 与每个引擎的生命周期快照。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/engines"},
	},
	{
		Name:        "engine_status",
		Description: "按 engineId 查询本地引擎状态，只读。",
		InputSchema: obj(map[string]any{"engineId": str("本地引擎 ID")}, "engineId"),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/engines/{id}/status"},
	},
	{
		Name:        "engine_start",
		Description: "通过本地引擎 Manager 启动/切换：profile/modelId/forceSwitch/overrides；preflight、互斥组和所有权检查全部复用 Manager。",
		InputSchema: obj(map[string]any{
			"engineId":    str("本地引擎 ID"),
			"profile":     str("可选 Profile 名称"),
			"modelId":     str("可选目标模型 ID"),
			"forceSwitch": boolean("是否强制停止同组旧实例（默认 false）"),
			"overrides":   map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "仅允许 allowedOverrides 中的结构化参数"},
		}, "engineId"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/engines/{id}/start"},
	},
	{
		Name:        "engine_stop",
		Description: "停止本管理器拥有的引擎 Job；外部进程不会被 terminate，幂等停止返回当前状态。",
		InputSchema: obj(map[string]any{"engineId": str("本地引擎 ID")}, "engineId"),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/engines/{id}/stop"},
	},
	{
		Name:        "engine_stop_all",
		Description: "停止所有本管理器拥有的引擎 Job；不探测或 terminate 外部进程。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/engines/stop-all"},
	},
	{
		Name:        "engine_logs",
		Description: "读取单个引擎的有界环形日志；engineId 为空时读全局环形日志。",
		InputSchema: obj(map[string]any{"engineId": str("本地引擎 ID；省略读全局日志")}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/engines/{id}/logs"},
	},
	{
		Name:        "approval_list",
		Description: "列出当前待批及近期已决的高危操作审批单（不含 uiConfirmNonce）",
		InputSchema: obj(map[string]any{
			"limit": map[string]any{"type": "integer", "description": "返回最大条数（默认 50）"},
		}),
		REST: ToolREST{Method: "GET", Path: "/api/harness/approvals"},
	},
	{
		Name:        "approval_status",
		Description: "查询单条审批单状态、原因及已批准执行结果（不含 uiConfirmNonce）",
		InputSchema: obj(map[string]any{
			"id": map[string]any{"type": "string", "description": "审批单 ID"},
		}, "id"),
		REST: ToolREST{Method: "GET", Path: "/api/harness/approvals/{id}"},
	},
	{
		Name:        "approval_wait",
		Description: "阻塞等待指定审批单直至终态或达到 waitSec（默认 45s，上限 120s）",
		InputSchema: obj(map[string]any{
			"id":      map[string]any{"type": "string", "description": "审批单 ID"},
			"waitSec": map[string]any{"type": "integer", "description": "最大等待秒数（默认 45，上限 120）"},
		}, "id"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/approvals/{id}/wait"},
	},
	{
		Name:        "approval_cancel",
		Description: "由调用方撤销尚未决议的待批请求",
		InputSchema: obj(map[string]any{
			"id":     map[string]any{"type": "string", "description": "审批单 ID"},
			"reason": map[string]any{"type": "string", "description": "撤销原因（可选）"},
		}, "id"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/approvals/{id}/cancel"},
	},
	{
		Name:        "settings_get",
		Description: "读取系统配置脱敏视图（绝不返回密码/密文/哈希、harness.token、proxy URL 密码或嵌套敏感凭据；harness.token 仅返回 hasToken/tokenMasked/tokenFingerprint）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/settings"},
	},
	{
		Name:        "settings_update",
		Description: "部分更新系统配置（严格精确键名匹配、拒绝未知字段与重复大小写键；恒受 harness.readOnly 拦截；本地敏感保护开关对 Harness 严格不可见且不可修改）。动态分级：port/server/proxy/security/harness/localEngines、download 外部工具/Cookie 路径（ytDlpPath/ffmpegPath/browserCookies/cookiesPath）、archive 外部工具路径（sevenZipPath/rarPath）及 assistant.approvalPolicy=auto 为 L3_CRITICAL 红框强确认；trace 及上述模块其余子字段与目录字段为 L2_HIGH；theme/consoleLogMaxLines/usageRingSize/quickSlotOnly/debugMode/shortcuts/enablePlayground 为 L1_LOW。",
		InputSchema: obj(map[string]any{
			"port":               integer("主服务监听端口（L3_CRITICAL）"),
			"consoleLogMaxLines": integer("控制台日志保留行数（L1_LOW）"),
			"usageRingSize":      integer("内存用量 RingBuffer 大小（L1_LOW）"),
			"rotation":           map[string]any{"type": "object", "description": "Key 轮询配置（L2_HIGH）"},
			"enablePlayground":   boolean("是否启用 Playground（L1_LOW）"),
			"quickSlotOnly":      boolean("/v1/models 是否仅返回 QuickSlot 模型（L1_LOW）"),
			"debugMode":          boolean("调试模式开关（L1_LOW）"),
			"trace":              map[string]any{"type": "object", "description": "Request Tracing 配置（L2_HIGH；敏感保护开关仅限本地 Web UI，Harness 不可见且不可修改）"},
			"proxy":              map[string]any{"type": "object", "description": "全局代理配置（L3_CRITICAL）"},
			"server":             map[string]any{"type": "object", "description": "HTTP 服务超时配置（L3_CRITICAL）"},
			"download":           map[string]any{"type": "object", "description": "下载器配置（ytDlpPath/ffmpegPath/browserCookies/cookiesPath 为 L3_CRITICAL，其余为 L2_HIGH）"},
			"shortcuts":          map[string]any{"type": "object", "description": "快捷键覆盖映射（L1_LOW）"},
			"security":           map[string]any{"type": "object", "description": "管理密码保护配置（L3_CRITICAL；密码仅写入永不回显）"},
			"anySearch":          map[string]any{"type": "object", "description": "AnySearch 搜索配置（L2_HIGH）"},
			"theme":              map[string]any{"type": "object", "description": "主题偏好配置（L1_LOW）"},
			"imageSaveDir":       str("图片保存目录（L2_HIGH）"),
			"docDir":             str("文档目录（L2_HIGH）"),
			"gamesDir":           str("Demo 游戏目录（L2_HIGH）"),
			"musicDir":           str("音乐目录，须位于 configDir 内（L2_HIGH）"),
			"storyDir":           str("故事目录，须位于 configDir 内（L2_HIGH）"),
			"archive":            map[string]any{"type": "object", "description": "归档工具配置（sevenZipPath/rarPath 为 L3_CRITICAL，其余为 L2_HIGH）"},
			"assistant":          map[string]any{"type": "object", "description": "智能助手配置（approvalPolicy=auto 为 L3_CRITICAL，其余为 L2_HIGH）"},
			"pet":                map[string]any{"type": "object", "description": "桌面宠物配置（L2_HIGH）"},
			"galleryExclude":     map[string]any{"type": "object", "description": "Gallery 排除过滤配置（L2_HIGH）"},
			"harness":            map[string]any{"type": "object", "description": "Harness 自身配置（L3_CRITICAL；token 仅写入永不回显）"},
			"localEngines":       map[string]any{"type": "object", "description": "本地引擎总开关配置（L3_CRITICAL）"},
		}),
		REST: ToolREST{Method: "PATCH", Path: "/api/harness/settings"},
	},
	{
		Name:        "auth_status",
		Description: "查询管理密码保护与 Harness 鉴权模式状态（绝不返回任何密钥或密码哈希）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/auth/status"},
	},
	{
		Name:        "auth_password_configure",
		Description: "配置管理 UI 密码保护（setup / change / disable）。强制 L3_CRITICAL 红框强确认并受 harness.readOnly 拦截；密码参数在弹窗、日志与 Trace 中强制掩码为 ***。",
		InputSchema: obj(map[string]any{
			"action":          str("setup | change | disable（必填）"),
			"password":        str("新密码（setup / change 必填，永不回显）"),
			"currentPassword": str("当前密码（可选；传入时执行常量时间校验，永不回显）"),
		}, "action"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/auth/password"},
	},
	{
		Name:        "system_reload",
		Description: "从磁盘 config.yaml 热重载配置并刷新注册表与运行时组件（L2_HIGH 审批确认，受 harness.readOnly 拦截）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/system/reload"},
	},
	{
		Name:        "system_shutdown",
		Description: "优雅关闭 TinyLab 进程（强制 L3_CRITICAL 红框强确认，受 harness.readOnly 拦截；先返回成功响应再异步执行关闭）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "POST", Path: "/api/harness/system/shutdown"},
	},
	{
		Name:        "ui_catalog",
		Description: "获取受控 Web UI 页面/弹窗白名单（含只读放行标记与参数要求）及实例特性开关。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/ui/catalog"},
	},
	{
		Name:        "ui_state",
		Description: "查询当前活跃 UI 客户端数与主控端页面/弹窗状态快照（不含表单内容、审批状态或凭据）。",
		InputSchema: obj(map[string]any{}),
		REST:        ToolREST{Method: "GET", Path: "/api/harness/ui/state"},
	},
	{
		Name:        "ui_navigate",
		Description: "导航主控制台 Web UI 到白名单页面/子页面（harness.readOnly=true 时仍放行；无窗口时可自动唤醒）。",
		InputSchema: obj(map[string]any{
			"page":         str("目标白名单页面 ID（见 ui_catalog）"),
			"subPage":      str("可选子页面 ID"),
			"targetId":     str("可选目标对象 ID（如 providers/detail 的 providerId）"),
			"providerId":   str("targetId 别名"),
			"storyTab":     str("utility/storyMaker 可选页签"),
			"wakeIfClosed": boolean("无活跃窗口时是否自动唤醒桌面主窗（默认 true）"),
		}, "page"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/ui/navigate"},
	},
	{
		Name:        "ui_modal",
		Description: "打开或关闭受控白名单弹窗（严格禁止安全/登录/审批/密码/确认目标；harness.readOnly=true 时仅放行只读查看类弹窗如 monitor.requestInfo）。",
		InputSchema: obj(map[string]any{
			"action":       str("open 或 close（默认 open）"),
			"modalId":      str("目标白名单弹窗 ID（见 ui_catalog）"),
			"params":       map[string]any{"type": "object", "description": "弹窗参数（见 ui_catalog）"},
			"wakeIfClosed": boolean("无活跃窗口时是否自动唤醒桌面主窗（默认 true）"),
		}, "modalId"),
		REST: ToolREST{Method: "POST", Path: "/api/harness/ui/modal"},
	},
}

func init() {
	for i := range HarnessTools {
		p := ToolRiskProfile(HarnessTools[i].Name)
		HarnessTools[i].RiskLevel = p.RiskLevel
		HarnessTools[i].DynamicRisk = p.DynamicRisk
	}
}

// MCPResources 是 MCP resources/list 暴露的资源。
var MCPResources = []ResourceMeta{
	{URI: "tinylab://availability", Name: "availability", Description: "全局可用性总览（JSON）", MimeType: "application/json"},
	{URI: "tinylab://freehub", Name: "freehub", Description: "Free Hub 只读视图（JSON）", MimeType: "application/json"},
	{URI: "tinylab://providers", Name: "providers", Description: "Provider 列表（JSON，无 Key 明文）", MimeType: "application/json"},
	{URI: "tinylab://models", Name: "models", Description: "模型列表（JSON，含能力/协议维度）", MimeType: "application/json"},
	{URI: "tinylab://combos", Name: "combos", Description: "Combo 列表（JSON）", MimeType: "application/json"},
	{URI: "tinylab://quickslots", Name: "quickslots", Description: "QuickSlot 列表（JSON，按 order 升序）", MimeType: "application/json"},
	{URI: "tinylab://engines", Name: "engines", Description: "本地引擎只读状态列表（JSON）", MimeType: "application/json"},
	{URI: "tinylab://engines/guide", Name: "engines-guide", Description: "本地引擎自包含使用指南与实时调用示例（JSON）", MimeType: "application/json"},
	{URI: "tinylab://monitor/snapshot", Name: "monitor-snapshot", Description: "Monitor 实时运行态快照（JSON，强制脱敏）", MimeType: "application/json"},
	{URI: "tinylab://monitor/inflight", Name: "monitor-inflight", Description: "当前在途请求列表（JSON）", MimeType: "application/json"},
	{URI: "tinylab://traces/dates", Name: "traces-dates", Description: "磁盘 Trace 日期清单（JSON）", MimeType: "application/json"},
	{URI: "tinylab://traces/errors", Name: "traces-errors", Description: "最近错误 Trace 列表（JSON，强制脱敏）", MimeType: "application/json"},
	{URI: "tinylab://traces/recent", Name: "traces-recent", Description: "最近 Trace 列表（JSON，含在途）", MimeType: "application/json"},
	{URI: "tinylab://traces/{id}", Name: "trace", Description: "单条 Trace 详情（JSON，含 attempts 与 SSE 折叠摘要）", MimeType: "application/json"},
	{URI: "tinylab://settings", Name: "settings", Description: "系统配置脱敏视图（JSON，不含任何明文凭据）", MimeType: "application/json"},
	{URI: "tinylab://console/logs", Name: "console-logs", Description: "服务端控制台最近 100 条日志（JSON，强制敏感信息脱敏）", MimeType: "application/json"},
	{URI: "tinylab://ui/catalog", Name: "ui-catalog", Description: "受控 Web UI 页面与弹窗白名单及特性开关（JSON）", MimeType: "application/json"},
}

// HarnessSchema 是 GET /api/harness/schema 自发现文档。
type HarnessSchema struct {
	Name             string              `json:"name"`
	Version          string              `json:"version"`
	Transport        map[string]any      `json:"transport"`
	Tools            []ToolMeta          `json:"tools"`
	Resources        []ResourceMeta      `json:"resources"`
	ErrorCodes       []ErrorCodeDoc      `json:"errorCodes"`
	Capabilities     []string            `json:"capabilities"`
	ModalityProfiles map[string][]string `json:"modalityProfiles"`
	Protocols        []string            `json:"protocols"`
	Limits           map[string]any      `json:"limits"`
}

// ErrorCodeDoc 是一个错误码的文档条目。
type ErrorCodeDoc struct {
	Code    string `json:"code"`
	Status  int    `json:"status"`
	Message string `json:"message"`
}

// ErrorCodeDocs 是错误码文档表。
var ErrorCodeDocs = []ErrorCodeDoc{
	{ErrCodeUnauthorized, 401, "Host/Origin 非本机或 token 校验失败"},
	{ErrCodeAuthTokenRequired, 401, "passwordEnabled 已开启但未配置 harness.token（fail-closed）"},
	{ErrCodeReadOnlyMode, 403, "harness.readOnly 全局只读守卫拦截写操作"},
	{ErrCodeFreeHubReadOnly, 403, "FreeHub（JetHub）Provider 写操作一律拦截"},
	{ErrCodeNotFound, 404, "目标资源不存在"},
	{ErrCodeConflict, 409, "资源冲突（如重复 ID/前缀）"},
	{ErrCodeValidation, 422, "请求参数校验失败"},
	{ErrCodeFreeHubNotReady, 503, "FreeHub Provider 未就绪（绝不自动弹窗启动）"},
	{ErrCodeRateLimited, 429, "探测/调用并发超限"},
	{ErrCodeNoAvailableKey, 502, "无可用 Key"},
	{ErrCodeUpstreamError, 502, "上游错误"},
	{ErrCodeUpstreamUnreachable, 502, "上游网络不可达（connection refused / DNS 失败 / 端口未监听），非 Key 配额耗尽；details 含 keyCount/lastErrorCategory 等诊断"},
	{ErrCodeUpstreamTimeout, 504, "上游超时"},
	{ErrCodeInternal, 500, "内部错误"},
	{ErrCodeEngineControlDisabled, 403, "localEngines.enabled 未启用，仅列表/状态/日志只读"},
	{ErrCodeEngineDisabled, 403, "单个本地引擎已禁用"},
	{ErrCodeEngineBusy, 409, "本地引擎互斥组忙或 wait_then_reject 切换被拒绝"},
	{ErrCodeEngineExternalNotManaged, 409, "停止目标不属于本管理器，绝不 terminate 外部进程"},
	{ErrCodeEnginePortOccupiedExternal, 409, "目标端口被外部进程占用"},
	{ErrCodeEngineStartFailed, 500, "本地引擎启动失败"},
	{ErrCodeEngineStopFailed, 500, "本地引擎停止失败"},
	{ErrCodeEngineNotReady, 503, "本地引擎健康探活未就绪"},
	{ErrCodeEnginePreflightFailed, 422, "本地引擎 executable/workingDir/requiredPaths/allowedOverrides preflight 失败"},
	{ErrCodeApprovalRequired, 409, "高危操作需要 Web UI 弹窗审批"},
	{ErrCodeApprovalPending, 202, "审批单已提交并等待用户确认，可调用 approval_wait 继续等待"},
	{ErrCodeApprovalDenied, 403, "用户拒绝执行或调用方已撤销审批"},
	{ErrCodeApprovalTimeout, 504, "高危操作审批等待超时"},
	{ErrCodeApprovalNoUIClient, 409, "当前无活跃 Web UI 客户端可确认高危操作（fail-closed）"},
	{ErrCodeUINoClient, 409, "当前无活跃 Web UI 客户端可执行界面控制指令"},
	{ErrCodeUITargetUnavailable, 422, "目标页面或弹窗在当前实例不可用"},
	{ErrCodeUIForbiddenTarget, 403, "目标属于安全/登录/审批/密码或禁止控制层"},
	{ErrCodeUICommandTimeout, 504, "等待 Web UI 执行指令回执超时"},
}
