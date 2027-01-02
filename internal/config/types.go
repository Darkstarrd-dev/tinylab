package config

import (
	"encoding/json"
	"strings"

	"gopkg.in/yaml.v3"
)

// RotationConfig controls key selection behavior.
type RotationConfig struct {
	Strategy    string `yaml:"strategy" json:"strategy"`
	StickyLimit int    `yaml:"stickyLimit" json:"stickyLimit"`
	MaxRetries  int    `yaml:"maxRetries" json:"maxRetries"`
	// Deprecated: 历史遗留字段，当前退避序列由指数退避与 RetryIntervalOverrideSec 驱动；
	// 为保持 config.yaml 的 KnownFields(true) 解码兼容性保留。
	RetryDelaySec int    `yaml:"retryDelaySec" json:"retryDelaySec"`
	BackoffMaxSec int    `yaml:"backoffMaxSec" json:"backoffMaxSec"`
	StatePersist  bool   `yaml:"state_persist" json:"statePersist"`
	StatePath     string `yaml:"state_path" json:"statePath"`
}

// Key represents one API key within a provider.
type Key struct {
	ID       string `yaml:"id" json:"id"`
	Key      string `yaml:"key" json:"key"`
	Name     string `yaml:"name" json:"name"`
	Priority int    `yaml:"priority" json:"priority"`
	IsActive bool   `yaml:"isActive" json:"isActive"`
	Account  string `yaml:"account,omitempty" json:"account,omitempty"`
	// Proxy is this key's **own egress proxy** (`http://host:port`; empty =
	// follow the provider's Use Proxy setting, then direct).
	//
	// 为什么是 key 级而不是 provider 级：有些上游按**出口 IP** 限额（opencode 的
	// 匿名通道即如此），同一个 provider 的多个账号要各自拿到独立额度，就只能各自
	// 走一条出口。provider 级的 Use Proxy 做不到这件事。
	//
	// ⚠️ **默认为空 ⇒ 行为与本次改动之前逐字节相同**（只有显式设置过的 key 才会
	// 走独立的出口 transport）。Free Hub 的 per-account 代理由 `SyncKeys` 写在这
	// 里；手写的 provider 也可以直接填。
	Proxy string `yaml:"proxy,omitempty" json:"proxy,omitempty"`
}

// Protocol values identify the upstream API protocols that a model is known
// to support, as determined by probing (Step 3b). They are persisted on
// ModelDef.Protocols and consumed by the multi-protocol composite detection UI.
const (
	ProtocolOpenAICompat    = "openai-compat"    // OpenAI Chat Completions compatible
	ProtocolOpenAIResponses = "openai-responses" // OpenAI Responses API
	ProtocolAnthropic       = "anthropic"        // Anthropic Messages API
	ProtocolOpenAIEmbedding = "openai-embedding" // OpenAI Embeddings API
	ProtocolGoogle          = "google"           // Google native generateContent API
)

// ModelDef represents one upstream model with its quota type tag.
type ModelDef struct {
	ID                  string            `yaml:"id" json:"id"`
	QuotaType           string            `yaml:"quotaType,omitempty" json:"quotaType,omitempty"`
	Alias               string            `yaml:"alias,omitempty" json:"alias,omitempty"`
	Note                string            `yaml:"note,omitempty" json:"note,omitempty"`
	Kind                string            `yaml:"kind,omitempty" json:"kind,omitempty"`                               // "text" (default/empty) | "image"
	ImgProtocol         string            `yaml:"imgProtocol,omitempty" json:"imgProtocol,omitempty"`                 // "gpt" | "xai" | "modelscope" | "sensenova" (only when kind=image)
	TextProtocol        string            `yaml:"textProtocol,omitempty" json:"textProtocol,omitempty"`               // "auto" / "" | "openai-compat" | "openai-responses" | "anthropic" | "google"
	ChatResponsesCompat bool              `yaml:"chatResponsesCompat,omitempty" json:"chatResponsesCompat,omitempty"` // when true, route /v1/chat/completions via /v1/responses for this model
	ImgSizes            []string          `yaml:"imgSizes,omitempty" json:"imgSizes,omitempty"`                       // custom size option list (e.g. "1024x1024") for Playground image mode; empty = built-in defaults
	NIMOver             *ModelNIMOverride `yaml:"nim,omitempty" json:"nim,omitempty"`
	// Protocols records the set of protocols this model was probed to support
	// (legal values: ProtocolOpenAICompat, ProtocolOpenAIResponses,
	// ProtocolAnthropic, ProtocolOpenAIEmbedding, ProtocolGoogle). An empty/nil slice means "not yet probed" OR "probed
	// and found to support no known protocol". Absent in older config files
	// (backward compatible: defaults to nil).
	Protocols []string `yaml:"protocols,omitempty" json:"protocols,omitempty"`
	// Capabilities 是该模型的原子能力标签集合，与协议维度（TextProtocol /
	// ImgProtocol / Protocols）正交解耦。合法值：text、vision、video、audio、
	// image-generate、image-edit、embedding、reasoning、tools。空表示未显式
	// 声明——Harness 只读接口会按 Kind/Note/Protocols 做推断展示
	// （capabilitySource="inferred"），绝不写回原配置。
	Capabilities []string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
}

// ModelNIMOverride enables per-model NIM-style rate limiting (per-key request
// counting and min-interval throttling). When nil or disabled, the model uses
// standard rotation. When enabled, the model gets the same throttling as a NIM
// provider, with its own per-key rotation count and min-interval values.
type ModelNIMOverride struct {
	Enabled            bool `yaml:"enabled" json:"enabled"`
	RequestCountPerKey int  `yaml:"request_count_per_key,omitempty" json:"request_count_per_key,omitempty"`
	MinIntervalMs      int  `yaml:"min_interval_ms,omitempty" json:"min_interval_ms,omitempty"`
}

// UnmarshalYAML supports both scalar strings and mapping nodes for backward compatibility.
func (m *ModelDef) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		m.ID = value.Value
		m.QuotaType = ""
		return nil
	}
	type modelDefAlias ModelDef
	var alias modelDefAlias
	if err := value.Decode(&alias); err != nil {
		return err
	}
	*m = ModelDef(alias)
	return nil
}

// UnmarshalJSON supports both JSON strings and objects for backward compatibility.
func (m *ModelDef) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		m.ID = s
		m.QuotaType = ""
		return nil
	}
	type modelDefAlias ModelDef
	var alias modelDefAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*m = ModelDef(alias)
	return nil
}

const APITypeLocalEngine = "local-engine"

// Provider represents one upstream OpenAI-compatible endpoint.
type Provider struct {
	ID               string     `yaml:"id" json:"id"`
	Name             string     `yaml:"name" json:"name"`
	Prefix           string     `yaml:"prefix" json:"prefix"`
	BaseURL          string     `yaml:"baseUrl" json:"baseUrl"`
	APIType          string     `yaml:"apiType" json:"apiType"`
	AnthropicVersion string     `yaml:"anthropicVersion,omitempty" json:"anthropicVersion,omitempty"`
	AnthropicBeta    string     `yaml:"anthropicBeta,omitempty" json:"anthropicBeta,omitempty"`
	IsActive         bool       `yaml:"isActive" json:"isActive"`
	Keys             []Key      `yaml:"keys" json:"keys"`
	Models           []ModelDef `yaml:"models,omitempty" json:"models,omitempty"`
	RotationStrategy string     `yaml:"rotationStrategy,omitempty" json:"rotationStrategy,omitempty"`
	StickyLimit      int        `yaml:"stickyLimit,omitempty" json:"stickyLimit,omitempty"`
	InjectStreamOpts bool       `yaml:"injectStreamOptions,omitempty" json:"injectStreamOptions,omitempty"`
	// NormalizeStreamChunks fixes upstreams (e.g. ModelScope) that emit
	// usage-only SSE chunks with "choices":null, which violates the OpenAI
	// chat-completion-chunk schema (choices must be an array or error an
	// object). When true, streamResponse rewrites "choices":null to
	// "choices":[] while preserving the usage field. Off by default.
	NormalizeStreamChunks bool               `yaml:"normalizeStreamChunks,omitempty" json:"normalizeStreamChunks,omitempty"`
	NIMConfig             *NIMSettings       `yaml:"nim,omitempty" json:"nim,omitempty"`
	HardLimit             *HardLimitSettings `yaml:"hardLimit,omitempty" json:"hardLimit,omitempty"`
	// MaxRetriesOverride overrides the global Rotation MaxRetries for this
	// provider (clamped 1..20). nil = use the global value.
	MaxRetriesOverride *int `yaml:"maxRetriesOverride,omitempty" json:"maxRetriesOverride"`
	// RetryIntervalOverrideSec is the uniform delay (0..60s) between retry
	// attempts, replacing the exponential BackoffSequence in the generic
	// 429/5xx retry paths. 0 = retries are sent back-to-back. Only applied
	// when MaxRetriesOverride is also set; nil keeps the exponential sequence.
	RetryIntervalOverrideSec *int `yaml:"retryIntervalOverrideSec,omitempty" json:"retryIntervalOverrideSec"`
	// CooldownOverrideSec overrides the exponential retry-exhausted cooldown
	// (pow2 capped by BackoffMaxSec) with a fixed duration (clamped >=1s).
	// nil = keep the exponential backoff.
	CooldownOverrideSec *int `yaml:"cooldownOverrideSec,omitempty" json:"cooldownOverrideSec"`
	// StreamTTFBTimeoutSec bounds the wait for a streaming upstream's response
	// headers (dial → request sent → first response bytes). A timeout is a
	// transient key failure: the key is cooled and the retry loop fails over
	// (F-02). nil = default (120s); <=0 = disabled.
	StreamTTFBTimeoutSec *int `yaml:"streamTTFBTimeoutSec,omitempty" json:"streamTTFBTimeoutSec,omitempty"`
	// StreamIdleTimeoutSec bounds the gap between chunks of an established
	// stream. A timeout aborts the stream and records an error (the 200 was
	// already committed to the client, so no failover is possible), freeing
	// the handler goroutine and the upstream connection (F-02). SSE
	// keep-alive comments/heartbeats count as activity and reset the window,
	// so long reasoning phases that still emit bytes are unaffected.
	// nil = default (300s); <=0 = disabled.
	StreamIdleTimeoutSec *int `yaml:"streamIdleTimeoutSec,omitempty" json:"streamIdleTimeoutSec,omitempty"`
	// UseProxy routes this provider's upstream requests through the global
	// upstream proxy (Config.Proxy) when enabled.
	UseProxy bool `yaml:"useProxy,omitempty" json:"useProxy,omitempty"`
	// UseCustomHeaders enables per-provider custom request headers
	// (CustomHeaders) on every outbound provider request: normal proxy
	// forwards, GET task polling, management probes, and combo speed tests.
	UseCustomHeaders bool `yaml:"useCustomHeaders,omitempty" json:"useCustomHeaders,omitempty"`
	// CustomHeaders are additional HTTP headers applied to outbound provider
	// requests when UseCustomHeaders is enabled. Each entry is one header.
	// Custom values augment generated auth/content-type headers and may
	// override same-named ones, except the hardcoded Cline X-Client-Type
	// override, which is applied last and stays authoritative.
	CustomHeaders map[string]string `yaml:"customHeaders,omitempty" json:"customHeaders,omitempty"`
	// AllowPrivateNetwork explicitly opts this provider into private/loopback
	// outbound targets (e.g. a local Ollama instance on localhost:11434).
	// Provider registration and modification are protected by management
	// authentication, so this is an explicit authenticated capability:
	// anonymous callers can never enable private-target probing. Without it,
	// management probes and model fetches reject private targets via the
	// outbound SSRF policy.
	AllowPrivateNetwork bool `yaml:"allowPrivateNetwork,omitempty" json:"allowPrivateNetwork,omitempty"`
	// runtimeAllowPrivateNetwork is an app-only overlay for a managed local
	// engine. It is deliberately unexported so YAML/JSON persistence cannot
	// accidentally turn a runtime loopback permission into a saved capability.
	runtimeAllowPrivateNetwork bool
}

// IsLocalEngine reports whether this provider is backed by the local engine manager.
func (p Provider) IsLocalEngine() bool { return p.APIType == APITypeLocalEngine }

// PrivateNetworkAllowed reports the effective management-probe policy. The
// persistent explicit opt-in and the non-persisted local-engine overlay are
// ORed; callers must not persist the overlay as AllowPrivateNetwork.
func (p Provider) PrivateNetworkAllowed() bool {
	return p.AllowPrivateNetwork || p.runtimeAllowPrivateNetwork
}

// SetRuntimeAllowPrivateNetwork sets only the process-local overlay. It does
// not alter the user-configured AllowPrivateNetwork field.
func (p *Provider) SetRuntimeAllowPrivateNetwork(allowed bool) {
	p.runtimeAllowPrivateNetwork = allowed
}

// IsNIM reports whether this provider should use the NIM-specific key rotation
// and throttling path. It returns true when APIType == "nim" OR when the
// BaseURL contains "nvidia" (auto-detection fallback so a misconfigured
// apiType never silently bypasses NIM throttling).
func (p Provider) IsNIM() bool {
	if p.APIType == "nim" {
		return true
	}
	return strings.Contains(strings.ToLower(p.BaseURL), "nvidia")
}

// IsGeminiOpenAICompat reports whether this provider is the Google Gemini
// OpenAI-compatible endpoint, which requires thought_signature handling for
// tool calls. It matches when the BaseURL contains
// "generativelanguage.googleapis.com" AND the path contains "/openai".
func (p Provider) IsGeminiOpenAICompat() bool {
	u := strings.ToLower(p.BaseURL)
	return strings.Contains(u, "generativelanguage.googleapis.com") &&
		strings.Contains(u, "/openai")
}

// IsCline reports whether this provider targets api.cline.bot, which gates
// cline-free/* models behind an x-client-type product-surface header (see
// upstream.go applyClineHeaders). Matches by BaseURL substring, consistent
// with IsNIM/IsGeminiOpenAICompat auto-detection.
func (p Provider) IsCline() bool {
	return strings.Contains(strings.ToLower(p.BaseURL), "api.cline.bot")
}

// IsAnthropic reports whether this provider speaks the Anthropic Messages API
// (used to switch auth header, upstream URL construction and entry-format filtering).
//
// Deprecated: 历史遗留方法，当前代理与 Combo 路由已不再按 provider.APIType 过滤或切换认证头；
// 保留以维持既有调用兼容。
func (p Provider) IsAnthropic() bool {
	return p.APIType == "anthropic"
}

// NIMSettings holds NVIDIA NIM-specific key rotation and throttling config.
// Effective when Provider.IsNIM() is true (apiType == "nim" or BaseURL contains "nvidia").
type NIMSettings struct {
	RequestCountPerKey int   `yaml:"request_count_per_key" json:"request_count_per_key"`
	MinIntervalMs      int   `yaml:"min_interval_ms" json:"min_interval_ms"`
	CooldownLadderMin  []int `yaml:"cooldown_ladder" json:"cooldown_ladder"`
	// Deprecated: 历史遗留字段，当前 NIM 并发由轮转与 min_interval 控制而未读取该字段；
	// 为保持 config.yaml 的 KnownFields(true) 解码兼容性保留。
	MaxConcurrent int `yaml:"max_concurrent" json:"max_concurrent"`
}

// HardLimitSettings enables provider-level outbound rate limiting over a
// sliding one-minute window. RPM caps upstream send count per window; TPM caps
// estimated+actual tokens per window. Each axis toggles independently; when
// both are active the longer computed wait wins.
type HardLimitSettings struct {
	RPMEnabled bool `yaml:"rpmEnabled" json:"rpmEnabled"`
	RPM        int  `yaml:"rpm,omitempty" json:"rpm,omitempty"`
	TPMEnabled bool `yaml:"tpmEnabled" json:"tpmEnabled"`
	TPM        int  `yaml:"tpm,omitempty" json:"tpm,omitempty"`
}

// Combo represents a model combination with a routing strategy.
type Combo struct {
	ID             string   `yaml:"id" json:"id"`
	Name           string   `yaml:"name" json:"name"`
	Strategy       string   `yaml:"strategy" json:"strategy"`
	Models         []string `yaml:"models" json:"models"`
	Disabled       bool     `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	DisabledModels []string `yaml:"disabledModels,omitempty" json:"disabledModels,omitempty"`
}

// QuickSlot represents a quick model switch slot with an ordered position.
type QuickSlot struct {
	ID             string   `yaml:"id" json:"id"`
	Name           string   `yaml:"name" json:"name"`
	Models         []string `yaml:"models" json:"models"`
	Disabled       bool     `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	DisabledModels []string `yaml:"disabledModels,omitempty" json:"disabledModels,omitempty"`
	Order          int      `yaml:"order" json:"order"`
	SelectedIndex  int      `yaml:"selectedIndex" json:"selectedIndex"`
}

// QuickSlotPresetSlot captures the model configuration of a single QuickSlot
// within a preset snapshot.
type QuickSlotPresetSlot struct {
	QsID          string   `yaml:"qsId" json:"qsId"`
	Models        []string `yaml:"models" json:"models"`
	SelectedIndex int      `yaml:"selectedIndex" json:"selectedIndex"`
}

// QuickSlotPreset is a named snapshot of all QuickSlot model configurations.
// Users can save and restore preset configurations to quickly switch between
// different model setups across all quick slots.
type QuickSlotPreset struct {
	Name  string                `yaml:"name" json:"name"`
	Slots []QuickSlotPresetSlot `yaml:"slots" json:"slots"`
}

// SecurityConfig controls password protection for the admin UI.
type SecurityConfig struct {
	PasswordEnabled   bool   `yaml:"passwordEnabled" json:"passwordEnabled"`
	PasswordEncrypted string `yaml:"passwordEncrypted,omitempty" json:"passwordEncrypted,omitempty"`
	EncryptionKey     string `yaml:"encryptionKey,omitempty" json:"encryptionKey,omitempty"`
}

// ServerConfig controls HTTP server and upstream proxy client timeouts.
// All values are in seconds. A zero value falls back to the default.
//
//   - ReadTimeoutSec: max duration for reading the entire request (incl. body).
//   - WriteTimeoutSec: max duration for writing the response. For non-streaming
//     requests this bounds the full upstream call; for streaming (SSE) responses
//     the write deadline is exempted (see proxy streamResponse) so long streams
//     are never force-terminated here.
//   - IdleTimeoutSec: max idle keep-alive time for a connection.
//   - UpstreamTimeoutSec: max duration for a single non-streaming upstream call.
//     Streaming upstream calls are intentionally unbounded (controlled by the
//     downstream request context instead).
type ServerConfig struct {
	ReadTimeoutSec     int `yaml:"readTimeoutSec" json:"readTimeoutSec"`
	WriteTimeoutSec    int `yaml:"writeTimeoutSec" json:"writeTimeoutSec"`
	IdleTimeoutSec     int `yaml:"idleTimeoutSec" json:"idleTimeoutSec"`
	UpstreamTimeoutSec int `yaml:"upstreamTimeoutSec" json:"upstreamTimeoutSec"`
}

// ProxyConfig is the global upstream HTTP proxy used only by providers that
// opt in via Provider.UseProxy.
type ProxyConfig struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Host    string `yaml:"host" json:"host"`
	Port    string `yaml:"port" json:"port"`
}

// DownloadConfig controls the video download feature.
type DownloadConfig struct {
	Enabled             bool   `yaml:"enabled" json:"enabled"`
	DefaultDir          string `yaml:"defaultDir,omitempty" json:"defaultDir,omitempty"`
	YtDlpPath           string `yaml:"ytDlpPath,omitempty" json:"ytDlpPath,omitempty"`
	FfmpegPath          string `yaml:"ffmpegPath,omitempty" json:"ffmpegPath,omitempty"`
	ConcurrentFragments int    `yaml:"concurrentFragments,omitempty" json:"concurrentFragments,omitempty"`
	MaxConcurrent       int    `yaml:"maxConcurrent,omitempty" json:"maxConcurrent,omitempty"`
	UseProxy            bool   `yaml:"useProxy,omitempty" json:"useProxy,omitempty"`
	BrowserCookies      string `yaml:"browserCookies,omitempty" json:"browserCookies,omitempty"`
	CookiesPath         string `yaml:"cookiesPath,omitempty" json:"cookiesPath,omitempty"`
}

// ShortcutBinding describes a keyboard shortcut binding usable by the
// frontend. CtrlOrCmd matches Ctrl on non-macOS platforms and Cmd on macOS.
// Only action IDs that the user has explicitly overridden are stored in
// Config.Shortcuts; bindings that equal the system preset are not persisted.
type ShortcutBinding struct {
	Key       string `yaml:"key" json:"key"`
	CtrlOrCmd bool   `yaml:"ctrlOrCmd,omitempty" json:"ctrlOrCmd,omitempty"`
	Alt       bool   `yaml:"alt,omitempty" json:"alt,omitempty"`
	Shift     bool   `yaml:"shift,omitempty" json:"shift,omitempty"`
}

// ShortcutsConfig maps action IDs (e.g. "global.goto-usage") to their
// user-overridden bindings. An empty (non-nil) map means "no overrides";
// a nil map is normalized to an empty map at load time so the JSON API
// returns {} rather than null.
type ShortcutsConfig map[string]ShortcutBinding

// ReviewPreset 是用户保存的审核预设，包含提示词与判定目标名称。
// 通过 /api/review-presets CRUD 端点持久化到 config.yaml。
type ReviewPreset struct {
	ID           string `yaml:"id" json:"id"`
	Name         string `yaml:"name" json:"name"`
	SystemPrompt string `yaml:"systemPrompt" json:"systemPrompt"`
	UserPrompt   string `yaml:"userPrompt,omitempty" json:"userPrompt,omitempty"`
}

// TextReviewNode 是文本审核处理池中的一个节点 = 一个 provider 的一个 model + 并发配置。
type TextReviewNode struct {
	ID          string `yaml:"id" json:"id"`
	ProviderID  string `yaml:"providerId" json:"providerId"`
	ModelID     string `yaml:"modelId" json:"modelId"`
	Concurrency int    `yaml:"concurrency" json:"concurrency"`
	Enabled     bool   `yaml:"enabled" json:"enabled"`
	// IntervalSec is the minimum number of seconds between two dispatches on
	// this node (node-level request rate limiting). 0 = no limit.
	IntervalSec int `yaml:"intervalSec,omitempty" json:"intervalSec,omitempty"`
	// Reasoning controls whether thinking/reasoning mode is enabled for this node.
	// When true, the cleanup request includes reasoning_effort and enable_thinking
	// to activate the model's reasoning capability. When false (default), no
	// reasoning parameters are sent — suitable for models that work without thinking.
	Reasoning bool `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
}

// SplitPattern 章节检测正则（持久化形，regex 为字符串）。
type SplitPattern struct {
	Key     string `yaml:"key" json:"key"`
	Label   string `yaml:"label" json:"label"`
	Regex   string `yaml:"regex" json:"regex"`
	Flags   string `yaml:"flags,omitempty" json:"flags,omitempty"`
	Builtin bool   `yaml:"builtin,omitempty" json:"builtin,omitempty"`
}

// TextReviewConfig 持有文本审核功能的节点池、章节切分模式与默认清理 prompt 预设引用。
type TextReviewConfig struct {
	Nodes                 []TextReviewNode `yaml:"nodes,omitempty" json:"nodes,omitempty"`
	SplitPatterns         []SplitPattern   `yaml:"splitPatterns,omitempty" json:"splitPatterns,omitempty"`
	DefaultPromptPresetID string           `yaml:"defaultPromptPresetId,omitempty" json:"defaultPromptPresetId,omitempty"`
	Prompt                string           `yaml:"prompt,omitempty" json:"prompt,omitempty"`
}

// AnySearchConfig stores the configuration for the AnySearch web search feature.
type AnySearchConfig struct {
	APIKey     string `yaml:"apiKey,omitempty" json:"apiKey,omitempty"`
	MaxResults int    `yaml:"maxResults,omitempty" json:"maxResults,omitempty"`
}

// ThemeConfig stores user theme preferences persisted across sessions.
// Each mode (dark/light) remembers its selected variant independently.
// Style controls the shape/motion dimension (default, sharp, soft, compact).
type ThemeConfig struct {
	DarkVariant  string `yaml:"darkVariant,omitempty" json:"darkVariant,omitempty"`   // default: "default"
	LightVariant string `yaml:"lightVariant,omitempty" json:"lightVariant,omitempty"` // default: "default"
	Style        string `yaml:"style,omitempty" json:"style,omitempty"`               // default: "default"
}

// TraceConfig controls per-request tracing (two-tier JSONL logging).
// Enabled defaults to false. Retention and disk caps are enforced by
// the background sweep goroutine in proxy.Handler.
type TraceConfig struct {
	Enabled    bool `yaml:"enabled" json:"enabled"`
	RetainDays int  `yaml:"retainDays" json:"retainDays"`
	MaxDiskMB  int  `yaml:"maxDiskMB" json:"maxDiskMB"`
	// RedactSensitive controls whether sensitive credentials (API keys,
	// Cookie/Set-Cookie, CSRF tokens) are masked in local diagnostic surfaces
	// (memory rings, EntryTracker, /api/monitor/entry/{id}, disk traces, and
	// Log Reader). Nil / omitted defaults to true (strict redaction).
	// Disabling it is strictly for local debugging and is invisible to and
	// unmodifiable by the Harness API (Harness outputs always redact).
	RedactSensitive *bool `yaml:"redactSensitive,omitempty" json:"redactSensitive,omitempty"`
	// LogDir overrides the default trace log directory ({configDir}/traces
	// when empty). A relative path is resolved against the config directory;
	// an absolute path is used verbatim. Changing it at runtime via the
	// settings API re-points the trace writer and reader immediately.
	LogDir string `yaml:"logDir,omitempty" json:"logDir,omitempty"`
}

// ShouldRedactSensitive reports whether local sensitive-credential redaction is
// enabled (defaults to true when unset).
func (t TraceConfig) ShouldRedactSensitive() bool {
	return t.RedactSensitive == nil || *t.RedactSensitive
}

// HarnessConfig 控制 AI 友好可用性管理端口（MCP Streamable HTTP +
// Harness REST API，internal/harness）。
//
//   - Port=0（默认）：复用主服务端口（跟随 server.port 热切换）；
//     Port>0：额外启动一个仅挂载 /mcp 与 /api/harness/* 的次级
//     127.0.0.1 轻量 http.Server。
//   - Token：静态访问令牌，纳入 encryptKeysCopy 静态加密（enc: 前缀）。
//     为空且 passwordEnabled 时 Harness fail-closed（401
//     AUTH_TOKEN_REQUIRED）；两者皆空时本机零配置直连。
//   - ReadOnly：全局只读守卫——一切写操作（Provider/Key/Model/设置）
//     返回 403 READ_ONLY_MODE。
type HarnessConfig struct {
	Port             int    `yaml:"port" json:"port"`
	Token            string `yaml:"token,omitempty" json:"token,omitempty"`
	ReadOnly         bool   `yaml:"readOnly,omitempty" json:"readOnly,omitempty"`
	MaxInvokeBodyMB  int    `yaml:"maxInvokeBodyMB,omitempty" json:"maxInvokeBodyMB,omitempty"`
	MaxConcurrency   int    `yaml:"maxConcurrency,omitempty" json:"maxConcurrency,omitempty"`
	StreamTimeoutSec int    `yaml:"streamTimeoutSec,omitempty" json:"streamTimeoutSec,omitempty"`
}

// ArchiveConfig controls the shared archive capability (ZIP/7z/RAR) used by
// Gallery, GIF export and pack endpoints. All fields are optional: an empty
// tool path falls back to the SEVENZIP_PATH / RAR_PATH environment variables
// and then to PATH lookup at runtime. Paths are resolved lazily — a missing
// tool never blocks startup, it only disables the corresponding capability.
// TempDir overrides the default private workspace ({configDir}/archives when
// empty); a relative path is resolved against the config directory.
type ArchiveConfig struct {
	SevenZipPath string `yaml:"sevenZipPath,omitempty" json:"sevenZipPath,omitempty"`
	RarPath      string `yaml:"rarPath,omitempty" json:"rarPath,omitempty"`
	TempDir      string `yaml:"tempDir,omitempty" json:"tempDir,omitempty"`
}

// AssistantAdvancedConfig configures the opt-in Advanced Mode local
// automation tools (local_read, local_edit, local_write, local_shell).
// Local-only: cannot be modified via Harness API.
type AssistantAdvancedConfig struct {
	// Enabled is the global master switch (default false).
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// WorkspaceRoot restricts local tools to a sandbox root directory; empty
	// falls back to {configDir}/workspace (physically separated from config.yaml).
	WorkspaceRoot string `yaml:"workspaceRoot,omitempty" json:"workspaceRoot,omitempty"`
	// AllowOutsideWorkspace permits paths outside WorkspaceRoot (still subject
	// to hard-blocked sensitive path rules), default false.
	AllowOutsideWorkspace bool `yaml:"allowOutsideWorkspace,omitempty" json:"allowOutsideWorkspace,omitempty"`
	// Shell selects the preferred shell family: "auto" (default) | "powershell" | "bash".
	Shell string `yaml:"shell,omitempty" json:"shell,omitempty"`
	// DefaultTimeoutSec sets default per-command timeout in seconds (default 120, 5..600).
	DefaultTimeoutSec int `yaml:"defaultTimeoutSec,omitempty" json:"defaultTimeoutSec,omitempty"`
	// MaxTimeoutSec caps requested per-command timeout in seconds (default 600, DefaultTimeoutSec..600).
	MaxTimeoutSec int `yaml:"maxTimeoutSec,omitempty" json:"maxTimeoutSec,omitempty"`
	// StallTimeoutSec kills commands that emit no stdout/stderr for N seconds (default 90, 10..300).
	StallTimeoutSec int `yaml:"stallTimeoutSec,omitempty" json:"stallTimeoutSec,omitempty"`
	// AutoApproveReadOnlyShell allows strict read-only shell whitelist commands
	// without confirmation under tiered policy (nil defaults to true).
	AutoApproveReadOnlyShell *bool `yaml:"autoApproveReadOnlyShell,omitempty" json:"autoApproveReadOnlyShell,omitempty"`
	// RequireConfirmOnDestructive requires confirmation for RiskDestructive
	// commands even under auto policy (nil defaults to true).
	RequireConfirmOnDestructive *bool `yaml:"requireConfirmOnDestructive,omitempty" json:"requireConfirmOnDestructive,omitempty"`
}

// AssistantConfig configures the intelligent assistant foundation used by
// the Desktop Pet chat modal and Harness agent engine.
// Legacy desktop-pet sprite fields (model/enabled/debug/spritesheetPath/
// spritesheetFps/actions/presets) were removed and are auto-migrated by
// persistence.go::deprecatedFieldPaths.
type AssistantConfig struct {
	// ExposureStrategy selects the default tool-exposure strategy:
	// "hybrid" (default) | "full" | "progressive".
	ExposureStrategy string `yaml:"exposureStrategy,omitempty" json:"exposureStrategy,omitempty"`
	// ApprovalPolicy selects the default tool approval policy:
	// "tiered" (default) | "auto" | "read-only".
	ApprovalPolicy string `yaml:"approvalPolicy,omitempty" json:"approvalPolicy,omitempty"`
	// MaxSteps caps agent tool-calling iterations per run (default 16).
	MaxSteps int `yaml:"maxSteps,omitempty" json:"maxSteps,omitempty"`
	// AdvancedMode configures opt-in local filesystem & shell automation tools.
	AdvancedMode AssistantAdvancedConfig `yaml:"advancedMode,omitempty" json:"advancedMode,omitempty"`
}

// Pet size bounds, stage modes, social defaults, and instance limits.
const (
	PetSizeMin               = 60
	PetSizeMax               = 360
	PetSizeDefault           = 180
	DefaultBuiltinID         = "builtin-neko-ojousama"
	PetStageModeGround       = "ground" // 默认：底部地平线巡逻防遮挡
	PetStageModeFree2D       = "free2d" // 全视口 2D 自由漫游
	DefaultPetInstanceID     = "default"
	DefaultSocialCooldownSec = 120
	DefaultSocialMaxTurns    = 3
	DefaultMemoryCompactAt   = 12
	MaxPetInstances          = 12
	MaxPetInstanceNameRunes  = 24
)

// PetTraits stores normalized personality weights in [0, 1].
type PetTraits struct {
	Liveliness  float64 `yaml:"liveliness,omitempty" json:"liveliness"`   // 0..1，默认 0.6
	Aggression  float64 `yaml:"aggression,omitempty" json:"aggression"`   // 0..1，默认 0.4
	Sociability float64 `yaml:"sociability,omitempty" json:"sociability"` // 0..1，默认 0.7
	Caution     float64 `yaml:"caution,omitempty" json:"caution"`         // 0..1，默认 0.5
}

// PetPosition stores an instance's logical in-window position.
type PetPosition struct {
	X float64 `yaml:"x" json:"x"`
	Y float64 `yaml:"y" json:"y"`
}

// PetInstanceConfig configures one active or disabled pet instance on the in-window stage.
type PetInstanceConfig struct {
	ID               string       `yaml:"id" json:"id"`                                   // UUID 或 "default"
	PetID            string       `yaml:"petId" json:"petId"`                             // 指向 builtin 或 customPets[].id
	Name             string       `yaml:"name,omitempty" json:"name,omitempty"`           // 昵称（<= 24 rune）
	Enabled          *bool        `yaml:"enabled,omitempty" json:"enabled"`               // 默认 true
	IsPrimary        bool         `yaml:"isPrimary,omitempty" json:"isPrimary,omitempty"` // 主实例标记
	Size             int          `yaml:"size,omitempty" json:"size"`                     // [60, 360]，默认 180
	Model            string       `yaml:"model,omitempty" json:"model,omitempty"`         // 独立对话与社交模型
	PersonaPrompt    string       `yaml:"personaPrompt,omitempty" json:"personaPrompt,omitempty"`
	Traits           *PetTraits   `yaml:"traits,omitempty" json:"traits,omitempty"`
	WebSearchEnabled bool         `yaml:"webSearchEnabled,omitempty" json:"webSearchEnabled"`
	HarnessEnabled   *bool        `yaml:"harnessEnabled,omitempty" json:"harnessEnabled"`             // 主实例默认 true，新建副实例默认 false
	CombatArchetype  string       `yaml:"combatArchetype,omitempty" json:"combatArchetype,omitempty"` // ""|"shoto"|"rushdown"|"heavy"
	Position         *PetPosition `yaml:"position,omitempty" json:"position,omitempty"`
}

// IsEnabled reports whether this pet instance is enabled (defaults to true when unset).
func (i PetInstanceConfig) IsEnabled() bool {
	return i.Enabled == nil || *i.Enabled
}

// IsHarnessEnabled reports whether this pet instance may access Harness tools.
func (i PetInstanceConfig) IsHarnessEnabled() bool {
	if i.HarnessEnabled == nil {
		return i.IsPrimary
	}
	return *i.HarnessEnabled
}

// PetSocialConfig controls throttled multi-pet autonomous social loops.
type PetSocialConfig struct {
	AutonomousEnabled bool `yaml:"autonomousEnabled,omitempty" json:"autonomousEnabled"` // 默认 false（严格防烧 Token）
	CooldownSec       int  `yaml:"cooldownSec,omitempty" json:"cooldownSec"`             // [30, 3600]，默认 120
	MaxTurns          int  `yaml:"maxTurns,omitempty" json:"maxTurns"`                   // [2, 6]，默认 3
	MemoryCompactAt   int  `yaml:"memoryCompactAt,omitempty" json:"memoryCompactAt"`     // [6, 32]，默认 12
}

// SpriteAnimation describes one animation strip in a .codex-pet spritesheet:
// Row is the 0-based y-index, Col is the optional 0-based starting column
// (defaults to 0), and Frames is the number of consecutive cells played
// left-to-right. Extended optional fields (Sheet, FPS, Loop, Next, Label, Tags)
// enable multi-sheet bundles and dynamic scenario-driven actions while keeping
// standard single-sheet Codex manifests 100% compatible.
type SpriteAnimation struct {
	Sheet            string    `yaml:"sheet,omitempty" json:"sheet,omitempty"`
	Row              int       `yaml:"row" json:"row"`
	Col              int       `yaml:"col,omitempty" json:"col,omitempty"`
	Frames           int       `yaml:"frames" json:"frames"`
	FPS              float64   `yaml:"fps,omitempty" json:"fps,omitempty"`
	FrameDurationsMs []float64 `yaml:"frameDurationsMs,omitempty" json:"frameDurationsMs,omitempty"`
	Loop             *bool     `yaml:"loop,omitempty" json:"loop,omitempty"`
	Next             string    `yaml:"next,omitempty" json:"next,omitempty"`
	Label            string    `yaml:"label,omitempty" json:"label,omitempty"`
	Tags             []string  `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// CustomPetSheet stores validated layout metadata for one named sprite sheet
// inside a multi-sheet .codex-pet bundle.
type CustomPetSheet struct {
	FileName    string  `yaml:"fileName" json:"fileName"`
	MimeType    string  `yaml:"mimeType,omitempty" json:"mimeType,omitempty"`
	FrameWidth  int     `yaml:"frameWidth" json:"frameWidth"`
	FrameHeight int     `yaml:"frameHeight" json:"frameHeight"`
	Columns     int     `yaml:"columns" json:"columns"`
	Rows        int     `yaml:"rows" json:"rows"`
	SheetWidth  int     `yaml:"sheetWidth" json:"sheetWidth"`
	SheetHeight int     `yaml:"sheetHeight" json:"sheetHeight"`
	FPS         float64 `yaml:"fps,omitempty" json:"fps,omitempty"`
}

// CustomPetSprite stores validated spritesheet layout metadata extracted from
// a .codex-pet manifest at import time so renderers need not probe images.
type CustomPetSprite struct {
	FrameWidth       int                        `yaml:"frameWidth" json:"frameWidth"`
	FrameHeight      int                        `yaml:"frameHeight" json:"frameHeight"`
	Columns          int                        `yaml:"columns" json:"columns"`
	Rows             int                        `yaml:"rows" json:"rows"`
	SheetWidth       int                        `yaml:"sheetWidth" json:"sheetWidth"`
	SheetHeight      int                        `yaml:"sheetHeight" json:"sheetHeight"`
	FPS              float64                    `yaml:"fps" json:"fps"`
	DefaultAnimation string                     `yaml:"defaultAnimation,omitempty" json:"defaultAnimation,omitempty"`
	DefaultSheet     string                     `yaml:"defaultSheet,omitempty" json:"defaultSheet,omitempty"`
	Sheets           map[string]CustomPetSheet  `yaml:"sheets,omitempty" json:"sheets,omitempty"`
	Animations       map[string]SpriteAnimation `yaml:"animations,omitempty" json:"animations,omitempty"`
	Triggers         map[string][]string        `yaml:"triggers,omitempty" json:"triggers,omitempty"`
}

// CustomPet stores metadata for an imported custom pet (single image or
// expanded .codex-pet bundle). Files live under {configDir}/pets/custom/.
type CustomPet struct {
	ID        string           `yaml:"id" json:"id"`
	Label     string           `yaml:"label" json:"label"`
	FileName  string           `yaml:"fileName" json:"fileName"`
	MimeType  string           `yaml:"mimeType" json:"mimeType"`
	Kind      string           `yaml:"kind,omitempty" json:"kind,omitempty"` // "image" | "bundle"
	Sprite    *CustomPetSprite `yaml:"sprite,omitempty" json:"sprite,omitempty"`
	SpriteFPS float64          `yaml:"spriteFps,omitempty" json:"spriteFps,omitempty"`
}

// PetConfig configures the in-window multi-pet ecosystem and visual companion.
// Top-level PetID/Model/Size mirror the primary instance for backward compatibility.
type PetConfig struct {
	Enabled   bool                `yaml:"enabled,omitempty" json:"enabled"`
	Visible   *bool               `yaml:"visible,omitempty" json:"visible"`
	StageMode string              `yaml:"stageMode,omitempty" json:"stageMode"` // "ground" | "free2d"
	Social    PetSocialConfig     `yaml:"social,omitempty" json:"social"`
	Instances []PetInstanceConfig `yaml:"instances,omitempty" json:"instances"`
	// 向后兼容镜像字段：始终与主实例同步，保护旧单 Pet 消费者与 Harness L1_LOW pet.model 契约
	PetID      string      `yaml:"petId,omitempty" json:"petId"`
	Model      string      `yaml:"model,omitempty" json:"model"`
	Size       int         `yaml:"size,omitempty" json:"size"`
	CustomPets []CustomPet `yaml:"customPets,omitempty" json:"customPets,omitempty"`
}

// IsVisible reports whether the pet is temporarily visible (defaults to true when unset).
func (p PetConfig) IsVisible() bool {
	return p.Visible == nil || *p.Visible
}

// GalleryExcludeScope values control how many images of a pack are checked
// against the exclude-hash store when opening a pack.
const (
	GalleryExcludeScopeAll     = "all"
	GalleryExcludeScopeHead    = "head"
	GalleryExcludeScopeTail    = "tail"
	DefaultGalleryExcludeCount = 10
)

// GalleryExcludeConfig configures the Gallery hash-based image exclusion filter.
type GalleryExcludeConfig struct {
	Enabled bool   `yaml:"enabled" json:"enabled"`
	Scope   string `yaml:"scope,omitempty" json:"scope,omitempty"` // "all" | "head" | "tail"
	Count   int    `yaml:"count,omitempty" json:"count,omitempty"` // N for head/tail (default 10)
}

// Config is the top-level configuration structure.
type Config struct {
	Port               int                  `yaml:"port" json:"port"`
	ConsoleLogMaxLines int                  `yaml:"consoleLogMaxLines" json:"consoleLogMaxLines"`
	UsageRingSize      int                  `yaml:"usageRingSize" json:"usageRingSize"`
	Rotation           RotationConfig       `yaml:"rotation" json:"rotation"`
	EnablePlayground   bool                 `yaml:"enablePlayground" json:"enablePlayground"`
	QuickSlotOnly      bool                 `yaml:"quickSlotOnly" json:"quickSlotOnly"`
	Providers          []Provider           `yaml:"providers" json:"providers"`
	Combos             []Combo              `yaml:"combos" json:"combos"`
	QuickSlots         []QuickSlot          `yaml:"quickSlots" json:"quickSlots"`
	QuickSlotPresets   []QuickSlotPreset    `yaml:"quickSlotPresets,omitempty" json:"quickSlotPresets,omitempty"`
	Security           SecurityConfig       `yaml:"security" json:"security"`
	Proxy              ProxyConfig          `yaml:"proxy" json:"proxy"`
	Server             ServerConfig         `yaml:"server" json:"server"`
	Download           DownloadConfig       `yaml:"download" json:"download"`
	Shortcuts          ShortcutsConfig      `yaml:"shortcuts,omitempty" json:"shortcuts,omitempty"`
	ReviewPresets      []ReviewPreset       `yaml:"reviewPresets,omitempty" json:"reviewPresets,omitempty"`
	AnySearch          AnySearchConfig      `yaml:"anySearch,omitempty" json:"anySearch,omitempty"`
	Trace              TraceConfig          `yaml:"trace" json:"trace"`
	Harness            HarnessConfig        `yaml:"harness,omitempty" json:"harness,omitempty"`
	LocalEngines       LocalEnginesConfig   `yaml:"localEngines,omitempty" json:"localEngines,omitempty"`
	ImageSaveDir       string               `yaml:"imageSaveDir,omitempty" json:"imageSaveDir,omitempty"`
	DocDir             string               `yaml:"docDir,omitempty" json:"docDir,omitempty"`
	GamesDir           string               `yaml:"gamesDir,omitempty" json:"gamesDir,omitempty"`
	Theme              ThemeConfig          `yaml:"theme,omitempty" json:"theme,omitempty"`
	TextReview         TextReviewConfig     `yaml:"textReview,omitempty" json:"textReview,omitempty"`
	Archive            ArchiveConfig        `yaml:"archive,omitempty" json:"archive,omitempty"`
	Assistant          AssistantConfig      `yaml:"assistant,omitempty" json:"assistant,omitempty"`
	Pet                PetConfig            `yaml:"pet,omitempty" json:"pet,omitempty"`
	GalleryExclude     GalleryExcludeConfig `yaml:"galleryExclude,omitempty" json:"galleryExclude,omitempty"`
	// MusicDir is the default directory for downloaded music and playlists.
	// Empty means {configDir}/Musics. Relative paths are resolved against
	// configDir; absolute paths are used verbatim. Managed via
	// Settings → Path Settings → Default Music Dir.
	MusicDir string `yaml:"musicDir,omitempty" json:"musicDir,omitempty"`
	// StoryDir is the default directory for story projects, assets and database.
	// Empty means {configDir}/Story. Relative paths are resolved against
	// configDir; absolute paths are used verbatim. Managed via
	// Settings → Path Settings → Default Story Path.
	StoryDir string `yaml:"storyDir,omitempty" json:"storyDir,omitempty"`
}
