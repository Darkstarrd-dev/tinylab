package sse

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	uiSessionCookieName   = "tinylab_ui_session"
	uiApprovalTokenHeader = "X-UI-Approval-Token"
)

// PetEventSource abstracts desktop pet SSE snapshots so sse stays decoupled.
type PetEventSource interface {
	SnapshotJSON() ([]byte, error)
	SubscribeJSON() (<-chan []byte, func())
}

// ApprovalSSEFrame is a single marshalled approval SSE frame.
type ApprovalSSEFrame struct {
	Event string
	Data  []byte
}

// ApprovalEventSource abstracts the approval broker for the UI-guarded
// approvals topic on /api/events.
type ApprovalEventSource interface {
	ValidateWindowToken(token string) bool
	ValidateUISession(sessionID string) bool
	PendingFrames() []ApprovalSSEFrame
	SubscribeFrames() (<-chan ApprovalSSEFrame, func())
}

// streamMultiplexedEvents multiplexes multiple UI event topics (monitor, pet,
// console, approvals) over a single HTTP/1.1 SSE connection to avoid exhausting
// browser per-origin 6-connection limits.
//
// Query: ?topics=monitor,pet,console,approvals (defaults to monitor).
// Security: the approvals topic enforces the exact same UI-only guard as
// /api/approvals/events (no Authorization header, same-origin loopback checks,
// valid tinylab_ui_session Cookie or X-UI-Approval-Token) so uiConfirmNonce is
// never exposed to non-UI callers.
func (h *Handler) streamMultiplexedEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeMuxAPIError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	topics := parseMuxTopics(r.URL.Query().Get("topics"))

	// Enforce UI-only guard before allowing approvals topic.
	if topics["approvals"] {
		if !checkApprovalUIGuard(r, h.approvalSource) {
			if len(topics) == 1 {
				writeMuxAPIError(w, http.StatusForbidden, "approvals topic requires valid UI session")
				return
			}
			delete(topics, "approvals")
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}

	writeFrame := func(eventName string, payload []byte) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// Nil channels block forever in select when a topic is inactive.
	var (
		usageCh    <-chan any
		inflightCh <-chan any
		reqCh      <-chan any
		petCh      <-chan []byte
		consoleCh  <-chan string
		approvalCh <-chan ApprovalSSEFrame
		monitorSeq uint64
	)

	// 1. monitor topic
	if topics["monitor"] && h.d != nil && h.d.ProxyHandler != nil &&
		h.d.ProxyHandler.UsageUpdates != nil &&
		h.d.ProxyHandler.InflightUpdates != nil &&
		h.d.ProxyHandler.RequestUpdates != nil {

		if !writeFrame("monitor:connected", []byte(`{"type":"connected"}`)) {
			return
		}
		for _, frame := range h.inflightStartFrames(&monitorSeq) {
			if !writeFrame("monitor:event", frame) {
				return
			}
		}
		var unsubUsage, unsubInflight, unsubReq func()
		usageCh, unsubUsage = h.d.ProxyHandler.UsageUpdates.Subscribe()
		inflightCh, unsubInflight = h.d.ProxyHandler.InflightUpdates.Subscribe()
		reqCh, unsubReq = h.d.ProxyHandler.RequestUpdates.Subscribe()
		defer unsubUsage()
		defer unsubInflight()
		defer unsubReq()
	}

	// 2. pet topic
	if topics["pet"] && h.petSource != nil {
		var unsubPet func()
		petCh, unsubPet = h.petSource.SubscribeJSON()
		defer unsubPet()
		if raw, err := h.petSource.SnapshotJSON(); err == nil && len(raw) > 0 {
			if !writeFrame("pet:state", raw) {
				return
			}
		}
	}

	// 3. console topic
	if topics["console"] && h.d != nil && h.d.Logger != nil {
		for _, line := range h.d.Logger.AllLines() {
			payload, err := json.Marshal(map[string]any{"type": "line", "line": line, "backlog": true})
			if err != nil {
				continue
			}
			if !writeFrame("console:line", payload) {
				return
			}
		}
		ch := h.d.Logger.Subscribe()
		consoleCh = ch
		defer h.d.Logger.Unsubscribe(ch)
	}

	// 4. approvals topic (UI-only guarded above)
	if topics["approvals"] && h.approvalSource != nil {
		var unsubApproval func()
		approvalCh, unsubApproval = h.approvalSource.SubscribeFrames()
		defer unsubApproval()
		for _, f := range h.approvalSource.PendingFrames() {
			if !writeFrame("approvals:"+f.Event, f.Data) {
				return
			}
		}
	}

	// Flush a comment so EventSource.onopen fires immediately even with empty backlogs.
	if _, err := fmt.Fprint(w, ": ready\n\n"); err != nil {
		return
	}
	flusher.Flush()

	ctx := r.Context()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case _, open := <-usageCh:
			if !open {
				usageCh = nil
				continue
			}
			monitorSeq++
			frame := fmt.Sprintf(`{"type":"usage-updated","version":%d}`, monitorSeq)
			if !writeFrame("monitor:event", []byte(frame)) {
				return
			}
		case _, open := <-inflightCh:
			if !open {
				inflightCh = nil
				continue
			}
			monitorSeq++
			frame := fmt.Sprintf(`{"type":"key-inflight","version":%d}`, monitorSeq)
			if !writeFrame("monitor:event", []byte(frame)) {
				return
			}
		case ev, open := <-reqCh:
			if !open {
				reqCh = nil
				continue
			}
			monitorSeq++
			if payload, ok := marshalProxyRequestEvent(ev, monitorSeq); ok {
				if !writeFrame("monitor:event", payload) {
					return
				}
			} else {
				monitorSeq--
			}
		case raw, open := <-petCh:
			if !open {
				petCh = nil
				continue
			}
			if len(raw) > 0 && !writeFrame("pet:state", raw) {
				return
			}
		case line, open := <-consoleCh:
			if !open {
				consoleCh = nil
				continue
			}
			payload, err := json.Marshal(map[string]string{"type": "line", "line": line})
			if err != nil {
				continue
			}
			if !writeFrame("console:line", payload) {
				return
			}
		case f, open := <-approvalCh:
			if !open {
				approvalCh = nil
				continue
			}
			if !writeFrame("approvals:"+f.Event, f.Data) {
				return
			}
		}
	}
}

func parseMuxTopics(raw string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		t := strings.ToLower(strings.TrimSpace(part))
		switch t {
		case "monitor", "pet", "console", "approvals":
			out[t] = true
		}
	}
	if len(out) == 0 {
		out["monitor"] = true
	}
	return out
}

// checkApprovalUIGuard mirrors internal/api/approvals.Handler.securityGuard
// for GET SSE streams so the approvals topic on /api/events enforces identical
// anti-self-approval isolation.
func checkApprovalUIGuard(r *http.Request, src ApprovalEventSource) bool {
	if src == nil {
		return false
	}
	if len(r.Header.Values("Authorization")) > 0 {
		return false
	}
	if secFetch := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); secFetch != "" && secFetch != "same-origin" {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !isSameOriginLoopbackMux(origin, r.Host) {
		return false
	}
	if rawTok := strings.TrimSpace(r.Header.Get(uiApprovalTokenHeader)); rawTok != "" {
		return src.ValidateWindowToken(rawTok)
	}
	cookie, err := r.Cookie(uiSessionCookieName)
	if err != nil {
		return false
	}
	return src.ValidateUISession(cookie.Value)
}

func isSameOriginLoopbackMux(origin, reqHost string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if !isLoopbackHostMux(u.Hostname()) {
		return false
	}
	originPort := u.Port()
	if originPort == "" {
		if u.Scheme == "https" {
			originPort = "443"
		} else {
			originPort = "80"
		}
	}
	reqHost = strings.TrimSpace(reqHost)
	if reqHost == "" {
		return false
	}
	reqHostname, reqPort := splitHostPortMux(reqHost, u.Scheme)
	if !isLoopbackHostMux(reqHostname) {
		return false
	}
	return originPort == reqPort
}

func isLoopbackHostMux(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func splitHostPortMux(hostport, scheme string) (string, string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	trimmed := strings.TrimPrefix(strings.TrimSuffix(hostport, "]"), "[")
	if scheme == "https" {
		return trimmed, "443"
	}
	return trimmed, "80"
}
