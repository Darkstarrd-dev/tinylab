package assistant

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Built-in exposure strategy names.
const (
	StrategyHybrid      = "hybrid"
	StrategyFull        = "full"
	StrategyProgressive = "progressive"
)

// Built-in meta-tool names exposed by the assistant foundation.
const (
	MetaToolDiscover = "assistant_discover_capabilities"
	MetaToolInvoke   = "assistant_invoke_capability"
	MetaToolResource = "assistant_read_resource"
)

// ExposureStrategy decides which tool definitions are sent to the LLM on a
// given step and how the capability catalog is described in the system prompt.
type ExposureStrategy interface {
	Name() string
	BuildTools(ctx context.Context, reg *Registry, activeDomains map[string]bool) []LLMToolDef
	BuildPromptGuide(ctx context.Context, snap CatalogSnapshot, activeDomains map[string]bool) string
}

// ResolveExposureStrategy returns a built-in ExposureStrategy by name,
// defaulting to HybridExposureStrategy.
func ResolveExposureStrategy(name string) ExposureStrategy {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case StrategyFull:
		return FullExposureStrategy{}
	case StrategyProgressive:
		return ProgressiveExposureStrategy{}
	default:
		return HybridExposureStrategy{}
	}
}

func toolSpecToLLMDef(t ToolSpec) LLMToolDef {
	params := t.InputSchema
	if params == nil {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return LLMToolDef{
		Type: "function",
		Function: LLMFunctionSpec{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		},
	}
}

// MetaToolSpecs returns the 3 foundation meta-tools that enable progressive
// capability discovery, universal invocation, and resource reading.
func MetaToolSpecs() []LLMToolDef {
	return []LLMToolDef{
		{
			Type: "function",
			Function: LLMFunctionSpec{
				Name:        MetaToolDiscover,
				Description: "Discover available TinyLab capabilities by domain or keyword. Returns full parameter schemas and activates matching domain tools for direct calling in subsequent steps.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"domain": map[string]any{
							"type":        "string",
							"description": "Optional domain name (e.g. availability, freehub, providers, keys, models, probe_invoke, traces, combos, quickslots, engines).",
						},
						"query": map[string]any{
							"type":        "string",
							"description": "Optional keyword filter matching tool name, description, or tags.",
						},
					},
				},
			},
		},
		{
			Type: "function",
			Function: LLMFunctionSpec{
				Name:        MetaToolInvoke,
				Description: "Invoke any registered TinyLab capability by exact name and JSON arguments object. Passes through the same risk/approval policy and security guards as direct tool calls.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name": map[string]any{
							"type":        "string",
							"description": "Exact registered capability name (discover via assistant_discover_capabilities if unsure).",
						},
						"arguments": map[string]any{
							"type":        "object",
							"description": "JSON object of parameters matching the capability's inputSchema.",
						},
					},
					"required": []string{"name"},
				},
			},
		},
		{
			Type: "function",
			Function: LLMFunctionSpec{
				Name:        MetaToolResource,
				Description: "Read a read-only TinyLab resource by URI (e.g. tinylab://availability, tinylab://engines/guide, tinylab://traces/recent, tinylab://traces/{id}).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"uri": map[string]any{
							"type":        "string",
							"description": "Resource URI to read.",
						},
					},
					"required": []string{"uri"},
				},
			},
		},
	}
}

// ---------------------------------------------------------------------------
// 1. HybridExposureStrategy (Default)
// ---------------------------------------------------------------------------

// HybridExposureStrategy exposes high-frequency core read tools + any
// session-activated domain tools directly in OpenAI tools[], alongside the 3
// foundation meta-tools for on-demand discovery and invocation.
type HybridExposureStrategy struct{}

func (HybridExposureStrategy) Name() string { return StrategyHybrid }

func (HybridExposureStrategy) BuildTools(ctx context.Context, reg *Registry, activeDomains map[string]bool) []LLMToolDef {
	all := reg.AllTools(ctx)
	if len(all) == 0 && len(reg.AllResources(ctx)) == 0 {
		return nil
	}
	defs := make([]LLMToolDef, 0, 16)
	seen := make(map[string]bool)
	for _, t := range all {
		if t.CoreDirect || activeDomains[t.Domain] {
			if !seen[t.Name] {
				seen[t.Name] = true
				defs = append(defs, toolSpecToLLMDef(t))
			}
		}
	}
	for _, mt := range MetaToolSpecs() {
		if !seen[mt.Function.Name] {
			seen[mt.Function.Name] = true
			defs = append(defs, mt)
		}
	}
	return defs
}

func (HybridExposureStrategy) BuildPromptGuide(_ context.Context, snap CatalogSnapshot, activeDomains map[string]bool) string {
	return buildCatalogPromptSection(snap, StrategyHybrid, activeDomains)
}

// ---------------------------------------------------------------------------
// 2. FullExposureStrategy
// ---------------------------------------------------------------------------

// FullExposureStrategy exposes every registered tool directly in OpenAI tools[]
// plus assistant_read_resource. Useful for frontier models or A/B benchmarks.
type FullExposureStrategy struct{}

func (FullExposureStrategy) Name() string { return StrategyFull }

func (FullExposureStrategy) BuildTools(ctx context.Context, reg *Registry, _ map[string]bool) []LLMToolDef {
	all := reg.AllTools(ctx)
	resources := reg.AllResources(ctx)
	if len(all) == 0 && len(resources) == 0 {
		return nil
	}
	defs := make([]LLMToolDef, 0, len(all)+1)
	for _, t := range all {
		defs = append(defs, toolSpecToLLMDef(t))
	}
	if len(resources) > 0 {
		for _, mt := range MetaToolSpecs() {
			if mt.Function.Name == MetaToolResource {
				defs = append(defs, mt)
			}
		}
	}
	return defs
}

func (FullExposureStrategy) BuildPromptGuide(_ context.Context, snap CatalogSnapshot, activeDomains map[string]bool) string {
	return buildCatalogPromptSection(snap, StrategyFull, activeDomains)
}

// ---------------------------------------------------------------------------
// 3. ProgressiveExposureStrategy
// ---------------------------------------------------------------------------

// ProgressiveExposureStrategy exposes only the 3 meta-tools in OpenAI tools[],
// keeping prompt token usage minimal for small-context local models.
type ProgressiveExposureStrategy struct{}

func (ProgressiveExposureStrategy) Name() string { return StrategyProgressive }

func (ProgressiveExposureStrategy) BuildTools(ctx context.Context, reg *Registry, _ map[string]bool) []LLMToolDef {
	if reg == nil || (len(reg.AllTools(ctx)) == 0 && len(reg.AllResources(ctx)) == 0) {
		return nil
	}
	return MetaToolSpecs()
}

func (ProgressiveExposureStrategy) BuildPromptGuide(_ context.Context, snap CatalogSnapshot, activeDomains map[string]bool) string {
	return buildCatalogPromptSection(snap, StrategyProgressive, activeDomains)
}

// buildCatalogPromptSection formats a compact, deterministic capability index
// for the system prompt so the model always knows everything TinyLab can do.
func buildCatalogPromptSection(snap CatalogSnapshot, strategyName string, activeDomains map[string]bool) string {
	var b strings.Builder
	b.WriteString("## TinyLab Capability Catalog\n")
	fmt.Fprintf(&b, "- Exposure strategy: `%s` (%d tools across %d domains, %d resources).\n",
		strategyName, snap.TotalTools, len(snap.Domains), snap.TotalResources)
	if snap.HarnessReadOnly {
		b.WriteString("- Notice: `harness.readOnly` is currently **ENABLED** — configuration write operations will be rejected by Harness.\n")
	}
	switch strategyName {
	case StrategyHybrid:
		b.WriteString("- Core read tools are directly callable right now. For any other domain or write/probe/engine/freehub tool, call `assistant_discover_capabilities(domain=...)` first to inspect exact parameters and activate that domain's tools, or call `assistant_invoke_capability(name, arguments)` directly when you already know the exact schema.\n")
	case StrategyProgressive:
		b.WriteString("- Use `assistant_discover_capabilities(domain/query)` to inspect tool schemas, `assistant_invoke_capability(name, arguments)` to execute tools, and `assistant_read_resource(uri)` for read-only snapshots.\n")
	case StrategyFull:
		b.WriteString("- All registered tools are directly exposed in your tool list. Call them directly as needed.\n")
	}

	if len(activeDomains) > 0 {
		act := make([]string, 0, len(activeDomains))
		for d := range activeDomains {
			act = append(act, d)
		}
		sort.Strings(act)
		fmt.Fprintf(&b, "- Activated domains in this session: `%s`.\n", strings.Join(act, "`, `"))
	}

	b.WriteString("\n### Domains & Tools\n")
	for _, d := range snap.Domains {
		fmt.Fprintf(&b, "- **%s** (%d): %s\n", d.Name, d.ToolCount, strings.Join(d.ToolNames, ", "))
	}

	if len(snap.Resources) > 0 {
		uris := make([]string, 0, len(snap.Resources))
		for _, res := range snap.Resources {
			uris = append(uris, res.URI)
		}
		fmt.Fprintf(&b, "\n### Readable Resources (`assistant_read_resource`)\n- %s\n", strings.Join(uris, ", "))
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Built-in ContextProviders
// ---------------------------------------------------------------------------

// CoreInstructionContextProvider injects the assistant's core operational
// guidelines (highest priority).
type CoreInstructionContextProvider struct{}

func (CoreInstructionContextProvider) ID() string    { return "core_instructions" }
func (CoreInstructionContextProvider) Priority() int { return 10 }

func (CoreInstructionContextProvider) BuildContext(_ context.Context, in ContextBuildInput) (string, error) {
	if in.Catalog.TotalTools == 0 && in.Catalog.TotalResources == 0 {
		return strings.TrimSpace(`You are a helpful AI companion inside TinyLab.
Core rules:
1. Always respond in the user's language, concisely and naturally, staying true to your active persona if one is provided.
2. Do not claim to access local files, shell commands, web search, or TinyLab management APIs when no tools are available.`), nil
	}
	hasHarness := false
	for _, t := range in.Catalog.Tools {
		if t.Source == "harness" {
			hasHarness = true
			break
		}
	}
	if !hasHarness {
		return strings.TrimSpace(`You are a helpful AI companion inside TinyLab with access only to the tools listed in your capability catalog.
Core rules:
1. Always respond in the user's language, concisely and naturally, staying true to your active persona if one is provided.
2. Use only the explicitly exposed tools; never claim access to local files, shell commands, or TinyLab management APIs.`), nil
	}
	return strings.TrimSpace(`You are TinyLab's built-in Intelligent Assistant.
You help the user inspect, diagnose, configure, and operate their local TinyLab instance through the registered capabilities.

Core rules:
1. Always respond in the user's language, concisely and accurately.
2. Never fabricate provider IDs, key IDs, model names, combo IDs, quickslot IDs, trace IDs, or engine states — inspect live state using read capabilities first.
3. Before performing write or destructive operations, gather exact target IDs and summarize clearly. Write/destructive actions may pause for explicit user approval; if the user rejects an action, acknowledge gracefully and do not retry the rejected mutation without new instructions.
4. Respect TinyLab security boundaries: never claim to display raw API keys (only masked previews/fingerprints exist), and remember FreeHub (JetHub) providers are read-only for configuration mutations.
5. When a tool returns structured data, synthesize a clear human-readable answer highlighting key numbers, health status, or actionable next steps rather than dumping raw JSON unless asked.
6. When the user asks to open, view, or switch to a TinyLab page, feature module, or settings modal, prefer discovering UI capabilities via ui_catalog / ui_state and calling ui_navigate / ui_modal to operate the interface directly instead of only instructing the user to click menus manually.`), nil
}

// CatalogContextProvider injects the dynamic capability catalog section
// produced by the active ExposureStrategy.
type CatalogContextProvider struct{}

func (CatalogContextProvider) ID() string    { return "capability_catalog" }
func (CatalogContextProvider) Priority() int { return 20 }

func (CatalogContextProvider) BuildContext(ctx context.Context, in ContextBuildInput) (string, error) {
	if in.Strategy == nil || (in.Catalog.TotalTools == 0 && in.Catalog.TotalResources == 0) {
		return "", nil
	}
	return in.Strategy.BuildPromptGuide(ctx, in.Catalog, in.ActiveDomains), nil
}
