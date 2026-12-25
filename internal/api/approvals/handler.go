// Package approvals 提供面向 Web UI 的高危操作审批专用端点（SSE + pending + resolve），
// 严格执行三道防 AI 自我批准防线：拒绝 Authorization 头、校验同源 Origin/Sec-Fetch-Site、
// 以及 ConstantTimeCompare 校验 128-bit uiConfirmNonce。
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
// 1. 显式拒绝携带 Authorization 头的请求（彻底隔离 Harness Bearer Token）。
// 2. 校验 Origin（若非空必须为回环地址）与 Sec-Fetch-Site（若非空必须为 same-origin）。
func (h *Handler) securityGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
			writeJSONError(w, http.StatusForbidden, "authorization header is forbidden on UI approval endpoints")
			return
		}
		if secFetch := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); secFetch != "" && secFetch != "same-origin" {
			writeJSONError(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !isLoopbackOrigin(origin) {
			writeJSONError(w, http.StatusForbidden, "non-loopback origin rejected")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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
