package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// lobsteraiRefreshLeadMs 是后台批量续期的提前窗口（距过期不足 1 小时才刷，
// 对齐 ref lobsterai-auth.ts REFRESH_LEAD_MS）。
const lobsteraiRefreshLeadMs = 60 * 60 * 1000

func init() {
	RegisterRefreshRunner("lobsterai", func(ctx context.Context, m *Manager) {
		m.RefreshAllLobsterai(ctx)
	})
}

// LobsterAI login + silent renewal (ref lobsterai-oauth.ts). Local callback
// server on 127.0.0.1 random port; the callback handler completes the
// exchange in-process. Identity fields (uuid/firstKeyfrom) are generated
// client-side and must be persisted with the credential.

// LobsteraiLoginSession is the client-generated identity (uuid + first ts).
type LobsteraiLoginSession struct {
	UUID         string
	FirstKeyfrom string
}

func createLobsteraiLoginSession() *LobsteraiLoginSession {
	return &LobsteraiLoginSession{UUID: lobsteraiRandomID(), FirstKeyfrom: fmt.Sprintf("%d", nowMillis())}
}

// BuildLobsteraiLoginURL: `{portal}/portal#/login?source=electron&redirect_uri=...&state=...`
// (hash fragment assembled explicitly — searchParams cannot express it).
func BuildLobsteraiLoginURL(port int, state string) string {
	redirect := fmt.Sprintf("http://127.0.0.1:%d%s", port, lobsteraiCallbackPath)
	q := urlValues{
		"source":       "electron",
		"redirect_uri": redirect,
		"state":        state,
	}
	return "https://lobsterai.youdao.com/portal#/login?" + q.encode()
}

// exchangeLobsteraiAuthCode trades the code for a credential. Body must carry
// the 5 fields (authCode/firstKeyfrom/latestKeyfrom/uuid/version).
func (m *Manager) exchangeLobsteraiAuthCode(ctx context.Context, code string, session *LobsteraiLoginSession, clientVersion string) (*LobsteraiCredential, error) {
	body := map[string]any{
		"authCode":      code,
		"firstKeyfrom":  session.FirstKeyfrom,
		"latestKeyfrom": fmt.Sprintf("%d", nowMillis()),
		"uuid":          session.UUID,
		"version":       clientVersion,
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, lobsteraiRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost,
		lobsteraiProduct.Endpoint+lobsteraiExchangePath, strReader(string(data)))
	if err != nil {
		return nil, err
	}
	for k, v := range lobsteraiAnonymousHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("lobsterai").Do(req)
	if err != nil {
		return nil, fmt.Errorf("LobsterAI exchange 网络失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("LobsterAI exchange 响应不是 JSON（HTTP %d）", resp.StatusCode)
	}
	envData, _, envMsg, ok := lobsteraiEnvelope(parsed)
	if !ok {
		return nil, fmt.Errorf("LobsterAI exchange 失败：%s", envMsg)
	}
	payload := parseLobsteraiTokenPayload(envData)
	if payload.AccessToken == "" {
		return nil, fmt.Errorf("LobsterAI exchange 响应缺少 accessToken")
	}
	return buildLobsteraiCredential(payload, session.UUID, session.FirstKeyfrom, fmt.Sprintf("%d", nowMillis())), nil
}

// lobsteraiRefresh exchanges the refresh token (anonymous POST; the server
// only reads the body's refreshToken).
func (m *Manager) lobsteraiRefreshOnce(ctx context.Context, cred *LobsteraiCredential, clientVersion string) (*LobsteraiCredential, error) {
	body := map[string]any{
		"firstKeyfrom":  cred.FirstKeyfrom,
		"latestKeyfrom": cred.LatestKeyfrom, // 登录时刻原样回发（Go 参考实现约定）
		"version":       clientVersion,
		"refreshToken":  cred.RefreshToken,
	}
	if cred.UUID != "" {
		body["uuid"] = cred.UUID
	}
	if cred.UserID != "" {
		body["userId"] = cred.UserID
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, lobsteraiRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost,
		lobsteraiProduct.Endpoint+lobsteraiRefreshPath, strReader(string(data)))
	if err != nil {
		return nil, err
	}
	for k, v := range lobsteraiAnonymousHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("lobsterai").Do(req)
	if err != nil {
		return nil, fmt.Errorf("LobsterAI refresh 网络失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	// 终态判定统一走 isTerminalRefreshHTTP(status, body, "40100", "40101")，
	// 严禁使用宽泛 expired/invalid 子串匹配（避免代理/证书/临时抖动误标死账号）。
	if isTerminalRefreshHTTP(resp.StatusCode, raw, "40100", "40101") {
		return nil, ErrRefreshTokenExpired
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("LobsterAI refresh 响应不是 JSON（HTTP %d）", resp.StatusCode)
	}
	// 账号级限制识别（40302 / accountAccess.state / 受限话术）：结构化错误，
	// 由 RefreshLobsteraiAccount 标 policyBlockedAtMs。⚠️ 先于信封判定
	// （上游同款：任何响应形态的受限都要识别，不等信封失败）。
	if reason := lobsteraiRestrictionReason(parsed); reason != "" {
		return nil, &lobsteraiRestrictionError{Reason: reason}
	}
	envData, envCode, envMsg, ok := lobsteraiEnvelope(parsed)
	if !ok {
		// LobsterAI 网关有时以 HTTP 200 包裹业务终态码 40100/40101。
		if envCode == 40100 || envCode == 40101 {
			return nil, ErrRefreshTokenExpired
		}
		return nil, fmt.Errorf("LobsterAI refresh 失败：%s", lobsteraiSafeMessage(envMsg, "上游返回业务错误", 160))
	}
	payload := parseLobsteraiTokenPayload(envData)
	if payload.AccessToken == "" {
		return nil, fmt.Errorf("LobsterAI refresh 响应缺少 accessToken")
	}
	return applyLobsteraiRefresh(cred, payload, nowMillis()), nil
}

// StartLobsteraiLogin starts the two-step login: local callback server →
// portal URL → poll → exchange in-process.
func (m *Manager) StartLobsteraiLogin(ctx context.Context, accountID string, openURL func(string)) (*StartedLogin, error) {
	session := createLobsteraiLoginSession()
	state := lobsteraiRandomID()
	clientVersion := lobsteraiProduct.ClientVersion

	ln, port, err := listenCallbackPort()
	if err != nil {
		return nil, err
	}
	result := make(chan LoginOutcome, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(lobsteraiCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		gotState := r.URL.Query().Get("state")
		if code == "" || gotState != state {
			// state mismatch: not initiated by (or forged against) this login.
			http.Error(w, "登录回调参数无效", http.StatusBadRequest)
			return
		}
		cred, err := m.exchangeLobsteraiAuthCode(r.Context(), code, session, clientVersion)
		if err != nil {
			http.Error(w, "登录换取凭据失败", http.StatusInternalServerError)
			deliver(result, LoginOutcome{Err: err})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("<html><body><h2>登录成功，可以关闭此窗口了</h2></body></html>"))
		if err := m.CompleteLobsteraiLogin(accountID, cred); err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		credJSON, _ := json.Marshal(cred)
		deliver(result, LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      lobsteraiCredentialExpiresAtMs(cred),
			Refreshable:    cred.RefreshToken != "",
		})
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(ln) }()
	go func() {
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
		defer shutdownCancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	go func() {
		select {
		case <-time.After(lobsteraiLoginTimeout):
			deliver(result, LoginOutcome{Err: fmt.Errorf("LobsterAI 登录超时（600 秒内未完成）")})
		case <-ctx.Done():
		}
	}()

	loginURL := BuildLobsteraiLoginURL(port, state)
	// Auto-open in the browser/session the user picked (single open: the
	// manager no longer opens on its own, so the callback is the only entry).
	if openURL != nil {
		go openURL(loginURL)
	}
	return &StartedLogin{LoginURL: loginURL, Result: result}, nil
}

// CompleteLobsteraiLogin persists the credential (SetCredential triggers the
// key-sync hook) and applies the masked nickname.
func (m *Manager) CompleteLobsteraiLogin(accountID string, cred *LobsteraiCredential) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, lobsteraiCredentialExpiresAtMs(cred), cred.RefreshToken != ""); err != nil {
		return err
	}
	// 账号昵称 = 手机号掩码归一化（服务端把手机号当昵称下发）。
	// 重新登录 ⇒ 清除上游受限标记（新凭据对应新的账号状态判定；旧标记只
	// 应约束旧凭据）。⚠️ 仍不改写 Enabled。
	_ = m.UpdateAccount(accountID, func(a *Account) {
		a.Nickname = LobsteraiDisplayNickname(cred.Nickname, acc.ID)
		a.PolicyBlockedAtMs = 0
		a.PolicyBlockedMessage = ""
	})
	return nil
}

// RefreshLobsteraiAccount renews one lobsterai credential with the stored
// identity body. Uses per-(provider, credentialRef) lock + locked re-read +
// structured terminal classification (40100/40101 / invalid_grant).
func (m *Manager) RefreshLobsteraiAccount(ctx context.Context, accountID string) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	// 受限账号暂停续期（ref c86d0dd：policyBlockedAtMs 命中 ⇒ 不发续期请求）。
	// ⚠️ 不看 enabled：手动停用的账号仍要能后台续期（凭据不能烂掉）。
	if reason := lobsteraiPolicyBlockedReason(acc); reason != "" {
		return fmt.Errorf("%s（已暂停续期）", reason)
	}
	// 并发续期按账号合并（ref a47852c runRefresh）：同账号第二个续期请求
	// 不重复发 HTTP——在途成功则复用，在途失败才自己再走一次。
	return lobsteraiRefreshGates.do(acc.CredentialRef, func() error {
		return m.refreshLobsteraiAccountLocked(ctx, accountID, &acc)
	})
}

func (m *Manager) refreshLobsteraiAccountLocked(ctx context.Context, accountID string, acc *Account) error {
	mu := m.refreshLockFor("lobsterai", acc.CredentialRef)
	mu.Lock()
	defer mu.Unlock()

	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return fmt.Errorf("jethub: credential missing for %s", accountID)
	}
	var cred LobsteraiCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return fmt.Errorf("jethub: parse lobsterai credential %s: %w", accountID, err)
	}
	if cred.RefreshToken == "" {
		return ErrRefreshTokenExpired
	}
	refreshed, err := m.lobsteraiRefreshOnce(ctx, &cred, lobsteraiProduct.ClientVersion)
	if err != nil {
		// 账号级限制：标 policyBlockedAtMs（绝不改写 enabled）并透出安全文案。
		if handled := m.handleLobsteraiRestriction(accountID, err); handled != err {
			return handled
		}
		if err == ErrRefreshTokenExpired {
			// 判终态前先重读：若他处已轮换出新 refresh_token，不作废账号。
			if latestRaw, exists := m.Credential(acc.Provider, acc.CredentialRef); exists {
				var latest LobsteraiCredential
				if jsonUnmarshal(latestRaw, &latest) == nil && latest.RefreshToken != "" && latest.RefreshToken != cred.RefreshToken {
					return nil
				}
			}
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
		}
		return err
	}
	// 防跨账号覆盖（ref a47852c）：写盘前重读凭据并对账身份字段
	// （uid / user_id / uuid）——续期在途期间账号被重新登录/换绑 ⇒ 身份
	// 变了 ⇒ 丢弃本次续期结果，绝不把 A 账号的令牌写进 B 账号。
	if latestRaw, exists := m.Credential(acc.Provider, acc.CredentialRef); exists {
		var latest LobsteraiCredential
		if jsonUnmarshal(latestRaw, &latest) == nil {
			if latest.UID != cred.UID || latest.UserID != cred.UserID || latest.UUID != cred.UUID {
				return fmt.Errorf("LobsterAI 登录状态已变更，已丢弃旧续期结果（防跨账号覆盖）")
			}
		}
	}
	credJSON, err := json.Marshal(refreshed)
	if err != nil {
		return err
	}
	return m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, lobsteraiCredentialExpiresAtMs(refreshed), refreshed.RefreshToken != "")
}

// RefreshAllLobsterai 批量续期全部可续期的 LobsterAI 账号（含已停用账号，仅距过期不足 1 小时才刷新）。
func (m *Manager) RefreshAllLobsterai(ctx context.Context) {
	now := nowMillis()
	for _, acc := range m.Accounts("lobsterai") {
		if ctx.Err() != nil {
			return
		}
		if !acc.Refreshable {
			continue
		}
		// 上游受限账号暂停续期（ref c86d0dd refreshAll 的 policyBlockedAtMs 过滤）。
		if acc.PolicyBlockedAtMs > 0 {
			continue
		}
		exp := acc.ExpiresAt
		if exp == 0 {
			if cred, err := m.lobsteraiCredentialFor(acc.ID); err == nil {
				exp = lobsteraiCredentialExpiresAtMs(cred)
			}
		}
		if exp > 0 && now+lobsteraiRefreshLeadMs < exp {
			continue
		}
		if err := m.RefreshLobsteraiAccount(ctx, acc.ID); err != nil && m.logger != nil {
			m.logger.Warn("[jethub] lobsterai 账号 %s 后台续期失败：%v", acc.ID, err)
		}
	}
}
