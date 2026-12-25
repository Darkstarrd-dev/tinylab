package proxy

import (
	"fmt"
	"net/http"

	"github.com/tinylab/tinylab/internal/combo"
)

func (h *Handler) handleCombo(w http.ResponseWriter, r *http.Request, comboName string, bodyBytes []byte, parsed map[string]any, isStream bool, msgCount int, path string, entryFormat combo.EntryFormat, sessionKey string) {
	h.handleComboWatch(w, r, comboName, bodyBytes, parsed, isStream, msgCount, path, entryFormat, sessionKey, nil)
}

// handleComboWatch resolves and drives a combo request while watching rw for
// live QuickSlot/Combo modifications. Returns true when the caller should
// re-resolve from the top of handleProxy instead of continuing on stale targets.
func (h *Handler) handleComboWatch(w http.ResponseWriter, r *http.Request, comboName string, bodyBytes []byte, parsed map[string]any, isStream bool, msgCount int, path string, entryFormat combo.EntryFormat, sessionKey string, rw *routeWatch) bool {
	plan, err := h.comboRes.Resolve(comboName, entryFormat)
	if rw != nil && rw.stale() {
		return true
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	if plan == nil || len(plan.Targets) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("combo not found or empty: %s", comboName))
		return false
	}

	comboLabel := fmt.Sprintf("[combo:%s] ", comboName)
	switch plan.Strategy {
	case "fallback", "greedy-squirrel":
		lastReqID := ""
		for _, target := range plan.Targets {
			// Client canceled between targets: stop instead of burning the
			// next target's keys with a dead context (F-01).
			if r.Context().Err() != nil {
				return false
			}
			if rw != nil && rw.stale() {
				return true
			}
			outcome, id := h.forwardWithRetryWatch(w, r, target.ProviderID, target.Model, path, bodyBytes, parsed, isStream, msgCount, comboLabel, "", entryFormat, "", sessionKey, rw)
			switch outcome {
			case forwardRerouted:
				return true
			case forwardWritten, forwardAborted:
				return false
			}
			lastReqID = id
		}
		if r.Context().Err() != nil {
			return false
		}
		if rw != nil && rw.stale() {
			return true
		}
		writeProxyError(w, lastReqID, nil, http.StatusBadGateway, fmt.Sprintf("all keys exhausted for combo: %s", comboName))
		return false
	case "round-robin":
		target := plan.Targets[0]
		outcome, id := h.forwardWithRetryWatch(w, r, target.ProviderID, target.Model, path, bodyBytes, parsed, isStream, msgCount, comboLabel, "", entryFormat, "", sessionKey, rw)
		switch outcome {
		case forwardRerouted:
			return true
		case forwardWritten, forwardAborted:
			return false
		}
		if r.Context().Err() != nil {
			return false
		}
		if rw != nil && rw.stale() {
			return true
		}
		writeProxyError(w, id, nil, http.StatusBadGateway, fmt.Sprintf("all keys exhausted for combo: %s", comboName))
		return false
	default:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown combo strategy: %s", plan.Strategy))
		return false
	}
}
