package registry

import (
	"slices"
	"sync"

	"github.com/tinylab/tinylab/internal/config"
)

// routeWatchState tracks per-name routing configuration versions and broadcast
// channels for QuickSlots and Combos. Its mutex is a leaf lock (never acquires
// cfgMu or stateMu) so Registry mutation paths can notify waiters without
// introducing lock-order cycles.
type routeWatchState struct {
	mu          sync.RWMutex
	comboVer    map[string]uint64
	comboCh     map[string]chan struct{}
	quickSlotVer map[string]uint64
	quickSlotCh  map[string]chan struct{}
}

func (w *routeWatchState) initLocked() {
	if w.comboVer == nil {
		w.comboVer = make(map[string]uint64)
	}
	if w.comboCh == nil {
		w.comboCh = make(map[string]chan struct{})
	}
	if w.quickSlotVer == nil {
		w.quickSlotVer = make(map[string]uint64)
	}
	if w.quickSlotCh == nil {
		w.quickSlotCh = make(map[string]chan struct{})
	}
}

func (w *routeWatchState) watchCombo(name string) (uint64, <-chan struct{}) {
	if name == "" {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.initLocked()
	ch := w.comboCh[name]
	if ch == nil {
		ch = make(chan struct{})
		w.comboCh[name] = ch
	}
	return w.comboVer[name], ch
}

func (w *routeWatchState) watchQuickSlot(name string) (uint64, <-chan struct{}) {
	if name == "" {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.initLocked()
	ch := w.quickSlotCh[name]
	if ch == nil {
		ch = make(chan struct{})
		w.quickSlotCh[name] = ch
	}
	return w.quickSlotVer[name], ch
}

func (w *routeWatchState) comboVersion(name string) uint64 {
	if name == "" {
		return 0
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.comboVer[name]
}

func (w *routeWatchState) quickSlotVersion(name string) uint64 {
	if name == "" {
		return 0
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.quickSlotVer[name]
}

func (w *routeWatchState) notifyCombo(names ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.initLocked()
	for _, name := range names {
		if name == "" {
			continue
		}
		w.comboVer[name]++
		if ch := w.comboCh[name]; ch != nil {
			close(ch)
			delete(w.comboCh, name)
		}
	}
}

func (w *routeWatchState) notifyQuickSlot(names ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.initLocked()
	for _, name := range names {
		if name == "" {
			continue
		}
		w.quickSlotVer[name]++
		if ch := w.quickSlotCh[name]; ch != nil {
			close(ch)
			delete(w.quickSlotCh, name)
		}
	}
}

// WatchCombo returns the current routing version for combo name and a channel
// that is closed the next time that combo's routing config changes.
func (r *Registry) WatchCombo(name string) (uint64, <-chan struct{}) {
	return r.route.watchCombo(name)
}

// WatchQuickSlot returns the current routing version for quickslot name and a
// channel that is closed the next time that quickslot's routing config changes.
func (r *Registry) WatchQuickSlot(name string) (uint64, <-chan struct{}) {
	return r.route.watchQuickSlot(name)
}

// ComboVersion returns the monotonic routing configuration version for combo name.
func (r *Registry) ComboVersion(name string) uint64 {
	return r.route.comboVersion(name)
}

// QuickSlotVersion returns the monotonic routing configuration version for quickslot name.
func (r *Registry) QuickSlotVersion(name string) uint64 {
	return r.route.quickSlotVersion(name)
}

func comboRoutingEqual(a, b config.Combo) bool {
	return a.Name == b.Name &&
		a.Strategy == b.Strategy &&
		a.Disabled == b.Disabled &&
		slices.Equal(a.Models, b.Models) &&
		slices.Equal(a.DisabledModels, b.DisabledModels)
}

func quickSlotRoutingEqual(a, b config.QuickSlot) bool {
	return a.Name == b.Name &&
		a.Disabled == b.Disabled &&
		a.SelectedIndex == b.SelectedIndex &&
		slices.Equal(a.Models, b.Models) &&
		slices.Equal(a.DisabledModels, b.DisabledModels)
}

func diffComboNames(oldList, newList []config.Combo) []string {
	oldByName := make(map[string]config.Combo, len(oldList))
	for _, c := range oldList {
		oldByName[c.Name] = c
	}
	newByName := make(map[string]config.Combo, len(newList))
	var changed []string
	for _, c := range newList {
		newByName[c.Name] = c
		if prev, ok := oldByName[c.Name]; !ok || !comboRoutingEqual(prev, c) {
			changed = append(changed, c.Name)
		}
	}
	for name := range oldByName {
		if _, ok := newByName[name]; !ok {
			changed = append(changed, name)
		}
	}
	return changed
}

func diffQuickSlotNames(oldList, newList []config.QuickSlot) []string {
	oldByName := make(map[string]config.QuickSlot, len(oldList))
	for _, qs := range oldList {
		oldByName[qs.Name] = qs
	}
	newByName := make(map[string]config.QuickSlot, len(newList))
	var changed []string
	for _, qs := range newList {
		newByName[qs.Name] = qs
		if prev, ok := oldByName[qs.Name]; !ok || !quickSlotRoutingEqual(prev, qs) {
			changed = append(changed, qs.Name)
		}
	}
	for name := range oldByName {
		if _, ok := newByName[name]; !ok {
			changed = append(changed, name)
		}
	}
	return changed
}
