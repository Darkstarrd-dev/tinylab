package jethub

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tinylab/tinylab/internal/api/apibase"
)

// RegisterQiniu mounts the Qiniu (七牛云 AI) endpoints:
// pasted API Key login + status (no balance/claim endpoint upstream).
func (h *Handler) RegisterQiniu(r chi.Router) {
	r.Post("/qiniu/login", h.qiniuLogin)
	r.Get("/qiniu/status", h.qiniuStatus)
}

// qiniuLogin POST /api/jethub/qiniu/login
// Body: { apiKey: string, nickname?: string }
func (h *Handler) qiniuLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		APIKey   string `json:"apiKey"`
		Nickname string `json:"nickname"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if strings.TrimSpace(req.APIKey) == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "apiKey required")
		return
	}
	accountID, reused, err := h.d.Manager.AddQiniuAccount(req.APIKey, req.Nickname)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "accountId": accountID, "reused": reused})
}

// qiniuStatus GET /api/jethub/qiniu/status
func (h *Handler) qiniuStatus(w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts("qiniu")})
}
