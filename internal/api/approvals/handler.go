// Package approvals 提供面向 Web UI 的高危操作审批专用端点（SSE + pending + resolve），
// 执行纵深防 AI 自我批准防线：
//  1. 拒绝携带任意 Authorization 头的请求（含多值/空首值绕过）；
//  2. 强制校验同源 Origin（POST /resolve 必传且 scheme/回环主机/端口与 r.Host 精确匹配）
//     与 Sec-Fetch-Site（若非空必须为 same-origin）；
//  3. 强制要求有效 tinylab_ui_session HttpOnly Cookie 或 WebView2 原生注入的 256-bit
//     X-UI-Approval-Token 令牌；
//  4. resolve 阶段由 Broker 通过 ConstantTimeCompare 校验 128-bit uiConfirmNonce。
package approvals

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
	"github.com/tinylab/tinylab/internal/approval"
)

const (
	// UISessionCookieName 是主控制台入口下发的 HttpOnly/SameSite=Strict UI 会话 Cookie 名。
	UISessionCookieName = "tinylab_ui_session"
	// UIApprovalTokenHeader 是桌面 WebView2 原生窗口注入的 256-bit 隔离令牌头名。
	UIApprovalTokenHeader = "X-UI-Approval-Token"
)

// Handler 处理 /api/approvals/* 请求。
type Handler struct {
	broker *approval.Broker
}

// NewHandler 创建 Web UI 审批处理器。
func NewHandler(broker *approval.Broker) *Handler {
	return &Handler{broker: broker}
}

// RegisterRoutes 在受保护的 /api 路由组下挂载审批端点。
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Route("/approvals", func(r chi.Router) {
		r.Use(h.securityGuard)
		r.Get("/events", h.handleEvents)
		r.Get("/pending", h.handlePending)
		r.Post("/{id}/resolve", h.handleResolve)
	})
}

// securityGuard 执行防 AI 自我批准的前置安全校验：
// 1. 显式拒绝携带任意 Authorization 头的请求（含多值头/空首值绕过）。
// 2. 校验 Sec-Fetch-Site（若非空必须为 same-origin）。
// 3. 校验 Origin：POST /resolve 强制要求非空且与 r.Host 同源回环端口一致；其他方法若非空亦严格校验。
// 4. 校验必须具备有效 WebView2 X-UI-Approval-Token 或有效 tinylab_ui_session Cookie。
func (h *Handler) securityGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Authorization")) > 0 {
			writeJSONError(w, http.StatusForbidden, "authorization header is forbidden on UI approval endpoints")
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

		// 若显式提供 X-UI-Approval-Token，则严格校验该原生窗口令牌（错误不降级）
		if rawTok := strings.TrimSpace(r.Header.Get(UIApprovalTokenHeader)); rawTok != "" {
			if !h.broker.ValidateWindowToken(rawTok) {
				writeJSONError(w, http.StatusForbidden, "invalid ui approval window token")
				return
			}
		} else {
			cookie, err := r.Cookie(UISessionCookieName)
			if err != nil || !h.broker.ValidateUISession(cookie.Value) {
				writeJSONError(w, http.StatusForbidden, "missing or invalid ui session")
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

// isSameOriginLoopback 严格校验 Origin 为 http/https 回环地址且端口与请求 Host 完全一致。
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
	// 处理无端口形式（如 "localhost" / "127.0.0.1" / "[::1]"）
	trimmed := strings.TrimPrefix(strings.TrimSuffix(hostport, "]"), "[")
	if scheme == "https" {
		return trimmed, "443"
	}
	return trimmed, "80"
}

func (h *Handler) handleEvents(w http.ResponseWriter, r *http.Request) {
	if h.broker == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "approval broker not initialized")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// 豁免主服务默认 300s WriteTimeout，保持审批长连接不被周期性掐断。
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}

	ch, unsub := h.broker.Subscribe()
	defer unsub()

	// 连接建立后立即推送当前全部 pending 快照（含 uiConfirmNonce）
	for _, req := range h.broker.PendingUI() {
		reqCopy := req
		if err := writeSSEEvent(w, "approval-required", approval.Event{
			Type:    "approval-required",
			Request: &reqCopy,
		}); err != nil {
			return
		}
	}
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if err := writeSSEEvent(w, "heartbeat", approval.Event{Type: "heartbeat"}); err != nil {
				return
			}
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			if err := writeSSEEvent(w, ev.Type, ev); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Handler) handlePending(w http.ResponseWriter, r *http.Request) {
	if h.broker == nil {
		writeJSON(w, http.StatusOK, map[string]any{"pending": []approval.UIRequest{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pending": h.broker.PendingUI(),
	})
}

type resolveBody struct {
	Approved bool   `json:"approved"`
	Nonce    string `json:"nonce"`
	Reason   string `json:"reason"`
}

func (h *Handler) handleResolve(w http.ResponseWriter, r *http.Request) {
	if h.broker == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "approval broker not initialized")
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing approval id")
		return
	}
	var body resolveBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	req, err := h.broker.Resolve(id, body.Approved, body.Nonce, body.Reason, true)
	if err != nil {
		switch {
		case errors.Is(err, approval.ErrInvalidNonce):
			writeJSONError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, approval.ErrNotFound):
			writeJSONError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, approval.ErrAlreadyResolved):
			writeJSONError(w, http.StatusConflict, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"request": req,
	})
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
