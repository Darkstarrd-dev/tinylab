package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// clineRefreshLeadMs 是 Cline 短寿命 token（约 1 小时）后台续期的提前窗口：
// 到期前 15 分钟提前刷新。
const clineRefreshLeadMs = 15 * 60 * 1000

func init() {
	RegisterRefreshRunner("cline", func(ctx context.Context, m *Manager) {
		m.RefreshAllCline(ctx)
	})
}

// Cline login + renewal + balance (ref cline-oauth.ts / cline-auth.ts /
// cline-credits.ts).

// PollClineWorkOsTokens polls until the user completes authorization.
// State machine (source pollWorkOSTokens):
//   - authorization_pending → keep polling at interval (NOT an error);
//   - slow_down → interval += 1s ACCUMULATIVE (a fixed interval keeps being
//     throttled after the server demands slower polling);
//   - access_denied/expired_token/invalid_grant → terminal;
//   - other non-2xx → terminal;
//   - network failures tolerated up to clinePollMaxFailures consecutive.
func (m *Manager) pollClineWorkOsTokens(ctx context.Context, grant *clineDeviceAuthorization) (accessToken, refreshToken string, err error) {
	deadline := nowMillis() + grant.ExpiresInMs
	// ⚠️ At least 1s: a server sending 0/negative would hammer without limit.
	intervalMs := firstPositive(grant.IntervalMs, 1000)
	failures := 0
	for nowMillis() <= deadline {
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		default:
		}
		form := map[string]string{
			"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
			"device_code": grant.DeviceCode,
			"client_id":   clineProduct.WorkOSClientID,
		}
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost,
			clineProduct.WorkOSBase+clineDeviceAuthenticatePath, strReader(urlFormEncode(form)))
		if reqErr != nil {
			return "", "", reqErr
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		// 部分中间层按 Accept 决定返回 JSON 还是 HTML 错误页。
		req.Header.Set("Accept", "application/json")
		tctx, cancel := context.WithTimeout(ctx, clineHTTPTimeout)
		req = req.WithContext(tctx)
		resp, reqErr := m.httpClient("cline").Do(req)
		cancel()
		if reqErr != nil {
			failures++
			if failures >= clinePollMaxFailures {
				return "", "", fmt.Errorf("无法连接 Cline 登录服务（连续 %d 次失败）：%v", failures, reqErr)
			}
			clineSleep(ctx, intervalMs)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var payload map[string]any
		jsonErr := json.Unmarshal(raw, &payload)
		failures = 0

		// ⚠️ 状态机判据只看响应体的 `error` 字段，**不看状态码**：
		// WorkOS 的 pending 实测是 400 + error（见 TestPollClineWorkOsTokensStates），
		// 但把它写成「2xx 才算成功、其余按 error 分派」会在遇到 2xx + error
		// 的形态时误入成功分支并报「缺少必要字段」——那正是用户实测到的
		// 误导性报错（真实缺陷）。先判 error，再判 2xx 成功。
		switch errCode := jsonStringField(payload, "error"); errCode {
		case "authorization_pending":
			// ⚠️ 不是错误：用户还没在浏览器里点授权。继续轮询。
			clineSleep(ctx, intervalMs)
			continue
		case "slow_down":
			// Accumulate (source `intervalSeconds += 1`), never reset.
			intervalMs += 1000
			clineSleep(ctx, intervalMs)
			continue
		case "access_denied", "expired_token":
			return "", "", fmt.Errorf("Cline：%s（%s）", firstNonEmpty(jsonStringField(payload, "error_description"), "WorkOS 授权失败"), m.clineEgressNote("cline"))
		case "invalid_grant":
			// 实测：device code 无效/过期/**已被用过**（例如同一码被第二次交换）。
			return "", "", fmt.Errorf("Cline：%s（%s）",
				firstNonEmpty(jsonStringField(payload, "error_description"), "device code 无效、已过期或已被使用"), m.clineEgressNote("cline"))
		case "invalid_client":
			// 实测：client_id / client_secret 不匹配（或被中间层改写请求体）。
			return "", "", fmt.Errorf("Cline：WorkOS 拒绝客户端标识（HTTP %d，%s）—— client_id 不匹配或请求被中间层改写（%s）",
				resp.StatusCode, firstNonEmpty(jsonStringField(payload, "error_description"), "invalid_client"), m.clineEgressNote("cline"))
		case "":
			// no error field → fall through to the success / status judgement
		default:
			// ⚠️ 绝不吞掉原因：报出 error 码 + 描述（原来这里只带 errorDetailOf，
			// 对带 error_description 的响应返回空串，于是报错毫无信息量）。
			desc := firstNonEmpty(jsonStringField(payload, "error_description"), errorDetailOf(payload))
			if m.logger != nil {
				m.logger.Warn("[cline] authenticate 未识别错误：HTTP %d error=%s desc=%s", resp.StatusCode, errCode, desc)
			}
			return "", "", fmt.Errorf("Cline：WorkOS token 轮询失败（HTTP %d，error=%s）%s（%s）",
				resp.StatusCode, errCode, desc, m.clineEgressNote("cline"))
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			access := firstNonEmpty(jsonStringField(payload, "access_token"), jsonStringField(payload, "accessToken"))
			refresh := firstNonEmpty(jsonStringField(payload, "refresh_token"), jsonStringField(payload, "refreshToken"))
			if access == "" || refresh == "" {
				// ⚠️ Include the real body: a 2xx whose body is not the expected
				// token JSON (非 JSON / 空体，例如被本地代理改写) previously
				// surfaced as a bare "缺少必要字段" with the cause hidden.
				snippet := clineBodySnippet(raw, jsonErr)
				if jsonErr == nil {
					snippet += "（JSON 键：" + clineJSONKeys(payload) + "）"
				}
				if m.logger != nil {
					m.logger.Warn("[cline] authenticate 响应异常：HTTP %d 体=%s", resp.StatusCode, snippet)
				}
				return "", "", fmt.Errorf("Cline：WorkOS token 响应缺少必要字段（HTTP %d，响应体：%s；%s）",
					resp.StatusCode, snippet, m.clineEgressNote("cline"))
			}
			return access, refresh, nil
		}
		// 非 2xx 且响应体里没有可识别的 error 字段（例如中间层回 400 + HTML）
		// ——必须把状态码与响应体原文带出来，否则无从判断。
		snippet := clineBodySnippet(raw, jsonErr)
		if jsonErr == nil {
			snippet += "（JSON 键：" + clineJSONKeys(payload) + "）"
		}
		if m.logger != nil {
			m.logger.Warn("[cline] authenticate 非 2xx 无 error 字段：HTTP %d 体=%s", resp.StatusCode, snippet)
		}
		return "", "", fmt.Errorf("Cline：WorkOS token 轮询失败（HTTP %d，响应体：%s；%s）",
			resp.StatusCode, snippet, m.clineEgressNote("cline"))
	}
	return "", "", fmt.Errorf("Cline：登录等待已超时，请重新发起登录（%s）", m.clineEgressNote("cline"))
}

// ctxWithTimeout applies a per-call deadline and returns the cancel together
// with the context (poduje callers defer it explicitly).
func ctxWithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

// clineEgressNote describes the egress path used for one provider's outbound
// calls (direct / proxy / proxy-configured-but-degraded). Included in login
// failure messages: a mangled response body is almost always a middlebox
// artifact, and knowing the egress makes that obvious at a glance.
func (m *Manager) clineEgressNote(provider string) string {
	m.mu.RLock()
	useProxy := m.accounts.ProxyEnabled[provider]
	proxyURL := m.proxyURL
	m.mu.RUnlock()
	if !useProxy {
		return "出站=直连"
	}
	if proxyURL == nil {
		return "出站=代理开关已开但全局代理未配置（降级直连）"
	}
	return "出站=代理 " + proxyURL.String()
}

// clineSleep waits respecting context cancellation.
func clineSleep(ctx context.Context, ms int64) {
	if ms <= 0 {
		ms = 1000
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Duration(ms) * time.Millisecond):
	}
}

// clineBodySnippet renders a short, log-safe view of a response body for error
// messages. Non-JSON bodies are the interesting case (a proxy or gateway can
// answer 200 with HTML/an empty body, which previously surfaced as a bare
// "缺少必要字段" and hid the real cause).
func clineBodySnippet(raw []byte, jsonErr error) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "(空响应体)"
	}
	if jsonErr != nil {
		s = "(非 JSON) " + s
	}
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}

// clineJSONKeys lists the top-level keys of a parsed payload (sorted) so an
// unexpected-but-valid JSON shape names itself in the error instead of leaving
// us guessing which fields the server actually sent.
func clineJSONKeys(payload map[string]any) string {
	if len(payload) == 0 {
		return "(无键)"
	}
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// StartClineLogin runs the two-step device-code login: request grant →
// (open the verification URL in the chosen browser) → background poll →
// register → persist via CompleteClineLogin.
func (m *Manager) StartClineLogin(ctx context.Context, accountID string, openURL func(string)) (*StartedLogin, error) {
	grant, err := m.RequestClineDeviceAuthorization(ctx)
	if err != nil {
		return nil, err
	}
	loginURL := grant.VerificationURI
	if grant.VerificationURIComplete != "" {
		loginURL = grant.VerificationURIComplete
	}
	// Auto-open in the browser/session the user picked: the API layer always
	// passes a mode-bound closure (nil = no opener registered — unit tests).
	// ⚠️ 不开两次：管理器不再自行开页，回调是唯一入口。
	if openURL != nil {
		go openURL(loginURL)
	}
	result := make(chan LoginOutcome, 1)
	go func() {
		access, refresh, err := m.pollClineWorkOsTokens(ctx, grant)
		if err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		// WorkOS tokens → Cline tokens (`/api/v1/auth/register`).
		payload, err := m.registerClineTokens(ctx, access, refresh)
		if err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		cred := BuildClineCredential(payload)
		if err := m.CompleteClineLogin(accountID, cred); err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		credJSON, _ := json.Marshal(cred)
		deliver(result, LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      clineExpiresAtMs(cred),
			Refreshable:    cred.RefreshToken != "",
		})
	}()
	return &StartedLogin{
		LoginURL: loginURL,
		Result:   result,
	}, nil
}

// registerClineTokens POSTs `{accessToken, refreshToken}` (camelCase) to
// /api/v1/auth/register and parses the `{success,data}` envelope.
func (m *Manager) registerClineTokens(ctx context.Context, workOSAccess, workOSRefresh string) (*clineTokenPayload, error) {
	body, _ := json.Marshal(map[string]string{
		"accessToken":  workOSAccess,
		"refreshToken": workOSRefresh,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		clineProduct.APIBase+clineRegisterPath, strReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range clineProduct.ClientHeaders {
		req.Header.Set(k, v)
	}
	tctx, cancel := context.WithTimeout(ctx, clineHTTPTimeout)
	defer cancel()
	req = req.WithContext(tctx)
	resp, err := m.httpClient("cline").Do(req)
	if err != nil {
		return nil, fmt.Errorf("Cline：token 注册失败（网络）：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var payload map[string]any
	jsonErr := json.Unmarshal(raw, &payload)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Cline：token 注册失败（HTTP %d）%s", resp.StatusCode, errorDetailOf(payload))
	}
	parsed := parseClineTokenPayload(payload)
	// ⚠️ Judgement is success && data.accessToken (a bare token reading
	// would treat a failure envelope as success). The body is included so a
	// non-JSON/HTML 2xx (proxy interference) is diagnosable in one round.
	if success, _ := payload["success"].(bool); !success || parsed.AccessToken == "" {
		snippet := clineBodySnippet(raw, jsonErr)
		if jsonErr == nil {
			snippet += "（JSON 键：" + clineJSONKeys(payload) + "）"
		}
		if m.logger != nil {
			m.logger.Warn("[cline] register 响应异常：HTTP %d 体=%s", resp.StatusCode, snippet)
		}
		return nil, fmt.Errorf("Cline：token 注册响应无效（HTTP %d，响应体：%s；%s）",
			resp.StatusCode, snippet, m.clineEgressNote("cline"))
	}
	return parsed, nil
}

// CompleteClineLogin persists the credential (SetCredential triggers the
// key-sync hook) and applies the nickname.
func (m *Manager) CompleteClineLogin(accountID string, cred *ClineCredential) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, clineExpiresAtMs(cred), cred.RefreshToken != ""); err != nil {
		return err
	}
	if cred.Nickname != "" {
		_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = cred.Nickname })
	}
	return nil
}

// RefreshClineAccount renews via /api/v1/auth/refresh (camelCase body).
// 加 per-(provider, credentialRef) 串行锁 + 锁内重读 + isTerminalRefreshHTTP，
// 严禁把 5xx/429/408/瞬态错误直接写死 Refreshable=false。
func (m *Manager) RefreshClineAccount(ctx context.Context, accountID string) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	mu := m.refreshLockFor("cline", acc.CredentialRef)
	mu.Lock()
	defer mu.Unlock()

	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return fmt.Errorf("jethub: credential missing for %s", accountID)
	}
	var cred ClineCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return fmt.Errorf("jethub: parse cline credential %s: %w", accountID, err)
	}
	if cred.RefreshToken == "" {
		return ErrRefreshTokenExpired
	}
	tctx, cancel := context.WithTimeout(ctx, clineHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost,
		clineProduct.APIBase+clineRefreshPath, strReader(ClineRefreshBody(&cred)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range clineProduct.ClientHeaders {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("cline").Do(req)
	if err != nil {
		return fmt.Errorf("Cline refresh 网络失败：%w", err)
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var payload map[string]any
	_ = json.Unmarshal(rawBody, &payload)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if isTerminalRefreshHTTP(resp.StatusCode, rawBody) {
			// 判终态前重读：若他处已轮换出新 refresh_token，不作废账号。
			if latestRaw, exists := m.Credential(acc.Provider, acc.CredentialRef); exists {
				var latest ClineCredential
				if jsonUnmarshal(latestRaw, &latest) == nil && latest.RefreshToken != "" && latest.RefreshToken != cred.RefreshToken {
					return nil
				}
			}
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
			return ErrRefreshTokenExpired
		}
		return fmt.Errorf("Cline：续期失败（HTTP %d）%s", resp.StatusCode, errorDetailOf(payload))
	}
	parsed := parseClineTokenPayload(payload)
	if parsed.AccessToken == "" {
		return fmt.Errorf("Cline：续期响应缺少 accessToken")
	}
	refreshed := applyClineRefresh(&cred, parsed)
	credJSON, err := json.Marshal(refreshed)
	if err != nil {
		return err
	}
	return m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, clineExpiresAtMs(refreshed), refreshed.RefreshToken != "")
}

// RefreshAllCline 批量续期全部可续期的 Cline 账号（含已停用账号；1h 短寿命，
// 到期前 15 分钟提前刷新）。
func (m *Manager) RefreshAllCline(ctx context.Context) {
	now := nowMillis()
	for _, acc := range m.Accounts("cline") {
		if ctx.Err() != nil {
			return
		}
		if !acc.Refreshable {
			continue
		}
		exp := acc.ExpiresAt
		if exp == 0 {
			if raw, ok := m.Credential(acc.Provider, acc.CredentialRef); ok {
				var cred ClineCredential
				if jsonUnmarshal(raw, &cred) == nil {
					exp = clineExpiresAtMs(&cred)
				}
			}
		}
		if exp > 0 && now+clineRefreshLeadMs < exp {
			continue
		}
		if err := m.RefreshClineAccount(ctx, acc.ID); err != nil && m.logger != nil {
			m.logger.Warn("[jethub] cline 账号 %s 后台续期失败：%v", acc.ID, err)
		}
	}
}

// ClineBalance queries /api/v1/users/{accountId}/balance (accountId, NOT the
// JWT sub — a `user_…` sub returns 400 Invalid request format). The raw
// balance is micro-USD-ish; clineBalanceScale is the single named constant
// for the uncertain conversion, and raw is returned for diagnostics.
func (m *Manager) ClineBalance(ctx context.Context, accountID string) (*CreditBalance, int64, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "cline" {
		return nil, 0, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential("cline", acc.CredentialRef)
	if !ok {
		return nil, 0, errCredentialMissing(accountID)
	}
	var cred ClineCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, 0, fmt.Errorf("jethub: parse cline credential %s: %w", accountID, err)
	}
	if cred.AccountID == "" {
		return nil, 0, fmt.Errorf("jethub: cline account_id 缺失（余额端点必填，不能传 JWT sub）")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		clineProduct.APIBase+fmt.Sprintf(clineBalancePathFmt, url.PathEscape(cred.AccountID)), nil)
	if err != nil {
		return nil, 0, err
	}
	for k, v := range clineHeaders(&cred, true) {
		req.Header.Set(k, v)
	}
	tctx, cancel := context.WithTimeout(ctx, clineHTTPTimeout)
	defer cancel()
	req = req.WithContext(tctx)
	resp, err := m.httpClient("cline").Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var payload map[string]any
	_ = json.Unmarshal(rawBody, &payload)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, fmt.Errorf("Cline：余额查询失败（HTTP %d）", resp.StatusCode)
	}
	// Judgement: success === true && data.balance is a finite number.
	success, _ := payload["success"].(bool)
	data, _ := payload["data"].(map[string]any)
	if !success || data == nil {
		return nil, 0, fmt.Errorf("Cline：余额响应不可解析")
	}
	rawBalance := jsonNumberField(data, "balance")
	total := roundCredits(rawBalance / clineBalanceScale)
	return &CreditBalance{
		Total:    total,
		Packages: []CreditPackage{{Name: "Cline Balance", Unit: "credit", Remaining: total, Total: total, Active: true}},
		IsCredit: true,
	}, int64(rawBalance), nil
}

// clineAugment: standard OpenAI body passthrough; headers replaced with the
// workos:-prefixed bearer + product client identity headers.
func (m *Manager) clineAugment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	acc, ok := m.FindAccount(keyID)
	if !ok || acc.Provider != "cline" {
		return nil, errAccountNotFound(keyID)
	}
	raw, ok := m.Credential("cline", acc.CredentialRef)
	if !ok {
		return nil, errCredentialMissing(keyID)
	}
	var cred ClineCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, err
	}
	if cred.AccessToken == "" {
		return nil, errCredentialMissing(keyID)
	}
	for k, v := range clineHeaders(&cred, false) {
		r.Header.Set(k, v)
	}
	// Body passthrough (standard OpenAI protocol — no conversion), except the
	// silent-truncation guard below: cline's gateway defaults to max_tokens=4096
	// when the field is absent, and it TRUNCATES long answers without an error
	// (measured: finish_reason=length, completion_tokens=4096). The fallback
	// table's `max` values are the default budgets the official client fills in
	// (ref 0eeea3c).
	return clineApplyDefaultMaxTokens(body, upstreamModel), nil
}

// clineDefaultMaxTokens is the default output budget per cline free model
// (ref cline-product.ts fallback `maxTokens`; the official client writes it
// into the request when the caller did not specify one).
var clineDefaultMaxTokens = map[string]int{
	"stealth/space-bunny-alpha":             524288,
	"cline-free/mimo-v2.6-flash":            131072,
	"cline-free/muse-spark-1.3-contributor": 943718,
	"cline-free/minimax-m3.1-flash":         131072,
}

// clineSnapshotSuffixRe 匹配带日历意义的日期快照后缀（对齐 ref cline-models-dev.ts）：
//   - 4 位 MMDD（如 -1017）
//   - 8 位 YYYYMMDD（如 -20241022）
// 不匹配 -4096 / -2024 / -v2 / -1399 等非日期数字，避免误剥模型尺寸或版本号。
var clineSnapshotSuffixRe = regexp.MustCompile(`-(?:(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])|(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01]))$`)

// stripClineSnapshotSuffix 剥除模型 ID 末尾的合法日期快照后缀；无合法后缀原样返回。
func stripClineSnapshotSuffix(id string) string {
	return clineSnapshotSuffixRe.ReplaceAllString(id, "")
}

// clineDefaultMaxTokensFor 查询模型默认输出预算：先精确命中，未命中时按
// stripClineSnapshotSuffix 剥除日期快照后缀回退查表。
func clineDefaultMaxTokensFor(model string) (int, bool) {
	if v, ok := clineDefaultMaxTokens[model]; ok {
		return v, true
	}
	base := stripClineSnapshotSuffix(model)
	if base != model {
		if v, ok := clineDefaultMaxTokens[base]; ok {
			return v, true
		}
	}
	return 0, false
}

// clineApplyDefaultMaxTokens fills `max_tokens` when the caller did not send
// one (and `max_completion_tokens` is absent too). Byte-identical passthrough
// for every other model / already-budgeted request.
func clineApplyDefaultMaxTokens(body []byte, model string) []byte {
	if len(body) == 0 {
		return body
	}
	limit, ok := clineDefaultMaxTokensFor(model)
	if !ok {
		return body
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return body
	}
	if _, has := payload["max_tokens"]; has {
		return body
	}
	if _, has := payload["max_completion_tokens"]; has {
		return body
	}
	payload["max_tokens"] = limit
	updated, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return updated
}
