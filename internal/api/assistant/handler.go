// Package assistant provides the HTTP and SSE API endpoints for TinyLab's
// intelligent assistant foundation (/api/assistant/*), plus spritesheet
// serving (/api/assistant/sheet-*) shared with the Demo testbed.
package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/assistant"
)

// Handler serves /api/assistant/* REST and SSE routes.
type Handler struct {
	mu     sync.RWMutex
	d      *apibase.Deps
	engine *assistant.Engine
}

// NewHandler constructs a Handler for the intelligent assistant API.
func NewHandler(d *apibase.Deps, engine *assistant.Engine) *Handler {
	return &Handler{d: d, engine: engine}
}

// SetDeps updates shared API dependencies (used by sheet.go).
func (h *Handler) SetDeps(d *apibase.Deps) {
	h.mu.Lock()
	h.d = d
	h.mu.Unlock()
}

// SetEngine wires or hot-replaces the underlying assistant Engine.
func (h *Handler) SetEngine(engine *assistant.Engine) {
	h.mu.Lock()
	h.engine = engine
	h.mu.Unlock()
}

// Engine returns the currently wired assistant Engine (may be nil in minimal tests).
func (h *Handler) Engine() *assistant.Engine {
	h.mu.RLock()
	eng := h.engine
	h.mu.RUnlock()
	return eng
}

func (h *Handler) requireEngine(w http.ResponseWriter) (*assistant.Engine, bool) {
	eng := h.Engine()
	if eng == nil {
		apibase.WriteAPIError(w, http.StatusServiceUnavailable, "assistant engine is not wired")
		return nil, false
	}
	return eng, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// getCapabilities handles GET /api/assistant/capabilities.
func (h *Handler) getCapabilities(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	snap := eng.Capabilities(r.Context())
	writeJSON(w, http.StatusOK, snap)
}

// listSessions handles GET /api/assistant/sessions.
func (h *Handler) listSessions(w http.ResponseWriter, _ *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": eng.Sessions().List(),
	})
}

// createSession handles POST /api/assistant/sessions.
func (h *Handler) createSession(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	sess := eng.Sessions().GetOrCreate(strings.TrimSpace(body.ID))
	writeJSON(w, http.StatusOK, sessionDetailOf(sess))
}

// getSession handles GET /api/assistant/sessions/{id}.
func (h *Handler) getSession(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	sess, found := eng.Sessions().Get(id)
	if !found {
		apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, sessionDetailOf(sess))
}

// deleteSession handles DELETE /api/assistant/sessions/{id}.
func (h *Handler) deleteSession(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	deleted := eng.Sessions().Delete(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

func sessionDetailOf(sess *assistant.Session) assistant.SessionDetail {
	domains := make([]string, 0, len(sess.ActiveDomains))
	for d, active := range sess.ActiveDomains {
		if active {
			domains = append(domains, d)
		}
	}
	return assistant.SessionDetail{
		SessionSummary: assistant.SessionSummary{
			ID:            sess.ID,
			Model:         sess.Model,
			Strategy:      sess.Strategy,
			Policy:        sess.Policy,
			MessageCount:  len(sess.Messages),
			ActiveDomains: domains,
			CreatedAt:     sess.CreatedAt,
			UpdatedAt:     sess.UpdatedAt,
		},
		Messages: sess.Messages,
	}
}

// startRun handles POST /api/assistant/runs and streams real-time assistant
// events over Server-Sent Events (text/event-stream).
func (h *Handler) startRun(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	var req assistant.RunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Model = strings.TrimSpace(req.Model)
	req.Message = strings.TrimSpace(req.Message)
	if req.Model == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "model is required")
		return
	}
	if req.Message == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "message is required")
		return
	}

	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	// Exempt long-running tool loops & interactive approval waits from WriteTimeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var writeMu sync.Mutex
	closed := false
	writeSSE := func(eventType string, payload []byte) {
		writeMu.Lock()
		defer writeMu.Unlock()
		if closed {
			return
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, payload)
		flusher.Flush()
	}

	// Keepalive ticker keeps proxy/browser connections alive during human approval waits.
	stopKeepalive := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopKeepalive:
				return
			case <-r.Context().Done():
				return
			case <-ticker.C:
				writeMu.Lock()
				if !closed {
					_, _ = fmt.Fprint(w, ": keepalive\n\n")
					flusher.Flush()
				}
				writeMu.Unlock()
			}
		}
	}()
	defer func() {
		close(stopKeepalive)
		writeMu.Lock()
		closed = true
		writeMu.Unlock()
	}()

	_, err := eng.Run(r.Context(), req, func(ev assistant.Event) {
		raw, mErr := json.Marshal(ev)
		if mErr != nil {
			return
		}
		writeSSE(string(ev.Type), raw)
	})
	if err != nil && errors.Is(err, assistant.ErrSessionBusy) {
		ev := assistant.Event{
			Type:      assistant.EventError,
			SessionID: req.SessionID,
			Timestamp: time.Now().UnixMilli(),
			Data:      map[string]any{"code": "SESSION_BUSY", "message": err.Error()},
		}
		raw, _ := json.Marshal(ev)
		writeSSE(string(ev.Type), raw)
	}
}

// resolveApproval handles POST /api/assistant/runs/{runId}/approvals/{approvalId}.
func (h *Handler) resolveApproval(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	runID := chi.URLParam(r, "runId")
	approvalID := chi.URLParam(r, "approvalId")

	var body struct {
		Approved bool   `json:"approved"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := eng.ResolveApproval(runID, approvalID, body.Approved, body.Reason); err != nil {
		if errors.Is(err, assistant.ErrApprovalNotFound) {
			apibase.WriteAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"runId":      runID,
		"approvalId": approvalID,
		"approved":   body.Approved,
	})
}

// cancelRun handles POST /api/assistant/runs/{runId}/cancel.
func (h *Handler) cancelRun(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	runID := chi.URLParam(r, "runId")
	if err := eng.CancelRun(runID); err != nil {
		if errors.Is(err, assistant.ErrRunNotFound) {
			apibase.WriteAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "runId": runID})
}
