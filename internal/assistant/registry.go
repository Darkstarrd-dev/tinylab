package assistant

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Registry is the central capability, resource, and context extension hub.
// All operations are concurrency-safe so providers can be registered at startup
// or dynamically at runtime.
type Registry struct {
	mu                sync.RWMutex
	toolProviders     []ToolProvider
	resourceProviders []ResourceProvider
	contextProviders  []ContextProvider
	readOnlyFn        func() bool
}

// NewRegistry creates an empty capability Registry.
func NewRegistry() *Registry {
	return &Registry{}
}

// SetReadOnlyProbe registers an optional callback that reports whether the
// underlying management plane (e.g. harness.readOnly) is currently read-only.
func (r *Registry) SetReadOnlyProbe(fn func() bool) {
	r.mu.Lock()
	r.readOnlyFn = fn
	r.mu.Unlock()
}

// HarnessReadOnly reports the live read-only status from the probe, if wired.
func (r *Registry) HarnessReadOnly() bool {
	r.mu.RLock()
	fn := r.readOnlyFn
	r.mu.RUnlock()
	if fn == nil {
		return false
	}
	return fn()
}

// CloneFiltered 返回基于当前 Registry 的浅拷贝副本；当 includeHarness 为 false 时
// 彻底剥离 ID 为 "harness" 的 ToolProvider / ResourceProvider 与 readOnly 探针，
// 确保未授权 Harness 的 Pet 实例在任何直调或元工具路径下都绝无越权可能。
func (r *Registry) CloneFiltered(includeHarness bool) *Registry {
	r.mu.RLock()
	tp := make([]ToolProvider, 0, len(r.toolProviders))
	for _, p := range r.toolProviders {
		if !includeHarness && p.ID() == "harness" {
			continue
		}
		tp = append(tp, p)
	}
	rp := make([]ResourceProvider, 0, len(r.resourceProviders))
	for _, p := range r.resourceProviders {
		if !includeHarness && p.ID() == "harness" {
			continue
		}
		rp = append(rp, p)
	}
	cp := make([]ContextProvider, len(r.contextProviders))
	copy(cp, r.contextProviders)
	roFn := r.readOnlyFn
	if !includeHarness {
		roFn = nil
	}
	r.mu.RUnlock()

	return &Registry{
		toolProviders:     tp,
		resourceProviders: rp,
		contextProviders:  cp,
		readOnlyFn:        roFn,
	}
}

// WithOverlay returns a lightweight shallow-copied Registry view that includes
// optional per-run ToolProvider and ContextProvider overlays without mutating
// the shared base Registry.
func (r *Registry) WithOverlay(toolProv ToolProvider, ctxProv ContextProvider) *Registry {
	r.mu.RLock()
	tp := make([]ToolProvider, len(r.toolProviders), len(r.toolProviders)+1)
	copy(tp, r.toolProviders)
	rp := make([]ResourceProvider, len(r.resourceProviders))
	copy(rp, r.resourceProviders)
	cp := make([]ContextProvider, len(r.contextProviders), len(r.contextProviders)+1)
	copy(cp, r.contextProviders)
	roFn := r.readOnlyFn
	r.mu.RUnlock()

	if toolProv != nil && strings.TrimSpace(toolProv.ID()) != "" {
		tp = append(tp, toolProv)
	}
	if ctxProv != nil && strings.TrimSpace(ctxProv.ID()) != "" {
		cp = append(cp, ctxProv)
	}
	return &Registry{
		toolProviders:     tp,
		resourceProviders: rp,
		contextProviders:  cp,
		readOnlyFn:        roFn,
	}
}

// RegisterToolProvider adds (or replaces by ID) a ToolProvider.
func (r *Registry) RegisterToolProvider(p ToolProvider) {
	if p == nil || strings.TrimSpace(p.ID()) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, existing := range r.toolProviders {
		if existing.ID() == p.ID() {
			r.toolProviders[i] = p
			return
		}
	}
	r.toolProviders = append(r.toolProviders, p)
}

// RegisterResourceProvider adds (or replaces by ID) a ResourceProvider.
func (r *Registry) RegisterResourceProvider(p ResourceProvider) {
	if p == nil || strings.TrimSpace(p.ID()) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, existing := range r.resourceProviders {
		if existing.ID() == p.ID() {
			r.resourceProviders[i] = p
			return
		}
	}
	r.resourceProviders = append(r.resourceProviders, p)
}

// RegisterContextProvider adds (or replaces by ID) a ContextProvider.
func (r *Registry) RegisterContextProvider(p ContextProvider) {
	if p == nil || strings.TrimSpace(p.ID()) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, existing := range r.contextProviders {
		if existing.ID() == p.ID() {
			r.contextProviders[i] = p
			return
		}
	}
	r.contextProviders = append(r.contextProviders, p)
}

// ContextProviders returns registered ContextProviders sorted by Priority ASC.
func (r *Registry) ContextProviders() []ContextProvider {
	r.mu.RLock()
	out := append([]ContextProvider(nil), r.contextProviders...)
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Priority() < out[j].Priority()
	})
	return out
}

// AllTools collects all tools across all registered ToolProviders in
// deterministic order. Later providers with duplicate names do not shadow
// earlier ones; each tool carries its Provider source ID.
func (r *Registry) AllTools(ctx context.Context) []ToolSpec {
	r.mu.RLock()
	providers := append([]ToolProvider(nil), r.toolProviders...)
	r.mu.RUnlock()

	seen := make(map[string]bool)
	var out []ToolSpec
	for _, p := range providers {
		for _, t := range p.Tools(ctx) {
			if t.Name == "" || seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			if t.Source == "" {
				t.Source = p.ID()
			}
			if t.Domain == "" {
				t.Domain = "general"
			}
			if t.InputSchema == nil {
				t.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			out = append(out, t)
		}
	}
	return out
}

// AllResources collects all resources across registered ResourceProviders.
func (r *Registry) AllResources(ctx context.Context) []ResourceSpec {
	r.mu.RLock()
	providers := append([]ResourceProvider(nil), r.resourceProviders...)
	r.mu.RUnlock()

	seen := make(map[string]bool)
	var out []ResourceSpec
	for _, p := range providers {
		for _, res := range p.Resources(ctx) {
			if res.URI == "" || seen[res.URI] {
				continue
			}
			seen[res.URI] = true
			if res.Source == "" {
				res.Source = p.ID()
			}
			out = append(out, res)
		}
	}
	return out
}

// LookupTool finds a tool spec and its owning provider by exact name.
func (r *Registry) LookupTool(ctx context.Context, name string) (ToolSpec, ToolProvider, bool) {
	r.mu.RLock()
	providers := append([]ToolProvider(nil), r.toolProviders...)
	r.mu.RUnlock()

	for _, p := range providers {
		for _, t := range p.Tools(ctx) {
			if t.Name == name {
				if t.Source == "" {
					t.Source = p.ID()
				}
				if t.Domain == "" {
					t.Domain = "general"
				}
				return t, p, true
			}
		}
	}
	return ToolSpec{}, nil, false
}

// SearchTools filters registered tools by optional domain and/or case-insensitive
// keyword query matching name, domain, description, or tags.
func (r *Registry) SearchTools(ctx context.Context, domain, query string) []ToolSpec {
	domain = strings.ToLower(strings.TrimSpace(domain))
	query = strings.ToLower(strings.TrimSpace(query))
	all := r.AllTools(ctx)
	var out []ToolSpec
	for _, t := range all {
		if domain != "" && strings.ToLower(t.Domain) != domain {
			continue
		}
		if query != "" && !toolMatchesQuery(t, query) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func toolMatchesQuery(t ToolSpec, q string) bool {
	if strings.Contains(strings.ToLower(t.Name), q) ||
		strings.Contains(strings.ToLower(t.Domain), q) ||
		strings.Contains(strings.ToLower(t.Description), q) {
		return true
	}
	for _, tag := range t.Tags {
		if strings.Contains(strings.ToLower(tag), q) {
			return true
		}
	}
	return false
}

// CatalogSnapshot builds a complete capability summary for prompt construction
// and frontend inspection.
func (r *Registry) CatalogSnapshot(ctx context.Context, defaultStrategy, defaultPolicy string) CatalogSnapshot {
	tools := r.AllTools(ctx)
	resources := r.AllResources(ctx)

	domainOrder := []string{}
	domainMap := make(map[string]*DomainSummary)
	for _, t := range tools {
		d, ok := domainMap[t.Domain]
		if !ok {
			d = &DomainSummary{Name: t.Domain}
			domainMap[t.Domain] = d
			domainOrder = append(domainOrder, t.Domain)
		}
		d.ToolCount++
		d.ToolNames = append(d.ToolNames, t.Name)
		if t.CoreDirect {
			d.CoreCount++
		}
		if t.Risk == RiskWrite || t.Risk == RiskDestructive {
			d.WriteCount++
		}
	}
	domains := make([]DomainSummary, 0, len(domainOrder))
	for _, name := range domainOrder {
		domains = append(domains, *domainMap[name])
	}
	return CatalogSnapshot{
		Domains:         domains,
		Tools:           tools,
		Resources:       resources,
		TotalTools:      len(tools),
		TotalResources:  len(resources),
		HarnessReadOnly: r.HarnessReadOnly(),
		DefaultStrategy: defaultStrategy,
		DefaultPolicy:   defaultPolicy,
		Strategies:      []string{StrategyHybrid, StrategyFull, StrategyProgressive},
		Policies:        []string{PolicyTiered, PolicyAuto, PolicyReadOnly},
	}
}

// Execute invokes a registered capability by name and attaches execution timing.
func (r *Registry) Execute(ctx context.Context, name string, args map[string]any) ToolResult {
	_, provider, ok := r.LookupTool(ctx, name)
	if !ok {
		return ToolResult{
			OK: false,
			Error: &ToolError{
				Code:    "TOOL_NOT_FOUND",
				Message: fmt.Sprintf("unknown capability %q; call assistant_discover_capabilities to inspect available tools", name),
			},
		}
	}
	start := time.Now()
	res := provider.Execute(ctx, name, args)
	if res.Metadata == nil {
		res.Metadata = map[string]any{}
	}
	res.Metadata["durationMs"] = time.Since(start).Milliseconds()
	res.Metadata["source"] = provider.ID()
	return res
}

// ReadResource reads a URI-addressed resource from the first matching provider.
func (r *Registry) ReadResource(ctx context.Context, uri string) (string, string, error) {
	r.mu.RLock()
	providers := append([]ResourceProvider(nil), r.resourceProviders...)
	r.mu.RUnlock()

	var lastErr error
	for _, p := range providers {
		mime, content, err := p.ReadResource(ctx, uri)
		if err == nil {
			return mime, content, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return "", "", lastErr
	}
	return "", "", fmt.Errorf("no resource provider handles URI %q", uri)
}
