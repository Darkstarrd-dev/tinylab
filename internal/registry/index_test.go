package registry

import (
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

func TestRegistryIndexes_CRUDReorderReloadAndDuplicates(t *testing.T) {
	cfg := &config.Config{
		Providers: []config.Provider{
			{
				ID:     "p1",
				Name:   "First",
				Prefix: "dup",
				Models: []config.ModelDef{{ID: "real-1", Alias: "a1"}},
				Keys:   []config.Key{{ID: "k1", IsActive: true}},
			},
			{
				ID:     "p2",
				Name:   "Second",
				Prefix: "dup", // 重复 prefix：必须保持首次出现优先（p1）
				Models: []config.ModelDef{{ID: "real-2", Alias: "a2"}},
				Keys:   []config.Key{{ID: "k2", IsActive: true}},
			},
		},
		Combos: []config.Combo{
			{ID: "c1", Name: "combo-a", Models: []string{"dup/real-1"}},
			{ID: "c2", Name: "combo-a", Models: []string{"dup/real-2"}}, // 重复 name：首次出现优先（c1）
		},
		QuickSlots: []config.QuickSlot{
			{ID: "q1", Name: "slot-a", Models: []string{"dup/real-1"}, Order: 1},
			{ID: "q2", Name: "slot-b", Models: []string{"combo-a"}, Order: 2},
		},
	}

	r := New(cfg)

	// 1. 首次出现优先语义
	if p, ok := r.GetProviderByPrefix("dup"); !ok || p.ID != "p1" {
		t.Fatalf("expected duplicate prefix to resolve to first provider p1, got %+v ok=%v", p, ok)
	}
	if mid, found := r.ResolveModelAlias("dup", "a1"); !found || mid != "real-1" {
		t.Fatalf("expected ResolveModelAlias(dup, a1) = (real-1, true), got (%q, %v)", mid, found)
	}
	if c, ok := r.GetComboByName("combo-a"); !ok || c.ID != "c1" {
		t.Fatalf("expected duplicate combo name to resolve to first combo c1, got %+v ok=%v", c, ok)
	}
	if !r.HasProvider("p1") || r.HasProvider("missing") {
		t.Fatal("HasProvider index lookup mismatch")
	}

	// 2. 更新 Prefix / AddProvider / UpsertProvider
	p1Copy, _ := r.GetProvider("p1")
	p1Copy.Prefix = "p1x"
	if !r.UpdateProvider("p1", *p1Copy) {
		t.Fatal("UpdateProvider failed")
	}
	if p, ok := r.GetProviderByPrefix("p1x"); !ok || p.ID != "p1" {
		t.Fatalf("expected updated prefix p1x -> p1, got %+v ok=%v", p, ok)
	}
	if p, ok := r.GetProviderByPrefix("dup"); !ok || p.ID != "p2" {
		t.Fatalf("expected dup prefix to now point to p2, got %+v ok=%v", p, ok)
	}

	r.UpsertProvider(config.Provider{ID: "p3", Name: "Third", Prefix: "p3x", Models: []config.ModelDef{{ID: "m3"}}})
	if p, ok := r.GetProvider("p3"); !ok || p.Prefix != "p3x" {
		t.Fatalf("UpsertProvider insert failed: %+v ok=%v", p, ok)
	}
	r.UpsertProvider(config.Provider{ID: "p3", Name: "Third2", Prefix: "p3y", Models: []config.ModelDef{{ID: "m3"}}})
	if _, ok := r.GetProviderByPrefix("p3x"); ok {
		t.Fatal("old prefix p3x should not remain after UpsertProvider prefix change")
	}
	if p, ok := r.GetProviderByPrefix("p3y"); !ok || p.Name != "Third2" {
		t.Fatalf("expected p3y -> Third2, got %+v ok=%v", p, ok)
	}

	// 3. ReorderProvider 保持索引一致
	if err := r.ReorderProvider("p3", 1); err != nil {
		t.Fatalf("ReorderProvider failed: %v", err)
	}
	if p, ok := r.GetProvider("p3"); !ok || p.Name != "Third2" {
		t.Fatalf("index mismatch after ReorderProvider: %+v ok=%v", p, ok)
	}
	if p, ok := r.GetProviderByPrefix("p1x"); !ok || p.ID != "p1" {
		t.Fatalf("prefix index mismatch after ReorderProvider: %+v ok=%v", p, ok)
	}

	// 4. Combo CRUD + Reorder
	r.UpdateCombo("c2", config.Combo{ID: "c2", Name: "combo-b", Models: []string{"dup/real-2"}})
	if c, ok := r.GetComboByName("combo-b"); !ok || c.ID != "c2" {
		t.Fatalf("expected renamed combo-b -> c2, got %+v ok=%v", c, ok)
	}
	r.ReorderCombos([]string{"c2", "c1"})
	if c, ok := r.GetComboByName("combo-a"); !ok || c.ID != "c1" {
		t.Fatalf("index mismatch after ReorderCombos: %+v ok=%v", c, ok)
	}
	if !r.DeleteCombo("c1") {
		t.Fatal("DeleteCombo failed")
	}
	if _, ok := r.GetComboByName("combo-a"); ok {
		t.Fatal("deleted combo-a should not be found")
	}

	// 5. QuickSlot CRUD + Reorder + ApplyPreset
	r.AddQuickSlot(config.QuickSlot{ID: "q3", Name: "slot-c", Models: []string{"dup/real-2"}})
	r.UpdateQuickSlot("q3", config.QuickSlot{ID: "q3", Name: "slot-c2", Models: []string{"dup/real-2"}})
	if _, ok := r.GetQuickSlotByName("slot-c"); ok {
		t.Fatal("old quickslot name slot-c should not be found")
	}
	if qs, ok := r.GetQuickSlotByName("slot-c2"); !ok || qs.ID != "q3" {
		t.Fatalf("expected slot-c2 -> q3, got %+v ok=%v", qs, ok)
	}
	r.ReorderQuickSlots([]string{"q3", "q2", "q1"})
	if qs, ok := r.GetQuickSlotByName("slot-a"); !ok || qs.ID != "q1" {
		t.Fatalf("index mismatch after ReorderQuickSlots: %+v ok=%v", qs, ok)
	}
	r.AddQuickSlotPreset("preset-1")
	if !r.ApplyQuickSlotPreset("preset-1") {
		t.Fatal("ApplyQuickSlotPreset failed")
	}
	if qs, ok := r.GetQuickSlotByName("slot-c2"); !ok || qs.ID != "q3" {
		t.Fatalf("index mismatch after ApplyQuickSlotPreset: %+v ok=%v", qs, ok)
	}
	if !r.DeleteQuickSlot("q3") {
		t.Fatal("DeleteQuickSlot failed")
	}
	if _, ok := r.GetQuickSlotByName("slot-c2"); ok {
		t.Fatal("deleted quickslot slot-c2 should not be found")
	}

	// 6. DeleteProvider 与 Sweep 一致性
	if !r.DeleteProvider("p2") {
		t.Fatal("DeleteProvider p2 failed")
	}
	if _, ok := r.GetProviderByPrefix("dup"); ok {
		t.Fatal("deleted provider prefix dup should not remain")
	}
	if _, ok := r.GetModelByAliasOrID("p2", "real-2"); ok {
		t.Fatal("deleted provider model should not resolve")
	}

	// 7. Reload 完整重建索引
	r.Reload(&config.Config{
		Providers:  []config.Provider{{ID: "np", Name: "New", Prefix: "newp", Models: []config.ModelDef{{ID: "nm", Alias: "na"}}}},
		Combos:     []config.Combo{{ID: "nc", Name: "new-combo"}},
		QuickSlots: []config.QuickSlot{{ID: "nq", Name: "new-slot"}},
	})
	if _, ok := r.GetProvider("p1"); ok {
		t.Fatal("stale provider p1 should not exist after Reload")
	}
	if p, ok := r.GetProviderByPrefix("newp"); !ok || p.ID != "np" {
		t.Fatalf("expected newp -> np after Reload, got %+v ok=%v", p, ok)
	}
	if mid, found := r.ResolveModelAlias("newp", "na"); !found || mid != "nm" {
		t.Fatalf("expected ResolveModelAlias(newp, na) = (nm, true), got (%q, %v)", mid, found)
	}
	if c, ok := r.GetComboByName("new-combo"); !ok || c.ID != "nc" {
		t.Fatalf("expected new-combo -> nc after Reload, got %+v ok=%v", c, ok)
	}
	if qs, ok := r.GetQuickSlotByName("new-slot"); !ok || qs.ID != "nq" {
		t.Fatalf("expected new-slot -> nq after Reload, got %+v ok=%v", qs, ok)
	}
}
