// Package uibridge 提供 /api/ui/* REST 与 SSE 端点，供主控制台 Web UI 与
// internal/uibridge.Bridge 通信。严格对齐 /api/approvals/* 的纵深防线：
//  1. 所有 /api/ui/* 端点（含 GET /api/ui/state）均拒绝携带任意 Authorization 头；
//  2. 强制校验回环同源 Origin 与 Sec-Fetch-Site；
//  3. 强制要求有效 tinylab_ui_session HttpOnly Cookie 或 WebView2 原生 256-bit
//     X-UI-Approval-Token；
//  4. 彻底忽略外部传入的 clientId 与 kind 查询参数（服务端恒签发随机 clientId，
//     仅当通过 X-UI-Approval-Token 校验时赋予 webview 优先级，否则恒为 browser）；
//  5. GET /api/ui/state 响应脱敏移除所有 clientId；
//  6. ack / state 更新必须携带属于当前活跃 SSE 连接的 clientId。
package uibridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/approvals"
	"github.com/tinylab/tinylab/internal/approval"
	domainui "github.com/tinylab/tinylab/internal/uibridge"
)

const heartbeatInterval = 25 * time.Second

// Handler 处理 /api/ui/* 路由。
type Handler struct {
	bridge *domainui.Bridge
	broker *approval.Broker
}

// NewHandler 创建 UI 桥接 HTTP 处理器，注入共享的 approval.Broker 以统一校验
// tinylab_ui_session Cookie 与 WebView2 X-UI-Approval-Token。
func NewHandler(bridge *domainui.Bridge, broker *approval.Broker) *Handler {
	return &Handler{bridge: bridge, broker: broker}
}

// Register 在受保护的 /api 路由组（authMW 内）挂载 UI 控制桥接端点。
func (h *Handler) Register(r chi.Router) {
	r.Route("/ui", func(r chi.Router) {
		r.Use(h.uiOnlyGuard)
		r.Get("/state", h.handleGetState)
		r.Get("/events", h.handleEvents)
		r.Post("/ack", h.handleAck)
		r.Post("/state", h.handleUpdateState)
	})
}

type authContextKey struct{}

// uiOnlyGuard 执行防 AI 伪造前端连接/回执的纵深安全校验（与 /api/approvals/* 同源）。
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

		if h.broker == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "approval broker not initialized")
			return
		}

		// 仅当显式携带并通过校验的 WebView2 X-UI-Approval-Token 时才赋予 webview 身份；
		// 令牌错误一律 fail-closed，绝不降级。
		verifiedWebView := false
		if rawTok := strings.TrimSpace(r.Header.Get(approvals.UIApprovalTokenHeader)); rawTok != "" {
			if !h.broker.ValidateWindowToken(rawTok) {
				writeJSONError(w, http.StatusForbidden, "invalid ui approval window token")
				return
			}
			verifiedWebView = true
		} else {
			cookie, err := r.Cookie(approvals.UISessionCookieName)
			if err != nil || !h.broker.ValidateUISession(cookie.Value) {
				writeJSONError(w, http.StatusForbidden, "missing or invalid ui session")
				return
			}
		}

		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, verifiedWebView))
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

// handleGetState 返回脱敏后的 UI 桥接状态快照，绝不暴露任何 clientId。
func (h *Handler) handleGetState(w http.ResponseWriter, _ *http.Request) {
	if h.bridge == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "ui bridge not initialized")
		return
	}
	snap := h.bridge.Snapshot()
	if snap.Primary == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"activeClients": snap.ActiveClients,
			"primaryKind":   "",
			"page":          "",
			"subPage":       "",
			"openModals":    []string{},
			"hasPlayground": false,
			"primary":       nil,
		})
		return
	}
	openModals := snap.Primary.State.OpenModals
	if openModals == nil {
		openModals = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"activeClients": snap.ActiveClients,
		"primaryKind":   snap.Primary.Kind,
		"page":          snap.Primary.State.Page,
		"subPage":       snap.Primary.State.SubPage,
		"openModals":    openModals,
		"hasPlayground": snap.Primary.State.HasPlayground,
		"primary": map[string]any{
			"kind":          snap.Primary.Kind,
			"connectedAt":   snap.Primary.ConnectedAt,
			"lastActiveAt":  snap.Primary.LastActiveAt,
			"page":          snap.Primary.State.Page,
			"subPage":       snap.Primary.State.SubPage,
			"openModals":    openModals,
			"hasPlayground": snap.Primary.State.HasPlayground,
		},
	})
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

	// 彻底禁止外部通过 query 参数伪造 clientId（防顶号 DoS）或 kind=webview（防抢占主控优先级）。
	kind := domainui.ClientKindBrowser
	if isWV, _ := r.Context().Value(authContextKey{}).(bool); isWV {
		kind = domainui.ClientKindWebView
	}
	hasPG := r.URL.Query().Get("hasPlayground") == "true" || r.URL.Query().Get("hasPlayground") == "1"
	page := strings.TrimSpace(r.URL.Query().Get("page"))
	subPage := strings.TrimSpace(r.URL.Query().Get("subPage"))

	clientID, ch, unsub := h.bridge.Subscribe(domainui.ClientInfo{
		ClientID: "", // 强制由服务端生成不可预测随机 ID
		Kind:     kind,
		State: domainui.UIState{
			Page:          page,
			SubPage:       subPage,
			OpenModals:    []string{},
			HasPlayground: hasPG,
		},
	})
	defer unsub()

	// 连接建立后立即通过 ready 事件下发服务端分配的 clientId 与权威 kind。
	if err := writeSSEEvent(w, "ready", map[string]any{
		"clientId": clientID,
		"kind":     kind,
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
