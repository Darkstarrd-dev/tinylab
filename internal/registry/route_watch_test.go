package registry

import (
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

func assertClosed(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatalf("expected %s watch channel to close", label)
	}
}

func assertOpen(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("expected %s watch channel to remain open", label)
	default:
	}
}

func TestRouteWatch_QuickSlotAndComboMutations(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Combos = []config.Combo{
		{ID: "c1", Name: "cb-a", Strategy: "fallback", Models: []string{"p/m1"}},
		{ID: "c2", Name: "cb-b", Strategy: "fallback", Models: []string{"p/m2"}},
	}
	cfg.QuickSlots = []config.QuickSlot{
		{ID: "q1", Name: "qs-a", Models: []string{"p/m1", "p/m2"}, SelectedIndex: 0},
		{ID: "q2", Name: "qs-b", Models: []string{"p/m1"}, SelectedIndex: 0},
	}
	r := New(cfg)

	vCB, chCB := r.WatchCombo("cb-a")
	_, chOtherCB := r.WatchCombo("cb-b")
	vQS, chQS := r.WatchQuickSlot("qs-a")
	_, chOtherQS := r.WatchQuickSlot("qs-b")

	// UpdateCombo notifies only the modified combo.
	r.UpdateCombo("c1", config.Combo{Name: "cb-a", Strategy: "round-robin", Models: []string{"p/m1"}})
	assertClosed(t, chCB, "cb-a")
	assertOpen(t, chOtherCB, "cb-b")
	if r.ComboVersion("cb-a") <= vCB {
		t.Fatalf("cb-a version did not advance: got %d, prev %d", r.ComboVersion("cb-a"), vCB)
	}

	// SetQuickSlotSelectedIndex notifies only the modified quickslot.
	r.SetQuickSlotSelectedIndex("q1", 1)
	assertClosed(t, chQS, "qs-a")
	assertOpen(t, chOtherQS, "qs-b")
	if r.QuickSlotVersion("qs-a") <= vQS {
		t.Fatalf("qs-a version did not advance: got %d, prev %d", r.QuickSlotVersion("qs-a"), vQS)
	}

	// Reload with identical combo/quickslot routing does NOT trigger notifications.
	_, chCB2 := r.WatchCombo("cb-a")
	_, chQS2 := r.WatchQuickSlot("qs-a")
	cloned := r.Config()
	cloned.Port = 9999
	r.Reload(&cloned)
	assertOpen(t, chCB2, "cb-a on unrelated reload")
	assertOpen(t, chQS2, "qs-a on unrelated reload")

	// Reload that modifies qs-a triggers qs-a only.
	cloned2 := r.Config()
	cloned2.QuickSlots[0].DisabledModels = []string{"p/m2"}
	r.Reload(&cloned2)
	assertClosed(t, chQS2, "qs-a on disabledModels reload")
	assertOpen(t, chCB2, "cb-a on qs-a reload")
}

func TestRouteWatch_DeleteComboSweepsQuickSlot(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Combos = []config.Combo{
		{ID: "c1", Name: "cb-del", Strategy: "fallback", Models: []string{"p/m1"}},
	}
	cfg.QuickSlots = []config.QuickSlot{
		{ID: "q1", Name: "qs-ref", Models: []string{"cb-del", "p/m2"}, SelectedIndex: 0},
	}
	r := New(cfg)

	_, chCB := r.WatchCombo("cb-del")
	_, chQS := r.WatchQuickSlot("qs-ref")
	if !r.DeleteCombo("c1") {
		t.Fatalf("DeleteCombo failed")
	}
	assertClosed(t, chCB, "cb-del")
	assertClosed(t, chQS, "qs-ref")
}
