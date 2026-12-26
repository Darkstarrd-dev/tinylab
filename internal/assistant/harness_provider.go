package assistant

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/harness"
)

// HarnessBackend is the narrow in-process contract required from
// *harness.Service. Keeping it an interface enables deterministic unit tests
// without spinning up full proxy/registry stacks.
type HarnessBackend interface {
	Schema() *harness.HarnessSchema
	CallToolContext(ctx context.Context, name string, arguments map[string]any) (any, *harness.APIError)
	ReadResource(uri string) (string, *harness.APIError)
	Runtime() harness.RuntimeConfig
}

// HarnessToolProvider bridges 100% of TinyLab's Harness API tools and MCP
// resources into the assistant Registry dynamically via Schema(). Any new tool
// added to harness.HarnessTools is automatically discovered with fail-safe risk
// classification.
type HarnessToolProvider struct {
	backend HarnessBackend
}

// NewHarnessToolProvider creates a HarnessToolProvider backed by harness.Service.
func NewHarnessToolProvider(backend HarnessBackend) *HarnessToolProvider {
	return &HarnessToolProvider{backend: backend}
}

// ID returns the provider identifier.
func (p *HarnessToolProvider) ID() string { return "harness" }

// IsReadOnly reports the live harness.readOnly flag.
func (p *HarnessToolProvider) IsReadOnly() bool {
	if p.backend == nil {
		return false
	}
	return p.backend.Runtime().ReadOnly
}

// coreDirectHarnessTools lists high-frequency read-only overview/listing tools
// exposed directly in Hybrid mode so common questions answer in a single step.
var coreDirectHarnessTools = map[string]bool{
	"availability_overview": true,
	"monitor_snapshot":      true,
	"model_list":            true,
	"provider_list":         true,
	"combo_list":            true,
	"quickslot_list":        true,
	"engine_list":           true,
	"freehub_balance":       true,
	"trace_list":            true,
}

// explicitActionHarnessTools lists non-GET tools that perform explicit upstream
// probes/invocations/claims without modifying TinyLab configuration.
var explicitActionHarnessTools = map[string]bool{
	"model_probe":       true,
	"model_invoke":      true,
	"freehub_claim":     true,
	"freehub_claim_all": true,
	"ui_navigate":       true,
	"ui_modal":          true,
}

// Tools dynamically maps every tool declared in harness.Service.Schema().
func (p *HarnessToolProvider) Tools(_ context.Context) []ToolSpec {
	if p.backend == nil {
		return nil
	}
	schema := p.backend.Schema()
	if schema == nil {
		return nil
	}
	out := make([]ToolSpec, 0, len(schema.Tools))
	for _, tm := range schema.Tools {
		risk := classifyHarnessRisk(tm)
		domain := classifyHarnessDomain(tm.Name)
		inputSchema := tm.InputSchema
		if inputSchema == nil {
			inputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, ToolSpec{
			Name:        tm.Name,
			Domain:      domain,
			Source:      p.ID(),
			Description: tm.Description,
			InputSchema: inputSchema,
			Risk:        risk,
			ReadOnly:    risk == RiskRead,
			CoreDirect:  coreDirectHarnessTools[tm.Name],
			RESTMethod:  tm.REST.Method,
			RESTPath:    tm.REST.Path,
			Tags:        []string{"harness", domain, string(risk)},
		})
	}
	return out
}

// Execute invokes a Harness tool in-process via CallToolContext, inheriting
// every Harness security redline (no plaintext keys, FreeHub read-only guard,
// media redaction, concurrency semaphore, readOnly guard). Callers that already
// obtained explicit user approval in Assistant pass approval.WithBypassApproval(ctx)
// to prevent double confirmation prompts while direct Harness callers remain gated.
func (p *HarnessToolProvider) Execute(ctx context.Context, name string, args map[string]any) ToolResult {
	if p.backend == nil {
		return ToolResult{
			OK:    false,
			Error: &ToolError{Code: "HARNESS_UNAVAILABLE", Message: "harness service is not wired"},
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	data, apiErr := p.backend.CallToolContext(ctx, name, args)
	if apiErr != nil {
		return ToolResult{
			OK: false,
			Error: &ToolError{
				Code:      apiErr.Code,
				Message:   apiErr.Message,
				Retryable: apiErr.Retryable,
				Details:   apiErr.Details,
			},
		}
	}
	return ToolResult{OK: true, Data: data}
}

// Resources dynamically maps every MCP resource declared in harness.Schema().
func (p *HarnessToolProvider) Resources(_ context.Context) []ResourceSpec {
	if p.backend == nil {
		return nil
	}
	schema := p.backend.Schema()
	if schema == nil {
		return nil
	}
	out := make([]ResourceSpec, 0, len(schema.Resources))
	for _, rm := range schema.Resources {
		out = append(out, ResourceSpec{
			URI:         rm.URI,
			Name:        rm.Name,
			Description: rm.Description,
			MimeType:    rm.MimeType,
			Source:      p.ID(),
		})
	}
	return out
}

// ReadResource reads a tinylab:// resource via HarnessBackend.ReadResource.
func (p *HarnessToolProvider) ReadResource(_ context.Context, uri string) (string, string, error) {
	if p.backend == nil {
		return "", "", fmt.Errorf("harness service is not wired")
	}
	content, apiErr := p.backend.ReadResource(uri)
	if apiErr != nil {
		return "", "", fmt.Errorf("%s: %s", apiErr.Code, apiErr.Message)
	}
	return "application/json", content, nil
}

// classifyHarnessDomain maps Harness tool names to stable domain buckets.
// Unknown future prefixes gracefully fall into "general" so new tools are
// never dropped.
func classifyHarnessDomain(name string) string {
	switch {
	case strings.HasPrefix(name, "availability_"):
		return "availability"
	case strings.HasPrefix(name, "monitor_"):
		return "monitor"
	case strings.HasPrefix(name, "freehub_"):
		return "freehub"
	case strings.HasPrefix(name, "provider_"):
		return "providers"
	case strings.HasPrefix(name, "key_"):
		return "keys"
	case name == "model_probe" || name == "model_invoke":
		return "probe_invoke"
	case strings.HasPrefix(name, "model_"):
		return "models"
	case strings.HasPrefix(name, "trace_"):
		return "traces"
	case strings.HasPrefix(name, "console_"):
		return "console"
	case strings.HasPrefix(name, "combo_"):
		return "combos"
	case strings.HasPrefix(name, "quickslot_"):
		return "quickslots"
	case strings.HasPrefix(name, "engine_"):
		return "engines"
	case strings.HasPrefix(name, "approval_"):
		return "approvals"
	case strings.HasPrefix(name, "settings_"):
		return "settings"
	case strings.HasPrefix(name, "auth_"):
		return "auth"
	case strings.HasPrefix(name, "system_"):
		return "system"
	case strings.HasPrefix(name, "ui_"):
		return "ui"
	default:
		return "general"
	}
}

// classifyHarnessRisk assigns a fail-safe risk tier using ToolMeta.RiskLevel &
// DynamicRisk first (authoritative Harness risk table), falling back to REST
// method + name heuristics when RiskLevel is unset:
//   - L0_READ -> RiskRead (includes approval_list / approval_status / approval_wait)
//   - L2_HIGH / L3_CRITICAL -> RiskDestructive
//   - L1_LOW + explicitActionHarnessTools (non-dynamic) -> RiskAction
//   - L1_LOW (including dynamic-risk mutations like provider_create/update) -> RiskWrite
func classifyHarnessRisk(tm harness.ToolMeta) RiskLevel {
	switch strings.TrimSpace(tm.RiskLevel) {
	case string(approval.RiskReadOnly):
		return RiskRead
	case string(approval.RiskCritical), string(approval.RiskHigh):
		return RiskDestructive
	case string(approval.RiskLow):
		if !tm.DynamicRisk && explicitActionHarnessTools[tm.Name] {
			return RiskAction
		}
		return RiskWrite
	}

	method := strings.ToUpper(strings.TrimSpace(tm.REST.Method))
	if method == http.MethodGet {
		return RiskRead
	}
	if method == http.MethodDelete || strings.HasSuffix(tm.Name, "_delete") {
		return RiskDestructive
	}
	if explicitActionHarnessTools[tm.Name] {
		return RiskAction
	}
	return RiskWrite
}
