// Package uibridge 提供 /api/ui/* REST 与 SSE 端点，供主控制台 Web UI 与
// internal/uibridge.Bridge 通信。对齐 /api/approvals/* 的纵深防线：
//  1. GET /api/ui/events、POST /api/ui/ack、POST /api/ui/state 显式拒绝携带
//     任意 Authorization 头（防止 AI/Bearer 客户端伪造前端连接或回执）；
//  2. 强制校验回环同源 Origin 与 Sec-Fetch-Site；
//  3. ack / state 更新必须携带属于当前活跃 SSE 连接的 clientId。
package uibridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	domainui "github.com/tinylab/tinylab/internal/uibridge"
)

const heartbeatInterval = 25 * time.Second

// Handler 处理 /api/ui/* 路由。
type Handler struct {
	bridge *domainui.Bridge
}

// NewHandler 创建 UI 桥接 HTTP 处理器。
func NewHandler(bridge *domainui.Bridge) *Handler {
	return &Handler{bridge: bridge}
}

// Register 在受保护的 /api 路由组（authMW 内）挂载 UI 控制桥接端点。
func (h *Handler) Register(r chi.Router) {
	r.Route("/ui", func(r chi.Router) {
		r.Get("/state", h.handleGetState)
		r.Group(func(r chi.Router) {
			r.Use(h.uiOnlyGuard)
			r.Get("/events", h.handleEvents)
			r.Post("/ack", h.handleAck)
			r.Post("/state", h.handleUpdateState)
		})
	})
}

// uiOnlyGuard 阻断携带 Authorization 头的请求并执行回环同源校验。
func (h *Handler) uiOnlyGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Authorization")) > 0 {
			writeJSONError(w, http.StatusForbidden, "authorization header is forbidden on UI bridge endpoints")
			return
		}
		if secFetch := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); secFetch != "" && secFetch != "same-origin" {
			writeJSONError(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if r.Method == http.MethodPost {
			if origin == "" || !isSameOriginLoopback(origin, r.Host) {
				writeJSONError(w, http.StatusForbidden, "missing or mismatched loopback origin")
				return
			}
		} else if origin != "" && !isSameOriginLoopback(origin, r.Host) {
			writeJSONError(w, http.StatusForbidden, "non-loopback or mismatched origin rejected")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isSameOriginLoopback(origin, reqHost string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if !isLoopbackHostname(u.Hostname()) {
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
	reqHostname, reqPort := splitHostPortDefault(reqHost, u.Scheme)
	if !isLoopbackHostname(reqHostname) {
		return false
	}
	return originPort == reqPort
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func splitHostPortDefault(hostport, scheme string) (string, string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	trimmed := strings.TrimPrefix(strings.TrimSuffix(hostport, "]"), "[")
	if scheme == "https" {
		return trimmed, "443"
	}
	return trimmed, "80"
}

func (h *Handler) handleGetState(w http.ResponseWriter, _ *http.Request) {
	if h.bridge == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "ui bridge not initialized")
		return
	}
	writeJSON(w, http.StatusOK, h.bridge.Snapshot())
}

func (h *Handler) handleEvents(w http.ResponseWriter, r *http.Request) {
	if h.bridge == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "ui bridge not initialized")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	// 豁免主服务默认 WriteTimeout，维持长连接稳定。
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	clientIDParam := strings.TrimSpace(r.URL.Query().Get("clientId"))
	hasPG := r.URL.Query().Get("hasPlayground") == "true" || r.URL.Query().Get("hasPlayground") == "1"
	page := strings.TrimSpace(r.URL.Query().Get("page"))
	subPage := strings.TrimSpace(r.URL.Query().Get("subPage"))

	clientID, ch, unsub := h.bridge.Subscribe(domainui.ClientInfo{
		ClientID: clientIDParam,
		Kind:     kind,
		State: domainui.UIState{
			Page:          page,
			SubPage:       subPage,
			OpenModals:    []string{},
			HasPlayground: hasPG,
		},
	})
	defer unsub()

	// 连接建立后立即下发服务端分配/确认的 clientId，供后续 ack 与 state 上报使用。
	if err := writeSSEEvent(w, "connected", map[string]any{
		"clientId": clientID,
	}); err != nil {
		return
	}
	flusher.Flush()

	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case cmd, open := <-ch:
			if !open {
				return
			}
			if err := writeSSEEvent(w, "command", cmd); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Handler) handleAck(w http.ResponseWriter, r *http.Request) {
	if h.bridge == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "ui bridge not initialized")
		return
	}
	var ack domainui.Ack
	if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	ack.ClientID = strings.TrimSpace(ack.ClientID)
	ack.CommandID = strings.TrimSpace(ack.CommandID)
	if ack.ClientID == "" || ack.CommandID == "" {
		writeJSONError(w, http.StatusBadRequest, "clientId and commandId are required")
		return
	}
	if !h.bridge.HasClient(ack.ClientID) {
		writeJSONError(w, http.StatusForbidden, "unknown or disconnected ui clientId")
		return
	}
	if err := h.bridge.AckCommand(ack.ClientID, ack); err != nil {
		if errors.Is(err, domainui.ErrInvalidClient) {
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleUpdateState(w http.ResponseWriter, r *http.Request) {
	if h.bridge == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "ui bridge not initialized")
		return
	}
	var body struct {
		ClientID string           `json:"clientId"`
		State    domainui.UIState `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	body.ClientID = strings.TrimSpace(body.ClientID)
	if body.ClientID == "" {
		writeJSONError(w, http.StatusBadRequest, "clientId is required")
		return
	}
	if !h.bridge.UpdateState(body.ClientID, body.State) {
		writeJSONError(w, http.StatusForbidden, "unknown or disconnected ui clientId")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeSSEEvent(w http.ResponseWriter, eventName string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, b)
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
