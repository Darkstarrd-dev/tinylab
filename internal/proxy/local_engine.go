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

// prepareLocalEngineColdStart relaxes a response that actually needs a
// start/switch. The deadline is bounded, not left open-ended; non-streaming
// clears it after EnsureReady, while streaming clears it after upstream headers.
func (h *Handler) prepareLocalEngineColdStart(w http.ResponseWriter, budget time.Duration) {
	if budget <= 0 {
		return
	}
	rc := http.NewResponseController(w)
	// Clear first so a short server WriteTimeout cannot win the race with the
	// cold-start budget, then install the finite budget.
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Now().Add(budget))
}

// clearLocalEngineColdStartWriteDeadline removes only the temporary deadline
// installed for a cold start. It is called after readiness succeeds (or once
// an upstream response exists), never for an ordinary unbound request.
func (h *Handler) clearLocalEngineColdStartWriteDeadline(w http.ResponseWriter) {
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
