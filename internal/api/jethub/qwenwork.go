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

// RegisterQwenwork mounts both qwenwork (CN) and qwenworkintl (Global) routes under /api/jethub.
// ⚠️ 无每日签到接口：HasCredits=false，HasBalance=true。
func (h *Handler) RegisterQwenwork(r chi.Router) {
	for _, provider := range []string{"qwenwork", "qwenworkintl"} {
		p := provider
		r.Post("/"+p+"/login", func(w http.ResponseWriter, r *http.Request) {
			h.qwenworkLogin(w, r, p)
		})
		r.Get("/"+p+"/status", func(w http.ResponseWriter, r *http.Request) {
			h.qwenworkStatus(w, r, p)
		})
		r.Post("/"+p+"/refresh", func(w http.ResponseWriter, r *http.Request) {
			h.qwenworkRefresh(w, r)
		})
		r.Get("/"+p+"/balance", func(w http.ResponseWriter, r *http.Request) {
			h.qwenworkBalance(w, r)
		})
	}
}

func (h *Handler) qwenworkLogin(w http.ResponseWriter, r *http.Request, provider string) {
	var req struct {
		PAT     string `json:"pat"`
		Browser string `json:"browser"`
		Session string `json:"session"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	// 路径 1：直接提交 PAT（personal_token）兑换
	if pat := strings.TrimSpace(req.PAT); pat != "" {
		cred, err := h.d.Manager.ExchangeQwenworkPAT(r.Context(), provider, pat)
		if err != nil {
			apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
			return
		}
		id, credentialRef := corejethub.NewAccountID(provider)
		nick := cred.Nickname
		if nick == "" {
			nick = cred.UserID
		}
		if nick == "" {
			nick = id
		}
		if err := h.d.Manager.AddAccount(corejethub.Account{
			ID: id, Provider: provider, Nickname: nick,
			Enabled: true, CredentialRef: credentialRef,
			CreatedAt: time.Now().UnixMilli(),
		}); err != nil {
			apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
			return
		}
		raw, _ := json.Marshal(cred)
		if err := h.d.Manager.CompleteQwenworkLogin(id, raw, cred.ExpiresAt, cred.RefreshToken != ""); err != nil {
			apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
			return
		}
		apibase.WriteJSON(w, http.StatusCreated, map[string]any{
			"accountId": id,
			"loginMode": "pat",
		})
		return
	}

	// 路径 2：PKCE 网页授权登录 + 后台轮询
	sel := loginOpenFields{Browser: req.Browser, Session: req.Session}
	id, credentialRef := corejethub.NewAccountID(provider)
	opt, err := h.prepareLoginOpen(sel, id)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	started, err := h.d.Manager.StartQwenworkLogin(bgCtx, provider)
	if err != nil {
		cancel()
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := h.d.Manager.AddAccount(corejethub.Account{
		ID: id, Provider: provider, Nickname: id,
		Enabled: true, CredentialRef: credentialRef,
		CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		cancel()
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.d.Manager.OpenURLWithBrowser(started.LoginURL, opt)
	loginID := corejethub.NewLoginSessionID()
	sess := &corejethub.LoginSession{Started: started, Account: id, Manager: h.d.Manager}
	corejethub.RegisterLoginSession(loginID, sess)
	go func() {
		defer cancel()
		corejethub.SettleAndCleanup(sess, func(o corejethub.LoginOutcome) error {
			return h.d.Manager.CompleteQwenworkLogin(id, o.CredentialJSON, o.ExpiresAt, o.Refreshable)
		})
	}()
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "url",
	})
}

func (h *Handler) qwenworkStatus(w http.ResponseWriter, r *http.Request, provider string) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts(provider)})
}

func (h *Handler) qwenworkRefresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	if err := h.d.Manager.RefreshQwenworkAccount(r.Context(), req.AccountID); err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) qwenworkBalance(w http.ResponseWriter, r *http.Request) {
	provider := "qwenwork"
	if strings.Contains(r.URL.Path, "/qwenworkintl/") {
		provider = "qwenworkintl"
	}
	accountID := strings.TrimSpace(r.URL.Query().Get("accountId"))
	if accountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	acc, ok := h.d.Manager.FindAccount(accountID)
	if !ok || acc.Provider != provider {
		apibase.WriteAPIError(w, http.StatusNotFound, "account not found")
		return
	}
	balance, err := h.d.Manager.QwenworkBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"balance":    balance,
		"windowDays": corejethub.ExpiringWindowDays(),
	})
}
