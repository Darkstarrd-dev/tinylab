package localtools

import (
	"context"
	"fmt"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

// AdvancedPolicyWrapper decorates a base PolicyEngine with deterministic local
// tool path validation, shell command risk classification, harness.readOnly
// lockdown, and EffectiveRisk reporting.
type AdvancedPolicyWrapper struct {
	Base            assistant.PolicyEngine
	Guard           *PathGuard
	Config          RuntimeConfig
	HarnessReadOnly bool
}

func (w *AdvancedPolicyWrapper) Name() string {
	if w.HarnessReadOnly {
		return assistant.PolicyReadOnly
	}
	if w.Base != nil {
		return w.Base.Name()
	}
	return assistant.PolicyTiered
}

func (w *AdvancedPolicyWrapper) Evaluate(ctx context.Context, spec assistant.ToolSpec, args map[string]any) assistant.PolicyDecision {
	base := w.Base
	if base == nil {
		base = assistant.TieredPolicy{}
	}
	if w.HarnessReadOnly {
		base = assistant.ReadOnlyPolicy{}
	}

	// Non-local tools delegate directly to the base PolicyEngine.
	if spec.Domain != DomainLocal {
		dec := base.Evaluate(ctx, spec, args)
		if dec.EffectiveRisk == "" {
			dec.EffectiveRisk = spec.Risk
		}
		return dec
	}

	switch spec.Name {
	case ToolNameRead:
		return w.evaluateRead(args)
	case ToolNameEdit, ToolNameWrite:
		return w.evaluateFileWrite(ctx, base, spec, args)
	case ToolNameShell:
		return w.evaluateShell(base, args)
	default:
		return assistant.PolicyDecision{
			Action:        assistant.PolicyDeny,
			EffectiveRisk: assistant.RiskWrite,
			Reason:        fmt.Sprintf("unknown local tool %q", spec.Name),
		}
	}
}

func (w *AdvancedPolicyWrapper) evaluateRead(args map[string]any) assistant.PolicyDecision {
	rawPath, _ := args["path"].(string)
	if strings.TrimSpace(rawPath) != "" && w.Guard != nil {
		if _, _, err := w.Guard.Resolve(rawPath, OpRead); err != nil {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyDeny,
				EffectiveRisk: assistant.RiskRead,
				Reason:        err.Error(),
			}
		}
	}
	return assistant.PolicyDecision{
		Action:        assistant.PolicyAllow,
		EffectiveRisk: assistant.RiskRead,
	}
}

func (w *AdvancedPolicyWrapper) evaluateFileWrite(ctx context.Context, base assistant.PolicyEngine, spec assistant.ToolSpec, args map[string]any) assistant.PolicyDecision {
	if w.HarnessReadOnly || base.Name() == assistant.PolicyReadOnly {
		return assistant.PolicyDecision{
			Action:        assistant.PolicyDeny,
			EffectiveRisk: assistant.RiskWrite,
			Reason:        fmt.Sprintf("read-only mode is active; %s is blocked", spec.Name),
		}
	}

	rawPath, _ := args["path"].(string)
	displayPath := strings.TrimSpace(rawPath)
	if displayPath != "" && w.Guard != nil {
		_, rel, err := w.Guard.Resolve(displayPath, OpWrite)
		if err != nil {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyDeny,
				EffectiveRisk: assistant.RiskWrite,
				Reason:        err.Error(),
			}
		}
		displayPath = rel
	}

	dec := base.Evaluate(ctx, spec, args)
	dec.EffectiveRisk = assistant.RiskWrite
	if dec.Action == assistant.PolicyRequireApproval {
		if displayPath != "" {
			dec.Summary = fmt.Sprintf("%s (%s)", spec.Name, displayPath)
		}
		if dec.Reason == "" {
			dec.Reason = "local file modification requires explicit user confirmation"
		}
	}
	return dec
}

func (w *AdvancedPolicyWrapper) evaluateShell(base assistant.PolicyEngine, args map[string]any) assistant.PolicyDecision {
	cmd, _ := args["command"].(string)
	cls := ClassifyCommand(cmd)

	// 1. Catastrophic commands are unconditionally denied under all policies.
	if cls.Catastrophic {
		return assistant.PolicyDecision{
			Action:        assistant.PolicyDeny,
			EffectiveRisk: assistant.RiskDestructive,
			Reason:        "catastrophic command blocked: " + cls.Reason,
		}
	}

	// 2. Validate optional cwd up front so escaped cwd fails closed before approval.
	if rawCwd, _ := args["cwd"].(string); strings.TrimSpace(rawCwd) != "" && w.Guard != nil {
		if _, _, err := w.Guard.Resolve(rawCwd, OpCwd); err != nil {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyDeny,
				EffectiveRisk: cls.Risk,
				Reason:        "invalid cwd: " + err.Error(),
			}
		}
	}

	policyName := base.Name()
	if w.HarnessReadOnly {
		policyName = assistant.PolicyReadOnly
	}

	preview := strings.TrimSpace(cmd)
	if len(preview) > 120 {
		preview = preview[:120] + "…"
	}
	summary := fmt.Sprintf("local_shell: %s", preview)

	switch cls.Risk {
	case assistant.RiskDestructive:
		if policyName == assistant.PolicyReadOnly {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyDeny,
				EffectiveRisk: assistant.RiskDestructive,
				Reason:        "read-only mode blocks destructive command: " + cls.Reason,
			}
		}
		if policyName == assistant.PolicyAuto && !w.Config.RequireConfirmOnDestructive {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyAllow,
				EffectiveRisk: assistant.RiskDestructive,
				Reason:        cls.Reason,
			}
		}
		return assistant.PolicyDecision{
			Action:        assistant.PolicyRequireApproval,
			EffectiveRisk: assistant.RiskDestructive,
			Summary:       summary,
			Reason:        "destructive command requires confirmation: " + cls.Reason,
		}

	case assistant.RiskRead:
		if policyName == assistant.PolicyTiered && !w.Config.AutoApproveReadOnlyShell {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyRequireApproval,
				EffectiveRisk: assistant.RiskRead,
				Summary:       summary,
				Reason:        "read-only shell auto-approval is disabled",
			}
		}
		return assistant.PolicyDecision{
			Action:        assistant.PolicyAllow,
			EffectiveRisk: assistant.RiskRead,
			Reason:        cls.Reason,
		}

	default: // RiskWrite (fail-closed)
		if policyName == assistant.PolicyReadOnly {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyDeny,
				EffectiveRisk: assistant.RiskWrite,
				Reason:        "read-only mode blocks non-read-only shell command: " + cls.Reason,
			}
		}
		if policyName == assistant.PolicyAuto {
			return assistant.PolicyDecision{
				Action:        assistant.PolicyAllow,
				EffectiveRisk: assistant.RiskWrite,
				Reason:        cls.Reason,
			}
		}
		return assistant.PolicyDecision{
			Action:        assistant.PolicyRequireApproval,
			EffectiveRisk: assistant.RiskWrite,
			Summary:       summary,
			Reason:        "shell command requires user confirmation: " + cls.Reason,
		}
	}
}
