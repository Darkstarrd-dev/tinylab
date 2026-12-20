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

// RegisterMonkeycode mounts both monkeycode (CN) and monkeycodeintl (Intl) endpoints:
// manual API Key+signingSecret login, CDP browser login, balance, daily PoW check-in, and status.
func (h *Handler) RegisterMonkeycode(r chi.Router) {
	for _, p := range []string{"monkeycode", "monkeycodeintl"} {
		provider := p
		r.Post("/"+provider+"/login", func(w http.ResponseWriter, r *http.Request) {
			h.monkeycodeLogin(provider, w, r)
		})
		r.Post("/"+provider+"/login/browser", func(w http.ResponseWriter, r *http.Request) {
			h.monkeycodeBrowserLogin(provider, w, r)
		})
		r.Get("/"+provider+"/status", func(w http.ResponseWriter, r *http.Request) {
			h.monkeycodeStatus(provider, w, r)
		})
		r.Get("/"+provider+"/balance", h.monkeycodeBalance)
		r.Post("/"+provider+"/claim", h.monkeycodeClaim)
	}
}

func (h *Handler) monkeycodeLogin(provider string, w http.ResponseWriter, r *http.Request) {
	var req struct {
		APIKey        string `json:"apiKey"`
		SigningSecret string `json:"signingSecret"`
		SessionCookie string `json:"sessionCookie"`
		Nickname      string `json:"nickname"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if strings.TrimSpace(req.APIKey) == "" || strings.TrimSpace(req.SigningSecret) == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "apiKey and signingSecret required")
		return
	}
	accountID, reused, err := h.d.Manager.AddMonkeycodeAccount(provider, req.APIKey, req.SigningSecret, req.SessionCookie, req.Nickname)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "accountId": accountID, "reused": reused})
}

func (h *Handler) monkeycodeBrowserLogin(provider string, w http.ResponseWriter, r *http.Request) {
	id, credentialRef := corejethub.NewAccountID(provider)
	started, err := h.d.Manager.StartMonkeycodeBrowserLogin(context.Background(), provider)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := h.d.Manager.AddAccount(corejethub.Account{
		ID: id, Provider: provider, Nickname: id,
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
		return h.d.Manager.CompleteMonkeycodeBrowserLogin(provider, id, o.CredentialJSON)
	})
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "browser",
	})
}

func (h *Handler) monkeycodeStatus(provider string, w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts(provider)})
}

func (h *Handler) monkeycodeBalance(w http.ResponseWriter, r *http.Request) {
	accountID := r.URL.Query().Get("accountId")
	if accountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	balance, err := h.d.Manager.MonkeycodeBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"balance": balance})
}

func (h *Handler) monkeycodeClaim(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	outcome, err := h.d.Manager.ClaimMonkeycodeDaily(r.Context(), req.AccountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	// 真领到才强刷渠道级余额（ref 4bd15696 ①）。
	h.writeClaimOutcome(w, req.AccountID, outcome)
}
