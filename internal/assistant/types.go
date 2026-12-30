// Package assistant implements TinyLab's extensible intelligent assistant
// foundation built on top of the Harness capability surface.
//
// Design principles:
//   - Single reusable core decoupled from any specific UI surface (Playground
//     is the first testbench; future desktop pet / CLI / automations plug in).
//   - Pluggable extension seams: ToolProvider, ResourceProvider, ContextProvider,
//     ExposureStrategy, PolicyEngine, Hook, SessionStore, and LLMClient.
//   - Zero third-party dependencies (standard library + internal TinyLab pkgs).
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrSessionNotFound 表示请求的会话不存在。
	ErrSessionNotFound = errors.New("assistant session not found")
	// ErrLogExportUnavailable 表示未配置会话日志导出目录（例如无 configPath 的纯内存模式）。
	ErrLogExportUnavailable = errors.New("session log export directory is not configured")
	// ErrAdvancedModeDisabled 表示全局未启用 Advanced Mode。
	ErrAdvancedModeDisabled = errors.New("advanced mode is disabled in settings")
	// ErrInvalidWorkspaceDir 表示请求的 workspaceDir 非法或越界。
	ErrInvalidWorkspaceDir = errors.New("invalid workspace directory")
	// ErrInvalidApprovalNonce 表示审批请求携带的 uiConfirmNonce 缺失或不匹配。
	ErrInvalidApprovalNonce = errors.New("invalid approval confirmation nonce")
	// ErrPetInstanceMismatch 表示会话已绑定其他 Pet 实例，拒绝跨实例串写。
	ErrPetInstanceMismatch = errors.New("session belongs to a different pet instance")
	// ErrHarnessDisabledForPet 表示当前 Pet 实例未授权使用 Harness 工具与本地高级模式。
	ErrHarnessDisabledForPet = errors.New("harness tools are disabled for this pet instance")
)

// RiskLevel classifies the side-effect level of a capability for PolicyEngine.
type RiskLevel string

const (
	RiskRead        RiskLevel = "read"        // Pure read/query; never mutates state.
	RiskAction      RiskLevel = "action"      // Explicit upstream action (probe/invoke/claim); does not mutate TinyLab config.
	RiskWrite       RiskLevel = "write"       // Mutates TinyLab configuration or controls local engine lifecycle.
	RiskDestructive RiskLevel = "destructive" // Deletes resources or performs irreversible state removal.
)

// ToolSpec describes one executable capability registered in the assistant.
type ToolSpec struct {
	Name        string         `json:"name"`
	Domain      string         `json:"domain"`
	Source      string         `json:"source"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Risk        RiskLevel      `json:"risk"`
	ReadOnly    bool           `json:"readOnly"`
	CoreDirect  bool           `json:"coreDirect"`
	RESTMethod  string         `json:"restMethod,omitempty"`
	RESTPath    string         `json:"restPath,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
}

// ToolError is a structured capability execution error.
type ToolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
	Details   any    `json:"details,omitempty"`
}

// ToolResult is the canonical return value of executing any capability.
type ToolResult struct {
	OK        bool           `json:"ok"`
	Data      any            `json:"data,omitempty"`
	Error     *ToolError     `json:"error,omitempty"`
	Rejected  bool           `json:"rejected,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// ToolProvider supplies one or more executable capabilities to the Registry.
// HarnessToolProvider is the primary built-in provider; future capabilities
// (Notes, Download, Gallery, external MCP clients, custom skills, etc.) plug
// in by implementing this interface.
type ToolProvider interface {
	ID() string
	Tools(ctx context.Context) []ToolSpec
	Execute(ctx context.Context, name string, args map[string]any) ToolResult
}

// ResourceSpec describes a readable URI-addressed resource.
type ResourceSpec struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
	Source      string `json:"source"`
}

// ResourceProvider supplies URI-addressed read-only resources (mirroring MCP
// Resources).
type ResourceProvider interface {
	ID() string
	Resources(ctx context.Context) []ResourceSpec
	ReadResource(ctx context.Context, uri string) (mimeType string, content string, err error)
}

// DomainSummary groups registered tools by domain for catalog discovery and UI.
type DomainSummary struct {
	Name       string   `json:"name"`
	ToolCount  int      `json:"toolCount"`
	CoreCount  int      `json:"coreCount"`
	WriteCount int      `json:"writeCount"`
	ToolNames  []string `json:"toolNames"`
}

// CatalogSnapshot is an immutable point-in-time view of all capabilities.
type CatalogSnapshot struct {
	Domains                []DomainSummary `json:"domains"`
	Tools                  []ToolSpec      `json:"tools"`
	Resources              []ResourceSpec  `json:"resources"`
	TotalTools             int             `json:"totalTools"`
	TotalResources         int             `json:"totalResources"`
	HarnessReadOnly        bool            `json:"harnessReadOnly"`
	DefaultStrategy        string          `json:"defaultStrategy"`
	DefaultPolicy          string          `json:"defaultPolicy"`
	Strategies             []string        `json:"strategies"`
	Policies               []string        `json:"policies"`
	AdvancedModeAvailable  bool            `json:"advancedModeAvailable"`
	AdvancedModeShell      string          `json:"advancedModeShell,omitempty"`
	AdvancedWorkspaceLabel string          `json:"advancedWorkspaceLabel,omitempty"`
}

// AdvancedRunBundle holds the per-run isolated local tools, context provider,
// and policy wrapper created by an AdvancedRuntime for one Advanced Mode turn.
type AdvancedRunBundle struct {
	Provider        ToolProvider
	ContextProvider ContextProvider
	Policy          PolicyEngine
	WorkspaceLabel  string
	ExtraLLMTools   []LLMToolDef
}

// AdvancedRuntime decouples Engine from the localtools sub-package while
// providing hot-reloadable Advanced Mode capabilities.
type AdvancedRuntime interface {
	Enabled() bool
	EffectiveShell() string
	WorkspaceLabel() string
	PrepareRun(ownerID, sessionID, workspaceDir string, basePolicy PolicyEngine, harnessReadOnly bool) (AdvancedRunBundle, error)
}

// ContextBuildInput carries runtime context to ContextProvider plugins when
// assembling the system prompt for a turn.
type ContextBuildInput struct {
	Session       *Session
	Catalog       CatalogSnapshot
	Strategy      ExposureStrategy
	ActiveDomains map[string]bool
	Model         string
}

// ContextProvider injects a named section into the assistant's system prompt
// (e.g. core operational instructions, live capability catalog, future memory,
// skills/playbooks, workspace context).
type ContextProvider interface {
	ID() string
	Priority() int
	BuildContext(ctx context.Context, in ContextBuildInput) (string, error)
}

// ---------------------------------------------------------------------------
// LLM Wire Types (OpenAI Chat Completions tool-calling shape)
// ---------------------------------------------------------------------------

// LLMToolDef is an OpenAI-compatible function tool definition sent to the LLM.
type LLMToolDef struct {
	Type     string          `json:"type"` // always "function"
	Function LLMFunctionSpec `json:"function"`
}

// LLMFunctionSpec describes a callable function for OpenAI-compatible models.
type LLMFunctionSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

// LLMToolCall represents a single tool invocation requested by the model.
type LLMToolCall struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"` // "function"
	Function LLMFunctionCall `json:"function"`
}

// LLMFunctionCall holds the tool name and JSON-encoded arguments string.
type LLMFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// LLMMessage is one message in the conversation sent to / received from the LLM.
type LLMMessage struct {
	Role        string            `json:"role"` // system | user | assistant | tool
	Content     string            `json:"content"`
	Reasoning   string            `json:"reasoning,omitempty"`
	Attachments []MediaAttachment `json:"attachments,omitempty"`
	ToolCalls   []LLMToolCall     `json:"tool_calls,omitempty"`
	ToolCallID  string            `json:"tool_call_id,omitempty"`
	Name        string            `json:"name,omitempty"`
	// RawKey 仅在进程内存中关联用户显式确认后的本地密文引用视图，绝不序列化落盘。
	RawKey string `json:"-"`
}

// MarshalJSON ensures OpenAI tool-calling wire compatibility:
//   - assistant messages with tool_calls and empty content emit `"content": null`
//     (matching OpenAI/Anthropic/TRAE bridge expectations).
//   - reasoning is never echoed back into outbound chat history.
func (m LLMMessage) MarshalJSON() ([]byte, error) {
	out := map[string]any{
		"role": m.Role,
	}
	if m.Role == "assistant" && len(m.ToolCalls) > 0 && m.Content == "" {
		out["content"] = nil
	} else {
		out["content"] = m.Content
	}
	if len(m.ToolCalls) > 0 {
		out["tool_calls"] = m.ToolCalls
	}
	if m.ToolCallID != "" {
		out["tool_call_id"] = m.ToolCallID
	}
	if m.Name != "" {
		out["name"] = m.Name
	}
	return json.Marshal(out)
}

// LLMChatRequest is one model inference step in the agent loop.
type LLMChatRequest struct {
	Model    string       `json:"model"`
	Messages []LLMMessage `json:"messages"`
	Tools    []LLMToolDef `json:"tools,omitempty"`
	Stream   bool         `json:"stream"`
}

// LLMStreamDelta carries incremental model output during streaming.
type LLMStreamDelta struct {
	TextDelta     string
	ThinkingDelta string
}

// LLMChatResponse is the completed output of one LLM inference step.
type LLMChatResponse struct {
	Content      string
	Reasoning    string
	ToolCalls    []LLMToolCall
	FinishReason string
	RequestID    string
	Provider     string
	KeyName      string
}

// LLMClient abstracts model inference so the Engine can run against TinyLab's
// in-process proxy.Handler in production or deterministic fakes in tests.
type LLMClient interface {
	StreamChat(ctx context.Context, req LLMChatRequest, onDelta func(LLMStreamDelta)) (*LLMChatResponse, error)
}

// ---------------------------------------------------------------------------
// Events & Run Contracts (SSE Stream)
// ---------------------------------------------------------------------------

// EventType names one structured event emitted during an assistant run.
type EventType string

const (
	EventRunStart         EventType = "run_start"
	EventUserMessage      EventType = "user_message"
	EventStepStart        EventType = "step_start"
	EventThinkingDelta    EventType = "thinking_delta"
	EventTextDelta        EventType = "text_delta"
	EventToolCallStart    EventType = "tool_call_start"
	EventApprovalRequired EventType = "approval_required"
	EventApprovalResolved EventType = "approval_resolved"
	EventToolCallResult   EventType = "tool_call_result"
	EventDomainsUpdated   EventType = "domains_updated"
	EventRunDone          EventType = "run_done"
	EventError            EventType = "error"
)

// Event is emitted by Engine.Run to stream progress to any consumer (HTTP SSE,
// future desktop pet, CLI, etc.).
type Event struct {
	Type          EventType      `json:"type"`
	RunID         string         `json:"runId,omitempty"`
	SessionID     string         `json:"sessionId,omitempty"`
	PetInstanceID string         `json:"petInstanceId,omitempty"`
	Step          int            `json:"step,omitempty"`
	Timestamp     int64          `json:"ts"`
	Data          map[string]any `json:"data,omitempty"`
}

// RunRequest starts one user turn inside an assistant session.
type RunRequest struct {
	SessionID     string                 `json:"sessionId,omitempty"`
	PetInstanceID string                 `json:"petInstanceId,omitempty"`
	Model         string                 `json:"model"`
	Message   string                 `json:"message"`
	Images    []ImageAttachmentInput `json:"images,omitempty"`
	// DecodedImages 由 HTTP handler 预解码注入，避免二次解码并在落盘后立即释放，禁止从 JSON 读取。
	DecodedImages []DecodedImage `json:"-"`
	Strategy      string         `json:"strategy,omitempty"` // optional override: hybrid | full | progressive
	Policy        string         `json:"policy,omitempty"`   // optional override: tiered | auto | read-only
	AdvancedMode  bool           `json:"advancedMode,omitempty"`
	WorkspaceDir  string         `json:"workspaceDir,omitempty"`
	MaxSteps      int            `json:"maxSteps,omitempty"`
	// AllowPlaintextSecrets 允许将本轮用户输入中的明文密钥/凭据存入本地仅内存凭据保险库并映射为不透明引用令牌（tl_secret_ref_N），
	// 云端与本地 LLM 均仅见引用令牌、不接触明文；仅在本地非 local_* 工具的敏感凭据字段执行前就地解析注入，
	// 会话落盘、SessionLog 与 SSE 事件强制保持脱敏，默认关闭且需用户显式确认。
	AllowPlaintextSecrets bool `json:"allowPlaintextSecrets,omitempty"`
	// OwnerID 由服务端从 owner.Middleware 注入，禁止从客户端 JSON 读取。
	OwnerID string `json:"-"`
}

// RunSummary summarizes a completed (or stopped/failed) assistant run.
type RunSummary struct {
	RunID         string    `json:"runId"`
	SessionID     string    `json:"sessionId"`
	PetInstanceID string    `json:"petInstanceId,omitempty"`
	Model         string    `json:"model"`
	Strategy      string    `json:"strategy"`
	Policy        string    `json:"policy"`
	AdvancedMode  bool      `json:"advancedMode,omitempty"`
	WorkspaceDir  string    `json:"workspaceDir,omitempty"`
	Status        string    `json:"status"` // completed | max_steps | canceled | error
	Steps         int       `json:"steps"`
	ToolCalls     int       `json:"toolCalls"`
	FinalContent  string    `json:"finalContent,omitempty"`
	FinalReason   string    `json:"finalReasoning,omitempty"`
	ActiveDomains []string  `json:"activeDomains,omitempty"`
	RequestID     string    `json:"requestId,omitempty"`
	RequestIDs    []string  `json:"requestIds,omitempty"`
	Provider      string    `json:"provider,omitempty"`
	KeyName       string    `json:"keyName,omitempty"`
	DurationMs    int64     `json:"durationMs"`
	StartedAt     time.Time `json:"startedAt"`
	EndedAt       time.Time `json:"endedAt"`
	Error         string    `json:"error,omitempty"`
}
