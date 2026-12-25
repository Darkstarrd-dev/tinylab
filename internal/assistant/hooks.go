package assistant

import (
	"context"
	"encoding/json"

	"github.com/tinylab/tinylab/internal/console"
)

// TurnContext is passed to Hook.BeforeTurn for inspection or cross-cutting
// instrumentation.
type TurnContext struct {
	RunID     string
	SessionID string
	Model     string
	Message   string
	Strategy  string
	Policy    string
}

// ToolCallContext is passed to Hook.BeforeToolCall and Hook.AfterToolCall.
type ToolCallContext struct {
	RunID     string
	SessionID string
	Step      int
	CallID    string
	ToolName  string
	Spec      ToolSpec
	Arguments map[string]any
}

// Hook is an extensible middleware/lifecycle plugin interface for the assistant
// runtime. Future features (auditing, token budgeting, desktop-pet animation
// state sync, memory summarization, telemetry) attach here without touching
// core Engine logic.
type Hook interface {
	ID() string
	BeforeTurn(ctx context.Context, tc *TurnContext) error
	BeforeToolCall(ctx context.Context, call *ToolCallContext) error
	AfterToolCall(ctx context.Context, call *ToolCallContext, res *ToolResult)
	AfterTurn(ctx context.Context, summary *RunSummary)
}

// BaseHook provides no-op defaults so custom hooks only implement methods they
// care about.
type BaseHook struct{}

func (BaseHook) BeforeTurn(context.Context, *TurnContext) error          { return nil }
func (BaseHook) BeforeToolCall(context.Context, *ToolCallContext) error  { return nil }
func (BaseHook) AfterToolCall(context.Context, *ToolCallContext, *ToolResult) {}
func (BaseHook) AfterTurn(context.Context, *RunSummary)                  {}

// AuditLogHook logs concise turn and tool lifecycle events to TinyLab's
// console.Logger without leaking sensitive arguments.
type AuditLogHook struct {
	BaseHook
	Logger *console.Logger
}

func (AuditLogHook) ID() string { return "audit_log" }

func (h AuditLogHook) BeforeTurn(_ context.Context, tc *TurnContext) error {
	if h.Logger != nil {
		h.Logger.Info("[assistant] run=%s session=%s model=%s strategy=%s policy=%s",
			tc.RunID, tc.SessionID, tc.Model, tc.Strategy, tc.Policy)
	}
	return nil
}

func (h AuditLogHook) AfterToolCall(_ context.Context, call *ToolCallContext, res *ToolResult) {
	if h.Logger == nil {
		return
	}
	status := "ok"
	if res.Rejected {
		status = "rejected"
	} else if !res.OK {
		status = "error"
		if res.Error != nil && res.Error.Code != "" {
			status = "error:" + res.Error.Code
		}
	}
	h.Logger.Info("[assistant] run=%s step=%d tool=%s domain=%s risk=%s status=%s",
		call.RunID, call.Step, call.ToolName, call.Spec.Domain, call.Spec.Risk, status)
}

func (h AuditLogHook) AfterTurn(_ context.Context, summary *RunSummary) {
	if h.Logger != nil {
		h.Logger.Info("[assistant] run=%s done status=%s steps=%d tools=%d duration=%dms",
			summary.RunID, summary.Status, summary.Steps, summary.ToolCalls, summary.DurationMs)
	}
}

// DefaultMaxToolResultBytes caps serialized tool output injected back into the
// LLM conversation so a single large trace cannot blow out context windows.
const DefaultMaxToolResultBytes = 24 * 1024

// ResultBudgetHook enforces a byte budget on ToolResult.Data after execution.
type ResultBudgetHook struct {
	BaseHook
	MaxBytes int
}

func (ResultBudgetHook) ID() string { return "result_budget" }

func (h ResultBudgetHook) AfterToolCall(_ context.Context, _ *ToolCallContext, res *ToolResult) {
	if res == nil || res.Data == nil {
		return
	}
	limit := h.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxToolResultBytes
	}
	raw, err := json.Marshal(res.Data)
	if err != nil || len(raw) <= limit {
		return
	}
	preview := string(raw[:limit])
	res.Truncated = true
	res.Data = map[string]any{
		"truncated":      true,
		"totalBytes":     len(raw),
		"returnedBytes":  limit,
		"preview":        preview,
		"truncationNote": "tool output exceeded context budget; refine filters or inspect specific IDs",
	}
}
