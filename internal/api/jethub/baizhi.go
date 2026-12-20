package jethub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tinylab/tinylab/internal/api/apibase"
	corejethub "github.com/tinylab/tinylab/internal/jethub"
)

// RegisterBaizhi mounts the BaiZhiCloud (百智云) endpoints:
// pasted API Key (+ optional sessionCookie) login, CDP browser login,
// balance, daily PoW check-in, and status.
func (h *Handler) RegisterBaizhi(r chi.Router) {
	r.Post("/baizhi/login", h.baizhiLogin)
	r.Post("/baizhi/login/browser", h.baizhiBrowserLogin)
	r.Get("/baizhi/status", h.baizhiStatus)
	r.Get("/baizhi/balance", h.baizhiBalance)
	r.Post("/baizhi/claim", h.baizhiClaim)
}

// baizhiLogin POST /api/jethub/baizhi/login
// Body: { apiKey: string, sessionCookie?: string, nickname?: string }
func (h *Handler) baizhiLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		APIKey        string `json:"apiKey"`
		SessionCookie string `json:"sessionCookie"`
		Nickname      string `json:"nickname"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if strings.TrimSpace(req.APIKey) == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "apiKey required")
		return
	}
	accountID, reused, err := h.d.Manager.AddBaizhiAccount(req.APIKey, req.SessionCookie, req.Nickname)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "accountId": accountID, "reused": reused})
}

// baizhiBrowserLogin POST /api/jethub/baizhi/login/browser
// 启动独立 profile 浏览器捕获百智云控制台双 Cookie 并自动换取 sk- API Key。
func (h *Handler) baizhiBrowserLogin(w http.ResponseWriter, r *http.Request) {
	id, credentialRef := corejethub.NewAccountID("baizhi")
	started, err := h.d.Manager.StartBaizhiBrowserLogin(context.Background())
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := h.d.Manager.AddAccount(corejethub.Account{
		ID: id, Provider: "baizhi", Nickname: id,
		Enabled: true, CredentialRef: credentialRef,
		CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		started.Close()
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	loginID := corejethub.NewLoginSessionID()
	sess := &corejethub.LoginSession{Started: started, Account: id, Manager: h.d.Manager}
	corejethub.RegisterLoginSession(loginID, sess)
	go corejethub.SettleAndCleanup(sess, func(o corejethub.LoginOutcome) error {
		return h.d.Manager.CompleteBaizhiBrowserLogin(id, o.CredentialJSON)
	})
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "browser",
	})
}

// baizhiStatus GET /api/jethub/baizhi/status
func (h *Handler) baizhiStatus(w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts("baizhi")})
}

// baizhiBalance GET /api/jethub/baizhi/balance?accountId=...
func (h *Handler) baizhiBalance(w http.ResponseWriter, r *http.Request) {
	accountID := r.URL.Query().Get("accountId")
	if accountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	balance, err := h.d.Manager.BaizhiBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"balance": balance})
}

// baizhiClaim POST /api/jethub/baizhi/claim
func (h *Handler) baizhiClaim(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	outcome, err := h.d.Manager.ClaimBaizhiDaily(r.Context(), req.AccountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	// 真领到才强刷渠道级余额（ref 4bd15696 ①）。
	h.writeClaimOutcome(w, req.AccountID, outcome)
}
