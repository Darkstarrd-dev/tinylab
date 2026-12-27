package proxy

import (
	"net/http"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/rotation"
)

const (
	localEnginePlaceholderKeyID       = "local-engine"
	defaultLocalEngineColdStartBudget = 2 * time.Minute
)

func (h *Handler) localEngineManaged(providerID string) bool {
	ensurer := h.getLocalEngineEnsurer()
	if ensurer == nil {
		return false
	}
	if binding, ok := ensurer.(LocalEngineBinding); ok {
		return binding.IsLocalEngineProvider(providerID)
	}
	// A directly injected custom ensurer explicitly opts into the hook. The
	// app's Manager additionally implements LocalEngineBinding for the
	// zero-work unbound-provider fast path.
	return true
}

// IsLocalEngineProvider reports whether providerID is currently bound to a
// managed local engine via LocalEngineBinding.
func (h *Handler) IsLocalEngineProvider(providerID string) bool {
	if h == nil || providerID == "" {
		return false
	}
	ensurer := h.getLocalEngineEnsurer()
	if ensurer == nil {
		return false
	}
	if binding, ok := ensurer.(LocalEngineBinding); ok {
		return binding.IsLocalEngineProvider(providerID)
	}
	return false
}

// SetLocalEngineModelRecorder installs the optional persistence callback used
// after successful managed local-engine calls. It is normally called during
// app composition, before the HTTP server starts serving requests.
func (h *Handler) SetLocalEngineModelRecorder(recorder LocalEngineModelRecorder) {
	h.localEngineModelRecorder = recorder
}

// localEngineColdStartBudget returns zero for an already-ready engine and a
// finite EnsureReady context budget only when this request needs a start/switch.
func (h *Handler) localEngineColdStartBudget(providerID, modelID string) time.Duration {
	budget := defaultLocalEngineColdStartBudget
	if cold, ok := h.getLocalEngineEnsurer().(LocalEngineColdStartBudget); ok {
		budget = cold.LocalEngineColdStartBudget(providerID, modelID)
	}
	return budget
}

// clearLocalEngineWriteDeadline is the explicit streaming exemption for the
// local-engine no-key response path. Non-streaming callers never invoke it;
// the ordinary streamResponse path has the same long-SSE exemption.
func clearLocalEngineWriteDeadline(w http.ResponseWriter) {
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
