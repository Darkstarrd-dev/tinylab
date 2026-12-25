// Package approval 提供 TinyLab 跨模块共享的高危操作审批内核（UI 弹窗确认、
// 防 AI 自我批准 nonce、活跃 UI 感知与 fail-closed、并发单次消费与结果缓存）。
package approval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// RiskLevel 表示工具/操作的四级风险分级。
type RiskLevel string

const (
	RiskReadOnly RiskLevel = "L0_READ"
	RiskLow      RiskLevel = "L1_LOW"
	RiskHigh     RiskLevel = "L2_HIGH"
	RiskCritical RiskLevel = "L3_CRITICAL"
)

// 审批生命周期状态常量。
const (
	StatusPending    = "pending"
	StatusApproved   = "approved"
	StatusDenied     = "denied"
	StatusTimeout    = "timeout"
	StatusCanceled   = "canceled"
	StatusNoUIClient = "no_ui_client"
)

// 默认时间参数。
const (
	DefaultTimeout       = 120 * time.Second
	DefaultUIGracePeriod = 15 * time.Second
	DefaultResultTTL     = 5 * time.Minute
)

// 哨兵错误。
var (
	ErrNotFound        = errors.New("approval request not found")
	ErrAlreadyResolved = errors.New("approval request already resolved")
	ErrInvalidNonce    = errors.New("invalid ui confirm nonce")
	ErrNoUIClient      = errors.New("no active ui client available for approval")
)

// Request 描述一条审批单的对外安全视图（绝不包含 uiConfirmNonce）。
type Request struct {
	ApprovalID        string    `json:"approvalId"`
	Source            string    `json:"source"` // "mcp" | "rest" | "assistant"
	ToolName          string    `json:"toolName"`
	Domain            string    `json:"domain"`
	Risk              RiskLevel `json:"risk"`
	Summary           string    `json:"summary"`
	Reason            string    `json:"reason,omitempty"`
	Target            string    `json:"target,omitempty"`
	ArgsPreview       any       `json:"argsPreview,omitempty"`
	CanonicalArgsHash string    `json:"canonicalArgsHash,omitempty"`
	Status            string    `json:"status"`
	CreatedAt         int64     `json:"createdAt"`
	ExpiresAt         int64     `json:"expiresAt"`
	ResolvedAt        int64     `json:"resolvedAt,omitempty"`
	DecisionReason    string    `json:"decisionReason,omitempty"`

	// uiConfirmNonce 仅保存在后端内存并通过 Web UI 专用通道下发，
	// 严禁序列化到任何 Harness / MCP 响应中。
	uiConfirmNonce string
}

// UIRequest 是面向 Web UI 专用端点（SSE / pending）的视图，显式携带 uiConfirmNonce。
type UIRequest struct {
	Request
	UIConfirmNonce string `json:"uiConfirmNonce"`
}

// ToUIRequest 构造包含 uiConfirmNonce 的 Web UI 视图。
func (r Request) ToUIRequest() UIRequest {
	return UIRequest{
		Request:        r,
		UIConfirmNonce: r.uiConfirmNonce,
	}
}

// ExecutionResult 保存已批准审批单的执行结果或错误（单次执行缓存）。
type ExecutionResult struct {
	Executed bool  `json:"executed"`
	Result   any   `json:"result,omitempty"`
	Err      error `json:"-"`
	ErrText  string `json:"error,omitempty"`
}

// Event 是推送给 Web UI SSE 客户端的审批事件。
type Event struct {
	Type       string     `json:"type"` // "approval-required" | "approval-resolved" | "heartbeat"
	Request    *UIRequest `json:"request,omitempty"`
	ApprovalID string     `json:"approvalId,omitempty"`
	Status     string     `json:"status,omitempty"`
	Reason     string     `json:"reason,omitempty"`
}

// bypassContextKey 是包内未导出的 context key，防止外部 HTTP Header 伪造绕过。
type bypassContextKey struct{}

// WithBypassApproval 标记进程内已通过外层用户审批的上下文，避免二次重复弹窗。
func WithBypassApproval(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, bypassContextKey{}, true)
}

// ShouldBypassApproval 判断当前上下文是否允许跳过重复审批弹窗。
func ShouldBypassApproval(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(bypassContextKey{}).(bool)
	return v
}

// HashCanonicalArgs 计算规范化参数对象的 SHA-256 摘要，用于防参数篡改。
func HashCanonicalArgs(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
