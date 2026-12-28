package jethub

// 腾讯 Marvis API 路由（R14 上游同步恢复渠道）。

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

// RegisterMarvis mounts the marvis-specific routes under /api/jethub.
func (h *Handler) RegisterMarvis(r chi.Router) {
	r.Post("/marvis/login", h.marvisLogin)
	r.Get("/marvis/status", h.marvisStatus)
	r.Post("/marvis/refresh", h.marvisRefresh)
	r.Get("/marvis/balance", h.marvisBalance)
}

func (h *Handler) marvisLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LoginType      string `json:"loginType"`
		CredentialJSON string `json:"credentialJson"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	// 手动导入凭据 JSON / magpie plugin-auth.json 分支
	if strings.TrimSpace(req.CredentialJSON) != "" {
		cred, ok := corejethub.ImportMarvisCredentialFromRaw(req.CredentialJSON)
		if !ok {
			apibase.WriteAPIError(w, http.StatusBadRequest, "marvis: 无效的凭据 JSON（需要 access_token/openid/guid/login_type 或 magpie plugin-auth.json 格式）")
			return
		}
		id, credentialRef := corejethub.NewAccountID("marvis")
		if err := h.d.Manager.AddAccount(corejethub.Account{
			ID: id, Provider: "marvis", Nickname: id,
			Enabled: true, CredentialRef: credentialRef,
			CreatedAt: time.Now().UnixMilli(),
		}); err != nil {
			apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
			return
		}
		credBytes, _ := json.Marshal(cred)
		expiresAt := corejethub.MarvisCredentialExpiresAtMs(cred)
		if err := h.d.Manager.CompleteMarvisLogin(id, credBytes, expiresAt, cred.RefreshToken != ""); err != nil {
			_ = h.d.Manager.DeleteAccount(id)
			apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if h.d.Manager.Prefix("marvis") != "" && h.d.Bridge != nil {
			_ = h.d.Bridge.SyncKeys("marvis")
		}
		apibase.WriteJSON(w, http.StatusCreated, map[string]any{
			"ok":        true,
			"accountId": id,
			"status":    "done",
		})
		return
	}

	id, credentialRef := corejethub.NewAccountID("marvis")
	started, err := h.d.Manager.StartMarvisBrowserLogin(context.Background(), req.LoginType)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := h.d.Manager.AddAccount(corejethub.Account{
		ID: id, Provider: "marvis", Nickname: id,
		Enabled: true, CredentialRef: credentialRef,
		CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	loginID := corejethub.NewLoginSessionID()
	sess := &corejethub.LoginSession{Started: started, Account: id, Manager: h.d.Manager}
	corejethub.RegisterLoginSession(loginID, sess)
	go corejethub.SettleAndCleanup(sess, func(o corejethub.LoginOutcome) error {
		return h.d.Manager.CompleteMarvisLogin(id, o.CredentialJSON, o.ExpiresAt, o.Refreshable)
	})
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "url",
	})
}

func (h *Handler) marvisStatus(w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts("marvis")})
}

func (h *Handler) marvisRefresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	if err := h.d.Manager.RefreshMarvisAccount(r.Context(), req.AccountID); err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) marvisBalance(w http.ResponseWriter, r *http.Request) {
	accountID := strings.TrimSpace(r.URL.Query().Get("accountId"))
	if accountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	acc, ok := h.d.Manager.FindAccount(accountID)
	if !ok || acc.Provider != "marvis" {
		apibase.WriteAPIError(w, http.StatusNotFound, "account not found")
		return
	}
	balance, err := h.d.Manager.MarvisBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"balance":    balance,
		"windowDays": corejethub.ExpiringWindowDays(),
	})
}
