package assistant

import (
	"context"
	"fmt"
	"strings"
)

// Built-in policy names.
const (
	PolicyTiered   = "tiered"
	PolicyAuto     = "auto"
	PolicyReadOnly = "read-only"
)

// PolicyAction is the decision returned by PolicyEngine.Evaluate.
type PolicyAction string

const (
	PolicyAllow           PolicyAction = "allow"
	PolicyRequireApproval PolicyAction = "require_approval"
	PolicyDeny            PolicyAction = "deny"
)

// PolicyDecision describes whether a capability call may proceed automatically,
// requires explicit user approval, or is denied.
type PolicyDecision struct {
	Action        PolicyAction `json:"action"`
	EffectiveRisk RiskLevel    `json:"effectiveRisk,omitempty"`
	Summary       string       `json:"summary,omitempty"`
	Reason        string       `json:"reason,omitempty"`
}

// PolicyEngine evaluates every capability invocation before execution.
// Implementations can enforce risk tiers, read-only lockdowns, or custom
// per-tool rules.
type PolicyEngine interface {
	Name() string
	Evaluate(ctx context.Context, spec ToolSpec, args map[string]any) PolicyDecision
}

// ResolvePolicyEngine returns a built-in PolicyEngine by name, defaulting to
// TieredPolicy.
func ResolvePolicyEngine(name string) PolicyEngine {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case PolicyAuto:
		return AutoApprovePolicy{}
	case PolicyReadOnly:
		return ReadOnlyPolicy{}
	default:
		return TieredPolicy{}
	}
}

// TieredPolicy allows read and non-config-mutating action tools automatically,
// and requires interactive user approval for write and destructive tools.
type TieredPolicy struct{}

func (TieredPolicy) Name() string { return PolicyTiered }

func (TieredPolicy) Evaluate(_ context.Context, spec ToolSpec, args map[string]any) PolicyDecision {
	switch spec.Risk {
	case RiskRead, RiskAction:
		return PolicyDecision{Action: PolicyAllow}
	case RiskDestructive:
		return PolicyDecision{
			Action:  PolicyRequireApproval,
			Summary: summarizeAction(spec, args),
			Reason:  "destructive capability requires explicit user confirmation",
		}
	default: // RiskWrite or any unknown risk defaults fail-safe to approval
		return PolicyDecision{
			Action:  PolicyRequireApproval,
			Summary: summarizeAction(spec, args),
			Reason:  "mutating capability requires explicit user confirmation",
		}
	}
}

// AutoApprovePolicy allows all capabilities without interactive confirmation
// (still subject to Harness readOnly / FreeHub read-only guards).
type AutoApprovePolicy struct{}

func (AutoApprovePolicy) Name() string { return PolicyAuto }

func (AutoApprovePolicy) Evaluate(_ context.Context, _ ToolSpec, _ map[string]any) PolicyDecision {
	return PolicyDecision{Action: PolicyAllow}
}

// ReadOnlyPolicy allows only read-only capabilities and denies all mutations
// and actions.
type ReadOnlyPolicy struct{}

func (ReadOnlyPolicy) Name() string { return PolicyReadOnly }

func (ReadOnlyPolicy) Evaluate(_ context.Context, spec ToolSpec, _ map[string]any) PolicyDecision {
	if spec.Risk == RiskRead || spec.ReadOnly {
		return PolicyDecision{Action: PolicyAllow}
	}
	return PolicyDecision{
		Action: PolicyDeny,
		Reason: fmt.Sprintf("assistant policy is read-only; capability %q (%s) is blocked", spec.Name, spec.Risk),
	}
}

func summarizeAction(spec ToolSpec, args map[string]any) string {
	target := firstNonEmptyArg(args, "id", "engineId", "providerId", "name", "modelId", "model", "keyId")
	if target != "" {
		return fmt.Sprintf("%s (%s)", spec.Name, target)
	}
	return spec.Name
}

func firstNonEmptyArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
