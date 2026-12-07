package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	// buddyRefreshLead 到期前 1 小时进入续期窗口（对齐 ref REFRESH_LEAD_MS）。
	buddyRefreshLead = time.Hour
	// buddyKeepAliveMaxIdle 保活续期窗口：距上次签发满 7 天主动续期一次，
	// 避免 access_token TTL 为 28~60 天时 refresh_token 闲置过期触发 12153（ref issue #124）。
	buddyKeepAliveMaxIdle = 7 * 24 * time.Hour
)

func init() {
	RegisterRefreshRunner("buddy", func(ctx context.Context, m *Manager) {
		m.RefreshAllBuddy(ctx)
	})
}

// Buddy login + silent renewal (ref buddy-oauth.ts runBuddyLoginFlow /
// refreshToken). One loop per product; the product config drives every
// identity header (UA / X-Domain / platform).

// buddyTokenOnce polls auth/token then login/account and assembles the
// credential (full login flow minus the browser opening).
func (m *Manager) buddyTokenOnce(ctx context.Context, p *BuddyProduct, state string, token *BuddyTokenData) (*BuddyCredential, error) {
	client := m.httpClient(p.ID)
	deadline := time.Now().Add(buddyLoginTimeout)
	tokenURL := p.Endpoint + buddyAuthTokenPath + "?state=" + urlQueryEscape(state)
	tokenHeaders := map[string]string{
		buddyHeaderNoAuthorization: "true",
		"User-Agent":               p.UserAgent,
	}
	for token == nil {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("jethub: buddy 获取 token 超时（5 分钟）")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(buddyPollInterval):
		}
		status, body, err := buddyGetJSON(ctx, client, tokenURL, tokenHeaders)
		if err != nil {
			continue // network errors keep polling (aligned with Rust loop_get_token)
		}
		if status == http.StatusOK {
			if data := bodyData(body); data != nil {
				token = ParseBuddyTokenData(data)
				break
			}
			continue // data null → keep polling
		}
		if bodyCode(body) == codeTokenNotReadyCode {
			continue
		}
		return nil, fmt.Errorf("jethub: buddy auth/token HTTP %d code=%d: %s", status, bodyCode(body), bodyMessage(body))
	}

	accURL := p.Endpoint + buddyLoginAccPath + "?state=" + urlQueryEscape(state)
	accHeaders := map[string]string{
		buddyHeaderDomain:         firstNonEmpty(token.Domain, p.APIDomain),
		"Authorization":           "Bearer " + token.AccessToken,
		buddyHeaderNoUserID:       "true",
		buddyHeaderNoEnterpriseID: "true",
		"User-Agent":              p.UserAgent,
	}
	var account *BuddyAccountData
	for account == nil {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("jethub: buddy 获取账户信息超时（5 分钟）")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(buddyPollInterval):
		}
		status, body, err := buddyGetJSON(ctx, client, accURL, accHeaders)
		if err != nil {
			continue
		}
		if status == http.StatusOK {
			if data := bodyData(body); data != nil {
				account = ParseBuddyAccountData(data)
				break
			}
			continue
		}
		if bodyCode(body) == codeAcctNotReadyCode {
			continue
		}
		return nil, fmt.Errorf("jethub: buddy login/account HTTP %d code=%d: %s", status, bodyCode(body), bodyMessage(body))
	}
	return BuildBuddyCredential(token, account), nil
}

// StartBuddyLogin starts a two-step login for a buddy-family product:
// fetch state → (openURL) → background poll → persist via CompleteBuddyLogin.
func (m *Manager) StartBuddyLogin(ctx context.Context, provider string, accountID string, openURL func(string)) (*StartedLogin, error) {
	p, ok := BuddyProducts()[provider]
	if !ok {
		return nil, fmt.Errorf("jethub: unknown buddy product %q", provider)
	}
	state, err := BuddyFetchAuthState(ctx, m.httpClient(p.ID), p)
	if err != nil {
		return nil, err
	}
	loginURL := DecorateBuddyLoginURL(state.AuthURL, p)
	// Auto-open in the browser/session the user picked (single open: the
	// manager no longer opens on its own, so the callback is the only entry).
	if openURL != nil {
		go openURL(loginURL)
	}
	result := make(chan LoginOutcome, 1)
	go func() {
		cred, err := m.buddyTokenOnce(ctx, p, state.State, nil)
		if err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		if err := m.CompleteBuddyLogin(accountID, cred); err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		data, err := json.Marshal(cred)
		deliver(result, LoginOutcome{
			CredentialJSON: data, ExpiresAt: buddyTokenExpiryMs(cred),
			Refreshable: cred.RefreshToken != "", Err: err,
		})
	}()
	return &StartedLogin{LoginURL: loginURL, Result: result}, nil
}

// CompleteBuddyLogin persists a buddy credential and refreshes display
// fields (SetCredential triggers the key-sync hook).
func (m *Manager) CompleteBuddyLogin(accountID string, cred *BuddyCredential) error {
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	return m.CompleteBuddyLoginFromJSON(accountID, credJSON, buddyTokenExpiryMs(cred), cred.RefreshToken != "")
}

// CompleteBuddyLoginFromJSON stores a pre-encoded credential (login outcome
// pump path) and refreshes display fields.
func (m *Manager) CompleteBuddyLoginFromJSON(accountID string, credentialJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credentialJSON, expiresAt, refreshable); err != nil {
		return err
	}
	// Nickname from the credential (JWT claims) when available.
	var cred BuddyCredential
	if err := jsonUnmarshal(credentialJSON, &cred); err == nil && cred.Nickname != "" {
		_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = cred.Nickname })
	}
	return nil
}

// buddyShouldRefreshNow 判断某 buddy/workbuddy 凭据此刻是否应主动续期：
//  1. 距 access_token 到期不足 1 小时（或已过期/无法解析到期时刻）；
//  2. 距上次签发（JWT iat）已满 7 天（保活腿，防止 refresh_token 闲置报废 12153）。
func buddyShouldRefreshNow(cred *BuddyCredential, nowMs int64) bool {
	if cred == nil {
		return false
	}
	exp := buddyTokenExpiryMs(cred)
	if exp <= 0 || exp-nowMs <= buddyRefreshLead.Milliseconds() {
		return true
	}
	if iat := jwtIssuedAtMs(cred.AccessToken); iat > 0 && nowMs-iat >= buddyKeepAliveMaxIdle.Milliseconds() {
		return true
	}
	return false
}

// buddyPostRefreshRaw 发送刷新请求并返回状态码、原始响应体与解析后的 JSON（若有）。
func buddyPostRefreshRaw(ctx context.Context, client *http.Client, targetURL string, headers map[string]string) (int, []byte, map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strReader(""))
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, nil, nil, err
	}
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp.StatusCode, raw, parsed, nil
}

// buddyLoadCredential 读取并解析某账号当前持久化的 BuddyCredential。
func (m *Manager) buddyLoadCredential(acc *Account) (*BuddyCredential, error) {
	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return nil, nil
	}
	var cred BuddyCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("jethub: parse buddy credential %s: %w", acc.ID, err)
	}
	return &cred, nil
}

// RefreshBuddyAccount renews one buddy-family credential via
// auth/token/refresh with per-(provider, ref) serialization lock,
// in-lock re-read, and structured terminal failure classification (12153 etc.).
func (m *Manager) RefreshBuddyAccount(ctx context.Context, provider, accountID string) error {
	p, ok := BuddyProducts()[provider]
	if !ok {
		return fmt.Errorf("jethub: unknown buddy product %q", provider)
	}
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	// per-(provider, credentialRef) 串行锁：防止并发续期竞争同一枚 refresh_token。
	mu := m.refreshLockFor(acc.Provider, acc.CredentialRef)
	mu.Lock()
	defer mu.Unlock()

	cred, err := m.buddyLoadCredential(&acc)
	if err != nil {
		return err
	}
	if cred == nil {
		return fmt.Errorf("jethub: credential missing for %s", accountID)
	}
	if cred.RefreshToken == "" {
		return ErrRefreshTokenExpired
	}
	targetURL := p.Endpoint + buddyAuthRefreshPath
	headers := map[string]string{
		buddyHeaderDomain:        p.APIDomain,
		"User-Agent":             p.UserAgent,
		"Authorization":          "Bearer " + cred.AccessToken,
		buddyHeaderRefreshToken:  cred.RefreshToken,
		buddyHeaderRefreshSource: buddyAuthRefreshSrc,
	}
	if cred.EnterpriseID != "" {
		headers[buddyHeaderEnterpriseID] = cred.EnterpriseID
		headers[buddyHeaderTenantID] = cred.EnterpriseID
	}
	status, rawBody, body, err := buddyPostRefreshRaw(ctx, m.httpClient(p.ID), targetURL, headers)
	if err != nil {
		// 传输层失败（证书/DNS/超时/断连）绝不判为终态失效。
		if isRefreshTransportError(err) {
			return fmt.Errorf("jethub: buddy refresh transport error: %w", err)
		}
		return fmt.Errorf("jethub: buddy refresh network error: %w", err)
	}
	if status != http.StatusOK {
		// 结构化终态判定：只认 OAuth invalid_grant 与腾讯明确终态码（如 12153），
		// 不再用宽泛 expired/invalid 或裸 401/5xx 永久标死健康账号。
		if isTerminalRefreshHTTP(status, rawBody,
			"12153", "invalid_refresh_token", "refresh_token_expired", "refresh token is invalid") {
			// 标死前重读一次：若 refresh_token 已被他处换新，不作废账号。
			if latest, rerr := m.buddyLoadCredential(&acc); rerr == nil && latest != nil &&
				latest.RefreshToken != "" && latest.RefreshToken != cred.RefreshToken {
				return nil
			}
			if acc.Refreshable {
				_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
			}
			return ErrRefreshTokenExpired
		}
		return fmt.Errorf("jethub: buddy 刷新 token HTTP %d code=%d: %s", status, bodyCode(body), firstNonEmpty(bodyMessage(body), jsonStringField(body, "msg")))
	}
	data := bodyData(body)
	if data == nil {
		return fmt.Errorf("jethub: buddy refresh response missing data")
	}
	token := ParseBuddyTokenData(data)
	refreshed := *cred // merge: keep user/account fields, swap tokens
	refreshed.AccessToken = token.AccessToken
	refreshed.RefreshToken = token.RefreshToken
	refreshed.ExpiresAt = token.ExpiresAt
	refreshed.RefreshExpireAt = token.RefreshExpireAt
	refreshed.TokenType = token.TokenType
	refreshed.Scope = token.Scope
	if token.Domain != "" {
		refreshed.Domain = token.Domain
	}
	credJSON, err := json.Marshal(&refreshed)
	if err != nil {
		return err
	}
	return m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, buddyTokenExpiryMs(&refreshed), refreshed.RefreshToken != "")
}

// RefreshAllBuddy 周期性续期 buddy 与 workbuddy 全部账号（含停用账号）。
//
// 不再以账号池的 acc.Refreshable 作为单向门禁：每轮读本地凭据材料自动对账，
// 凭据含 refresh_token 即自动把误标的 refreshable=false 自愈回 true；
// 到期前 1h 或距签发满 7 天触发续期保活。单账号失败仅打日志，不中断循环。
func (m *Manager) RefreshAllBuddy(ctx context.Context) {
	nowMs := nowMillis()
	for _, provider := range []string{"buddy", "workbuddy"} {
		for _, acc := range m.Accounts(provider) {
			if ctx.Err() != nil {
				return
			}
			cred, err := m.buddyLoadCredential(&acc)
			if err != nil {
				if m.logger != nil {
					m.logger.Warn("[jethub] %s 账号 %s 凭据解析失败: %v", provider, acc.ID, err)
				}
				if acc.Refreshable {
					_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Refreshable = false })
				}
				continue
			}
			wantRefreshable := cred != nil && cred.RefreshToken != ""
			expMs := int64(0)
			if cred != nil {
				expMs = buddyTokenExpiryMs(cred)
			}
			// 自愈对账：仅在字段发生变化时落盘。
			if acc.Refreshable != wantRefreshable || (expMs > 0 && absDiffInt64(acc.ExpiresAt, expMs) > 1000) {
				_ = m.UpdateAccount(acc.ID, func(a *Account) {
					a.Refreshable = wantRefreshable
					if expMs > 0 {
						a.ExpiresAt = expMs
					}
				})
			}
			if !wantRefreshable || !buddyShouldRefreshNow(cred, nowMs) {
				continue
			}
			if err := m.RefreshBuddyAccount(ctx, provider, acc.ID); err != nil {
				if m.logger != nil {
					m.logger.Warn("[jethub] %s 账号 %s 续期失败: %v", provider, acc.ID, err)
				}
			}
		}
	}
}

func absDiffInt64(a, b int64) int64 {
	if a > b {
		return a - b
	}
	return b - a
}

// urlQueryEscape keeps encoding semantics close to the plugin (values are
// opaque server-generated states).
func urlQueryEscape(s string) string { return url.QueryEscape(s) }
