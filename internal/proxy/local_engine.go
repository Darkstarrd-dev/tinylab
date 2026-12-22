package proxy

import (
	"net/http"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/rotation"
)

const (
	localEnginePlaceholderKeyID            = "local-engine"
	defaultLocalEngineColdStartWriteBudget = 2 * time.Minute
)

func (h *Handler) localEngineManaged(providerID string) bool {
	if h.localEngineEnsurer == nil {
		return false
	}
	if binding, ok := h.localEngineEnsurer.(LocalEngineBinding); ok {
		return binding.IsLocalEngineProvider(providerID)
	}
	// A directly injected custom ensurer explicitly opts into the hook. The
	// app's Manager additionally implements LocalEngineBinding for the
	// zero-work unbound-provider fast path.
	return true
}

// localEngineColdStartBudget returns zero for an already-ready engine and a
// finite budget only when this request actually needs a start/switch.
func (h *Handler) localEngineColdStartBudget(providerID, modelID string) time.Duration {
	budget := defaultLocalEngineColdStartWriteBudget
	if cold, ok := h.localEngineEnsurer.(LocalEngineColdStartBudget); ok {
		budget = cold.LocalEngineColdStartBudget(providerID, modelID)
	}
	return budget
}

// localEngineColdStartDeadline records the original server deadline separately
// from the temporary cold-start deadline. The state is per forwardWithRetry
// call, so concurrent requests never share restoration state.
type localEngineColdStartDeadline struct {
	original time.Time
	active   bool
}

// prepareLocalEngineColdStart relaxes a response that actually needs a
// start/switch. The deadline is bounded, not left open-ended. The returned
// state lets callers restore the original server deadline for non-streaming
// responses, while streaming retains its explicit WriteTimeout exemption.
func (h *Handler) prepareLocalEngineColdStart(w http.ResponseWriter, budget time.Duration) *localEngineColdStartDeadline {
	if budget <= 0 {
		return nil
	}
	state := &localEngineColdStartDeadline{original: h.originalServerWriteDeadline(), active: true}
	rc := http.NewResponseController(w)
	// Clear first so a short server WriteTimeout cannot win the race with the
	// cold-start budget, then install the finite budget.
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Now().Add(budget))
	return state
}

// originalServerWriteDeadline captures the absolute deadline derived from the
// current http.Server WriteTimeout before the cold-start override is installed.
func (h *Handler) originalServerWriteDeadline() time.Time {
	sec := h.serverWriteTimeoutSec.Load()
	if sec <= 0 {
		return time.Time{}
	}
	return time.Now().Add(time.Duration(sec) * time.Second)
}

// restoreLocalEngineColdStartWriteDeadline restores the original server
// deadline after a temporary cold-start deadline is no longer needed.
func (h *Handler) restoreLocalEngineColdStartWriteDeadline(w http.ResponseWriter, state *localEngineColdStartDeadline) {
	if state == nil || !state.active {
		return
	}
	state.active = false
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(state.original)
	}
}

// clearLocalEngineColdStartWriteDeadline is the streaming exemption path. It
// deliberately clears the deadline instead of restoring it for established SSE
// responses; non-streaming callers must use restoreLocalEngineColdStartWriteDeadline.
func (h *Handler) clearLocalEngineColdStartWriteDeadline(w http.ResponseWriter, state *localEngineColdStartDeadline) {
	if state != nil {
		state.active = false
	}
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}
}

func localEnginePlaceholder(provider config.Provider) *rotation.SelectedKey {
	key := config.Key{ID: localEnginePlaceholderKeyID, Name: "local", IsActive: true, Priority: 1}
	return &rotation.SelectedKey{Provider: provider, Key: key, KeyName: key.Name}
}

func localEngineNeedsPlaceholder(provider config.Provider) bool {
	if !provider.IsActive {
		return false
	}
	for _, key := range provider.Keys {
		if key.IsActive {
			return false
		}
	}
	return true
}

func isLocalEnginePlaceholder(sel *rotation.SelectedKey) bool {
	return sel != nil && sel.Key.ID == localEnginePlaceholderKeyID && sel.Key.Key == ""
}
