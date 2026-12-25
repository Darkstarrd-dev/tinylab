package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestExposureStrategies(t *testing.T) {
	reg := NewRegistry()
	hp := NewHarnessToolProvider(&fakeHarnessBackend{})
	reg.RegisterToolProvider(hp)
	reg.RegisterResourceProvider(hp)

	ctx := context.Background()

	// Hybrid with no active domains: only CoreDirect + 3 meta tools.
	hybrid := ResolveExposureStrategy(StrategyHybrid)
	hybridTools := hybrid.BuildTools(ctx, reg, nil)
	hasTool := func(defs []LLMToolDef, name string) bool {
		for _, d := range defs {
			if d.Function.Name == name {
				return true
			}
		}
		return false
	}
	if !hasTool(hybridTools, "availability_overview") {
		t.Error("hybrid strategy missing core direct tool availability_overview")
	}
	if !hasTool(hybridTools, MetaToolDiscover) || !hasTool(hybridTools, MetaToolInvoke) || !hasTool(hybridTools, MetaToolResource) {
		t.Error("hybrid strategy missing one or more foundation meta tools")
	}
	if hasTool(hybridTools, "combo_create") {
		t.Error("hybrid strategy should not expose combo_create before combos domain is activated")
	}

	// Activate combos domain -> combo_create/update/delete become directly exposed.
	hybridWithCombos := hybrid.BuildTools(ctx, reg, map[string]bool{"combos": true})
	if !hasTool(hybridWithCombos, "combo_create") || !hasTool(hybridWithCombos, "combo_delete") {
		t.Error("hybrid strategy did not expand combos domain tools after activation")
	}

	// Full strategy exposes all 44 harness tools + read_resource.
	full := ResolveExposureStrategy(StrategyFull)
	fullTools := full.BuildTools(ctx, reg, nil)
	if len(fullTools) != len(reg.AllTools(ctx))+1 {
		t.Errorf("full strategy tool count = %d, want %d", len(fullTools), len(reg.AllTools(ctx))+1)
	}

	// Progressive strategy exposes only the 3 meta tools.
	prog := ResolveExposureStrategy(StrategyProgressive)
	progTools := prog.BuildTools(ctx, reg, map[string]bool{"combos": true})
	if len(progTools) != 3 {
		t.Errorf("progressive strategy tool count = %d, want 3", len(progTools))
	}

	// Prompt guide includes domain index and resource URIs.
	snap := reg.CatalogSnapshot(ctx, StrategyHybrid, PolicyTiered)
	guide := hybrid.BuildPromptGuide(ctx, snap, map[string]bool{"combos": true})
	if !strings.Contains(guide, "**engines**") || !strings.Contains(guide, "tinylab://availability") || !strings.Contains(guide, "`combos`") {
		t.Errorf("prompt guide missing expected catalog sections:\n%s", guide)
	}
}
