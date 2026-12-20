package jethub

// DevEco Code API 端点（R13 上游同步新增渠道；ref deveco-oauth.ts 的
// 两步式登录 + deveco-credits.ts 的余额查询）。
//
// ⚠️ 红线（任务口径 §4）：
//   - 浏览器打开/登录回调只允许在用户显式点击「+新建账号」对应的 login 启动
//     API 中触发；status/probe/balance/后台轮询/Harness 一律不得触发；
//   - 所有端点挂在 APIType=="jethub" 的桥接前缀下（jethub-deveco），Harness
//     只读守卫（checkFreeHubWrite / stripBridgedProviders）不放宽。

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tinylab/tinylab/internal/api/apibase"
	corejethub "github.com/tinylab/tinylab/internal/jethub"
)

// RegisterDeveco mounts the deveco-specific routes under /api/jethub.
// ⚠️ 无 claim 端点：DevEco 内置积分按日自动发放（无每日签到动作），
// ProviderMeta.HasCredits=false 与这里保持一致。
func (h *Handler) RegisterDeveco(r chi.Router) {
	r.Post("/deveco/login", h.devecoLogin)
	r.Get("/deveco/status", h.devecoStatus)
	r.Post("/deveco/refresh", h.devecoRefresh)
	r.Get("/deveco/balance", h.devecoBalance)
}

// devecoLogin POST /api/jethub/deveco/login {browser?, session?} —
// 启动华为账号浏览器登录：返回登录 URL、在所选浏览器/会话中打开，并在后台
// 等本地回环回调 + 两步换证。
func (h *Handler) devecoLogin(w http.ResponseWriter, r *http.Request) {
	sel := decodeLoginOpen(r)
	id, credentialRef := corejethub.NewAccountID("deveco")
	// 选择校验在建号之前：不可用的浏览器/会话必须是 400，而不是「弹窗一直
	// 等待、浏览器什么都没开」（accio/officeace 同序）。
	opt, err := h.prepareLoginOpen(sel, id)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	// 先起流（回调端口决定登录 URL，必须先监听）再建占位账号：登录失败的
	// 占位账号由 SettleAndCleanup 删除（accio/qoder 同款兜底）。
	started, err := corejethub.StartDevecoLogin(nil)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := h.d.Manager.AddAccount(corejethub.Account{
		ID: id, Provider: "deveco", Nickname: id,
		Enabled: true, CredentialRef: credentialRef,
		CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 自动打开授权页（对话框里的链接是兜底）。浏览器开页在建号之后
	// （与 accio/qoder 同序）：账号都没建成就弹页是纯粹的噪声。
	h.d.Manager.OpenURLWithBrowser(started.LoginURL, opt)
	loginID := corejethub.NewLoginSessionID()
	sess := &corejethub.LoginSession{Started: started, Account: id, Manager: h.d.Manager}
	corejethub.RegisterLoginSession(loginID, sess)
	// SettleAndCleanup: 失败删占位账号；成功经 CompleteDevecoLogin 持久化
	// （写凭据 + 回填昵称 + 触发桥接同步）。⚠️ 独立 goroutine + Started 自带
	// 的 Result 通道（StartDevecoLogin 已把回调/换证接进去了）。
	go corejethub.SettleAndCleanup(sess, func(o corejethub.LoginOutcome) error {
		return h.d.Manager.CompleteDevecoLogin(id, o.CredentialJSON, o.ExpiresAt, o.Refreshable)
	})
	apibase.WriteJSON(w, http.StatusCreated, map[string]any{
		"accountId": id,
		"loginId":   loginID,
		"loginUrl":  started.LoginURL,
		"loginMode": "url",
	})
}

// devecoStatus GET /api/jethub/deveco/status — loginId 轮询，或账号快照
// （无 loginId 时）。⚠️ status 只读：绝不触发浏览器/回调服务器。
func (h *Handler) devecoStatus(w http.ResponseWriter, r *http.Request) {
	if loginID := r.URL.Query().Get("loginId"); loginID != "" {
		h.pollLogin(loginID, w, r)
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"accounts": h.d.Manager.Accounts("deveco")})
}

// devecoRefresh POST /api/jethub/deveco/refresh {accountId} — 用长期 JWT
// 静默续期 access（账号卡「续期」按钮；refreshable = jwt 非空）。
func (h *Handler) devecoRefresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AccountID == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "accountId required")
		return
	}
	if err := h.d.Manager.RefreshDevecoCredential(r.Context(), req.AccountID); err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// devecoBalance GET /api/jethub/deveco/balance?accountId= — 积分余额
// （积分优先，token 配额窗口回退；失败如实透出真实原因）。
func (h *Handler) devecoBalance(w http.ResponseWriter, r *http.Request) {
	accountID := r.URL.Query().Get("accountId")
	balance, err := h.d.Manager.DevecoBalance(r.Context(), accountID)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{
		"balance":    balance,
		"windowDays": corejethub.ExpiringWindowDays(),
	})
}