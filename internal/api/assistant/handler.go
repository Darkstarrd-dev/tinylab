// Package assistant provides the HTTP and SSE API endpoints for TinyLab's
// intelligent assistant foundation (/api/assistant/*), plus spritesheet
// serving (/api/assistant/sheet-*) shared with the Demo testbed.
package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/assistant"
	"github.com/tinylab/tinylab/internal/owner"
)

// maxRunRequestBodyBytes 限制 POST /api/assistant/runs 的最大请求体体积（24 MiB，容纳 4 张 5 MiB base64 图片 + JSON 开销）。
const maxRunRequestBodyBytes = 24 << 20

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
func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	reqOwner := owner.From(r.Context())
	var sessions []assistant.SessionSummary
	if lister, ok := eng.Sessions().(assistant.SessionOwnerLister); ok {
		sessions = lister.ListByOwner(reqOwner)
	} else {
		sessions = eng.Sessions().List()
	}
	if logs := eng.Logs(); logs != nil {
		for i := range sessions {
			sessions[i].HasFullLog = logs.HasFullLog(reqOwner, sessions[i].ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions,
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
	reqID := strings.TrimSpace(body.ID)
	reqOwner := owner.From(r.Context())
	if reqID != "" {
		if existing, found := eng.Sessions().Get(reqID); found {
			if existing.OwnerID != "" && reqOwner != "" && existing.OwnerID != reqOwner {
				apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
				return
			}
			writeJSON(w, http.StatusOK, sessionDetailOf(eng, reqOwner, existing))
			return
		}
	}
	sess := eng.Sessions().GetOrCreate(reqID)
	if sess.OwnerID == "" && reqOwner != "" {
		sess.OwnerID = reqOwner
	}
	eng.Sessions().Save(sess)
	writeJSON(w, http.StatusOK, sessionDetailOf(eng, reqOwner, sess))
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
	reqOwner := owner.From(r.Context())
	if sess.OwnerID != "" && reqOwner != "" && sess.OwnerID != reqOwner {
		apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, sessionDetailOf(eng, reqOwner, sess))
}

// deleteSession handles DELETE /api/assistant/sessions/{id}.
func (h *Handler) deleteSession(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	reqOwner := owner.From(r.Context())
	if existing, found := eng.Sessions().Get(id); found {
		if existing.OwnerID != "" && reqOwner != "" && existing.OwnerID != reqOwner {
			apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
			return
		}
	}
	deleted := eng.Sessions().Delete(id)
	if logs := eng.Logs(); logs != nil {
		logs.DeleteForOwner(reqOwner, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

// getSessionLog handles GET /api/assistant/sessions/{id}/log.
func (h *Handler) getSessionLog(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	reqOwner := owner.From(r.Context())
	slog, err := eng.GetSessionLog(reqOwner, id)
	if err != nil {
		if errors.Is(err, assistant.ErrSessionNotFound) || errors.Is(err, assistant.ErrSessionForbidden) {
			apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to load session log")
		return
	}
	resp := map[string]any{
		"sessionLog": slog,
		"partial":    slog.Partial,
	}
	fmtParam := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if fmtParam == "markdown" || fmtParam == "both" {
		md, _ := assistant.RenderSessionLogMarkdown(slog, assistant.DefaultMaxSessionLogBytes)
		resp["markdown"] = md
	}
	writeJSON(w, http.StatusOK, resp)
}

// saveSessionLog handles POST /api/assistant/sessions/{id}/log/save.
func (h *Handler) saveSessionLog(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	reqOwner := owner.From(r.Context())
	info, err := eng.SaveSessionLog(reqOwner, id)
	if err != nil {
		switch {
		case errors.Is(err, assistant.ErrSessionNotFound), errors.Is(err, assistant.ErrSessionForbidden):
			apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
		case errors.Is(err, assistant.ErrLogExportUnavailable):
			apibase.WriteAPIError(w, http.StatusServiceUnavailable, "session log export is unavailable")
		default:
			apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save session log")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"fileName":     info.FileName,
		"relativePath": info.RelativePath,
		"bytes":        info.Bytes,
		"partial":      info.Partial,
	})
}

// analyzeSession handles POST /api/assistant/sessions/{id}/analyze.
func (h *Handler) analyzeSession(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	reqOwner := owner.From(r.Context())
	var body struct {
		Model string `json:"model"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, "failed to read request body")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
		}
	}
	newSess, err := eng.CreateAnalysisSession(reqOwner, id, strings.TrimSpace(body.Model))
	if err != nil {
		if errors.Is(err, assistant.ErrSessionNotFound) || errors.Is(err, assistant.ErrSessionForbidden) {
			apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to create analysis session")
		return
	}
	writeJSON(w, http.StatusOK, sessionDetailOf(eng, reqOwner, newSess))
}

func sessionDetailOf(eng *assistant.Engine, reqOwner string, sess *assistant.Session) assistant.SessionDetail {
	domains := make([]string, 0, len(sess.ActiveDomains))
	for d, active := range sess.ActiveDomains {
		if active {
			domains = append(domains, d)
		}
	}
	attachedSourceID := ""
	if sess.AttachedContext != nil {
		attachedSourceID = sess.AttachedContext.SourceSessionID
	}
	hasFullLog := false
	if eng != nil && eng.Logs() != nil {
		hasFullLog = eng.Logs().HasFullLog(reqOwner, sess.ID)
	}
	return assistant.SessionDetail{
		SessionSummary: assistant.SessionSummary{
			ID:               sess.ID,
			Title:            sess.Title,
			Model:            sess.Model,
			Strategy:         sess.Strategy,
			Policy:           sess.Policy,
			AdvancedMode:     sess.AdvancedMode,
			HasFullLog:       hasFullLog,
			AttachedSourceID: attachedSourceID,
			FirstMessage:     assistant.SessionDisplayFirstMessage(sess),
			MessageCount:     len(sess.Messages),
			ActiveDomains:    domains,
			CreatedAt:        sess.CreatedAt,
			UpdatedAt:        sess.UpdatedAt,
		},
		AttachedContext: sess.AttachedContext.SummaryOnly(),
		Messages:        assistant.ToStoredMessages(sess.Messages),
	}
}

// getMedia handles GET /api/assistant/media/{mediaId} with strict UUID v4
// validation, owner-scoped IDOR check, and hardened response headers.
func (h *Handler) getMedia(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	mediaID := chi.URLParam(r, "mediaId")
	if !assistant.IsValidMediaUUID(mediaID) {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid media id")
		return
	}
	ownerID := owner.From(r.Context())
	if !eng.OwnsMedia(ownerID, mediaID) {
		apibase.WriteAPIError(w, http.StatusNotFound, "media not found")
		return
	}
	ms := eng.Media()
	if ms == nil {
		apibase.WriteAPIError(w, http.StatusNotFound, "media not found")
		return
	}
	data, mimeType, err := ms.FindFile(mediaID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusNotFound, "media not found")
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// startRun handles POST /api/assistant/runs and streams real-time assistant
// events over Server-Sent Events (text/event-stream).
func (h *Handler) startRun(w http.ResponseWriter, r *http.Request) {
	eng, ok := h.requireEngine(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRunRequestBodyBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			apibase.WriteAPIError(w, http.StatusRequestEntityTooLarge, "request body exceeds 24 MiB limit")
			return
		}
		apibase.WriteAPIError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var req assistant.RunRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// 原始 JSON body 解析后立即释放引用，避免 SSE/审批期间滞留大内存。
	rawBody = nil
	req.Model = strings.TrimSpace(req.Model)
	req.Message = strings.TrimSpace(req.Message)
	req.OwnerID = owner.From(r.Context())
	sessionID := req.SessionID
	if req.Model == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "model is required")
		return
	}
	if req.Message == "" && len(req.Images) == 0 {
		apibase.WriteAPIError(w, http.StatusBadRequest, "message or images is required")
		return
	}
	// 在开启 SSE 200 响应头之前完成单次图片四重校验与解码，并立刻清掉 req.Images。
	if len(req.Images) > 0 {
		if eng.Media() == nil {
			apibase.WriteAPIError(w, http.StatusServiceUnavailable, "assistant media store is not configured")
			return
		}
		decoded, err := assistant.ValidateAndDecodeImages(req.Images)
		if err != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		req.DecodedImages = decoded
		req.Images = nil
	}
	if req.SessionID != "" && req.OwnerID != "" {
		if existing, found := eng.Sessions().Get(req.SessionID); found && existing.OwnerID != "" && existing.OwnerID != req.OwnerID {
			apibase.WriteAPIError(w, http.StatusNotFound, "session not found")
			return
		}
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

	_, err = eng.Run(r.Context(), req, func(ev assistant.Event) {
		raw, mErr := json.Marshal(ev)
		if mErr != nil {
			return
		}
		writeSSE(string(ev.Type), raw)
	})
		if err != nil {
			if errors.Is(err, assistant.ErrSessionBusy) {
				ev := assistant.Event{
					Type:      assistant.EventError,
					SessionID: sessionID,
					Timestamp: time.Now().UnixMilli(),
					Data:      map[string]any{"code": "SESSION_BUSY", "message": err.Error()},
				}
				raw, _ := json.Marshal(ev)
				writeSSE(string(ev.Type), raw)
			} else if errors.Is(err, assistant.ErrInvalidMedia) || errors.Is(err, assistant.ErrSessionForbidden) {
				ev := assistant.Event{
					Type:      assistant.EventError,
					SessionID: sessionID,
					Timestamp: time.Now().UnixMilli(),
					Data:      map[string]any{"code": "RUN_REJECTED", "message": err.Error()},
				}
				raw, _ := json.Marshal(ev)
				writeSSE(string(ev.Type), raw)
			}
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
