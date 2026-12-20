package jethub

// QuWork API 端点（R13 上游同步新增渠道；ref qurwork-browser-login.ts +
// qurwork-credits.ts）。
//
// ⚠️ 红线（任务口径 §4）：浏览器打开/CDP 捕获只允许在用户显式点击「+新建
// 账号」对应的 login 启动 API 中触发；status/probe/balance/后台轮询/Harness
// 一律不得触发。所有端点挂在 APIType=="jethub" 桥接前缀下
// （jethub-qurwork），Harness 只读守卫不放宽。

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tinylab/tinylab/internal/api/apibase"
	corejethub "github.com/tinylab/tinylab/internal/jethub"
)

// RegisterQurwork mounts the qurwork-specific routes under /api/jethub.
// ⚠️ 无 claim/refresh 端点：QuWork 无每日签到动作（积分按订阅/活动发放），
// llm_token 无刷新语义（refreshable: false，过期重新浏览器登录）。
// ProviderMeta.HasCredits=false 与这里保持一致。
func (h *Handler) RegisterQurwork(r chi.Router) {
	r.Post("/qurwork/login", h.qurworkLogin)
	r.Get("/qurwork/status", h.qurworkStatus)
	r.Get("/qurwork/balance", h.qurworkBalance)
}

// qurworkLogin POST /api/jethub/qurwork/login —
// 启动独立 profile 的 Chromium 窗口打开 QuWork 登录页（手机号验证码 / 微信
// 扫码 + 阿里云滑块），轮询 localStorage 捕获 llmToken 并在后台落定。
//
// ⚠️ 登录流后台 goroutine 必须 context.Background()：r.Context() 写响应即
// 取消，捕获会随之夭折（+新建账号回归的既定形态，baizhi/magicrew 同款）。
func (h *Handler) qurworkLogin(w http.ResponseWriter, r *http.Request) {
	id, credentialRef := corejethub.NewAccountID("qurwork")
	started, err := h.d.Manager.StartQurworkBrowserLogin(context.Background())
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := h.d.Manager.AddAccount(corejethub.Account{
		ID: id, Provider: "qurwork", Nickname: id,
		Enabled: true, CredentialRef: credentialRef,
		CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	loginID := corejethub.NewLoginSessionID()
	sess := &corejethub.LoginSession{Started: started, Account: id, Manager: h.d.Manager}
	corejethub.RegisterLoginSession(loginID, sess)
	// SettleAndCleanup: 失败删占位账号；成功经 CompleteQurworkLogin 持久化
	// （写凭据 + 回填昵称 + 触发桥接同步）。
	go corejethub.SettleAndCleanup(sess, func(o corejethub.LoginOutcome) error {
		return h.d.Manager.CompleteQurworkLogin(id, o.CredentialJSON, o.ExpiresAt, o.Refreshable)
	})
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "url",
	})
}

// qurworkStatus GET /api/jethub/qurwork/status — loginId 轮询，或账号快照
// （无 loginId 时）。⚠️ status 只读：绝不触发浏览器/CDP 捕获。
func (h *Handler) qurworkStatus(w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts("qurwork")})
}

// qurworkBalance GET /api/jethub/qurwork/balance?accountId= — 积分余额
// （订阅/长期/临时分桶；失败如实透出真实原因）。
func (h *Handler) qurworkBalance(w http.ResponseWriter, r *http.Request) {
	accountID := r.URL.Query().Get("accountId")
	balance, err := h.d.Manager.QurworkBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"balance":    balance,
		"windowDays": corejethub.ExpiringWindowDays(),
	})
}