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

// RegisterMagicrew mounts both magicrew (超级麦吉 CN) and magicrewintl (MagiCrew Intl) endpoints:
// manual JWT+orgCode login, CDP browser login, refresh, balance, daily login-gift, onboarding, status.
func (h *Handler) RegisterMagicrew(r chi.Router) {
	for _, p := range []string{"magicrew", "magicrewintl"} {
		provider := p
		r.Post("/"+provider+"/login", func(w http.ResponseWriter, r *http.Request) {
			h.magicrewLogin(provider, w, r)
		})
		r.Post("/"+provider+"/login/browser", func(w http.ResponseWriter, r *http.Request) {
			h.magicrewBrowserLogin(provider, w, r)
		})
		r.Get("/"+provider+"/status", func(w http.ResponseWriter, r *http.Request) {
			h.magicrewStatus(provider, w, r)
		})
		r.Get("/"+provider+"/balance", h.magicrewBalance)
		r.Post("/"+provider+"/claim", h.magicrewClaim)
		r.Post("/"+provider+"/refresh", h.magicrewRefresh)
	}
	// 国内站新人引导任务独立端点（国际站恒空，不渲染按钮）
	r.Post("/magicrew/onboarding/claim", h.magicrewOnboardingClaim)
}

func (h *Handler) magicrewLogin(provider string, w http.ResponseWriter, r *http.Request) {
	var req struct {
		JWT              string `json:"jwt"`
		OrganizationCode string `json:"organizationCode"`
		Nickname         string `json:"nickname"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if strings.TrimSpace(req.JWT) == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "jwt required")
		return
	}
	accountID, reused, err := h.d.Manager.AddMagicrewAccount(provider, req.JWT, req.OrganizationCode, req.Nickname)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "accountId": accountID, "reused": reused})
}

func (h *Handler) magicrewBrowserLogin(provider string, w http.ResponseWriter, r *http.Request) {
	id, credentialRef := corejethub.NewAccountID(provider)
	started, err := h.d.Manager.StartMagicrewBrowserLogin(context.Background(), provider)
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
		return h.d.Manager.CompleteMagicrewBrowserLogin(provider, id, o.CredentialJSON, o.ExpiresAt, o.Refreshable)
	})
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "browser",
	})
}

func (h *Handler) magicrewStatus(provider string, w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts(provider)})
}

func (h *Handler) magicrewBalance(w http.ResponseWriter, r *http.Request) {
	accountID := r.URL.Query().Get("accountId")
	if accountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	balance, err := h.d.Manager.MagicrewBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"balance": balance})
}

func (h *Handler) magicrewClaim(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	outcome, err := h.d.Manager.ClaimMagicrewDaily(r.Context(), req.AccountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	// 真领到才强刷渠道级余额（ref 4bd15696 ①）。
	h.writeClaimOutcome(w, req.AccountID, outcome)
}

func (h *Handler) magicrewRefresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	if err := h.d.Manager.RefreshMagicrewAccount(r.Context(), req.AccountID); err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) magicrewOnboardingClaim(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	result, err := h.d.Manager.ClaimMagicrewOnboarding(r.Context(), req.AccountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	// 一次性任务同样只在真领到时强刷（ref 4bd15696 ①）。
	if earned, ok := result["earned"].(float64); ok {
		h.claimBalanceRefresh(req.AccountID, earned > 0)
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "result": result})
}
