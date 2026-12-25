package proxy

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// maxRouteReroutes bounds how many times a single client request can re-resolve
// its QuickSlot/Combo target mid-flight when config changes rapidly.
const maxRouteReroutes = 10

// forwardOutcome is the terminal state of forwardWithRetryWatch.
type forwardOutcome int

const (
	// forwardExhausted: all keys exhausted (loop already recorded no-key failure).
	forwardExhausted forwardOutcome = iota
	// forwardWritten: response already committed to w (2xx, 4xx pass-through, or terminal 500/503).
	forwardWritten
	// forwardAborted: client context canceled (silent exit, F-01).
	forwardAborted
	// forwardRerouted: watched QuickSlot/Combo changed mid-flight; caller must re-resolve.
	forwardRerouted
)

// routeWatch snapshots the routing versions and change channels for the
// QuickSlot and/or Combo names traversed by a single proxy request. Watching
// at most two channels avoids spawning per-watch fan-in goroutines.
type routeWatch struct {
	watcher   RouteWatcher
	qsName    string
	qsVer     uint64
	qsCh      <-chan struct{}
	comboName string
	comboVer  uint64
	comboCh   <-chan struct{}
}

func (rw *routeWatch) watchQuickSlot(w RouteWatcher, name string) {
	if w == nil || name == "" {
		return
	}
	rw.watcher = w
	rw.qsName = name
	rw.qsVer, rw.qsCh = w.WatchQuickSlot(name)
}

func (rw *routeWatch) watchCombo(w RouteWatcher, name string) {
	if w == nil || name == "" {
		return
	}
	rw.watcher = w
	rw.comboName = name
	rw.comboVer, rw.comboCh = w.WatchCombo(name)
}

func (rw *routeWatch) active() bool {
	return rw != nil && (rw.qsCh != nil || rw.comboCh != nil)
}

func (rw *routeWatch) stale() bool {
	if rw == nil || rw.watcher == nil {
		return false
	}
	if rw.qsName != "" && rw.watcher.QuickSlotVersion(rw.qsName) != rw.qsVer {
		return true
	}
	if rw.comboName != "" && rw.watcher.ComboVersion(rw.comboName) != rw.comboVer {
		return true
	}
	return false
}

// waitRetryDelay waits up to d unless ctx is canceled (aborted=true) or the
// watched QuickSlot/Combo changes (rerouted=true).
func waitRetryDelay(ctx context.Context, rw *routeWatch, d time.Duration) (aborted, rerouted bool) {
	if ctx != nil && ctx.Err() != nil {
		return true, false
	}
	if rw != nil && rw.stale() {
		return false, true
	}
	if d <= 0 {
		return false, false
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	var qsCh, comboCh <-chan struct{}
	if rw != nil {
		qsCh, comboCh = rw.qsCh, rw.comboCh
	}
	select {
	case <-done:
		return true, false
	case <-qsCh:
		return false, true
	case <-comboCh:
		return false, true
	case <-timer.C:
		if ctx != nil && ctx.Err() != nil {
			return true, false
		}
		if rw != nil && rw.stale() {
			return false, true
		}
		return false, false
	}
}

// resolveQuickSlotModel selects the effective target model for a QuickSlot,
// enforcing both slot-level Disabled and per-model DisabledModels. When the
// selected index points at a disabled model, it advances circularly to the
// first enabled entry.
func resolveQuickSlotModel(qs *config.QuickSlot) (string, error) {
	if qs.Disabled {
		return "", fmt.Errorf("quickslot is disabled: %s", qs.Name)
	}
	models := qs.Models
	if len(models) == 0 {
		return "", fmt.Errorf("quickslot %s has no models", qs.Name)
	}
	idx := qs.SelectedIndex
	if idx < 0 || idx >= len(models) {
		idx = 0
	}
	for offset := 0; offset < len(models); offset++ {
		candidate := models[(idx+offset)%len(models)]
		if !slices.Contains(qs.DisabledModels, candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("quickslot %s has no enabled models", qs.Name)
}
