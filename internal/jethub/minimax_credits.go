package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MiniMax signin + credits + augment (ref minimax-credits.ts /
// minimax-adapter.ts).

// minimaxEnvelope posts/gets a business request with the base_resp.code
// handling. ⚠️ The business code lives at base_resp.status_code (NOT code),
// and `invalid timezone_id` also arrives as HTTP 200 — status-only reading
// would treat it as success. Never throws (batch callers count by kind).
// The second return is the **raw response body** — callers that need JSON
// key order (the remote model catalog) must parse from it; encoding/json
// maps drop insertion order.
//
// ⚠️ 签到两个端点**不走这里**：必须用 buildMinimaxSignedSigninRequest 的
// 官方签名形态（裸 Bearer 会被上游「假成功」骗过，见 minimax_signin.go）。
func (m *Manager) minimaxEnvelope(ctx context.Context, provider string, cred *MinimaxCredential, method, url, body string) (map[string]any, []byte, int64, string, bool) {
	return m.minimaxDoJSON(ctx, provider, method, url, body, minimaxHeaders(cred, body != ""))
}

// minimaxDoJSON executes a business request with the given headers and
// applies the base_resp.status_code envelope handling. Shared by the plain
// Bearer path (minimaxEnvelope) and the signed signin path.
// raw 为原始响应体（成功与业务码非零路径都返回；传输/解析失败为 nil）。
func (m *Manager) minimaxDoJSON(ctx context.Context, provider, method, url, body string, headers map[string]string) (map[string]any, []byte, int64, string, bool) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if body != "" {
		req, err = http.NewRequestWithContext(ctx, method, url, strReader(body))
	}
	if err != nil {
		return nil, nil, -1, err.Error(), false
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	tctx, cancel := context.WithTimeout(ctx, minimaxRequestTimeout)
	defer cancel()
	req = req.WithContext(tctx)
	// P0 修复（minimaxintl 307 地理分流）：Go 默认跨 host 重定向剥离 Authorization，
	// 导致大陆直连 agent.minimax.io 跳到 agent.minimaxi.com 后误报 400/401。
	baseClient := m.httpClient(provider)
	client := &http.Client{
		Transport: baseClient.Transport,
		Timeout:   baseClient.Timeout,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if provider == "minimaxintl" && nextReq.URL != nil && strings.Contains(strings.ToLower(nextReq.URL.Host), "minimaxi.com") {
				return http.ErrUseLastResponse
			}
			// 同域或明确允许的重定向保留 Authorization 头
			if len(via) > 0 && nextReq.Header.Get("Authorization") == "" {
				if auth := via[0].Header.Get("Authorization"); auth != "" {
					nextReq.Header.Set("Authorization", auth)
				}
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, -1, err.Error(), false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTemporaryRedirect || resp.StatusCode == http.StatusPermanentRedirect || resp.StatusCode == http.StatusFound {
		loc := resp.Header.Get("Location")
		if provider == "minimaxintl" && strings.Contains(strings.ToLower(loc), "minimaxi.com") {
			return nil, nil, int64(resp.StatusCode), "MiniMax 国际版被地理分流重定向至国内站（307），请开启该渠道 Use Proxy 或切换非大陆出口后重试", false
		}
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return nil, nil, int64(resp.StatusCode), fmt.Sprintf("凭据已失效（HTTP %d），请重新登录该账号", resp.StatusCode), false
		}
		return nil, nil, int64(resp.StatusCode), fmt.Sprintf("服务端返回了非 JSON 响应（HTTP %d）", resp.StatusCode), false
	}
	baseResp, _ := payload["base_resp"].(map[string]any)
	if baseResp == nil {
		baseResp = map[string]any{}
	}
	statusCode := jsonNumberField(baseResp, "status_code")
	statusMsg := jsonStringField(baseResp, "status_msg")
	if statusCode != 0 {
		return payload, raw, int64(statusCode), firstNonEmpty(statusMsg, fmt.Sprintf("业务错误 %v", statusCode)), false
	}
	return payload, raw, 0, "", true
}

// unwrapEnvelopeData: signin/status & signin/claim are enveloped (data key),
// but credit/details is FLAT (total_count + base_resp at the top level —
// verified). "Has data object → use it, else the top level": forcing `data`
// would misjudge a legal balance response as "missing data" and turn
// "balance 0" into a query failure.
func unwrapEnvelopeData(payload map[string]any) map[string]any {
	if nested, ok := payload["data"].(map[string]any); ok {
		return nested
	}
	return payload
}

// MinimaxTimezoneID: the signin settles by the CLIENT-REPORTED timezone
// (unlike Qoder's fixed UTC+8 — do not cross-apply).
func MinimaxTimezoneID(tz string) string {
	return firstNonEmpty(strings.TrimSpace(tz), "UTC")
}

// minimaxSigninDay is one panel day.
type minimaxSigninDay struct {
	DayNo       int64
	Points      float64
	BonusPoints float64
	Status      int64
	IsToday     bool
}

// parseMinimaxSigninPanel replicates asar validateSigninPanel's hard
// constraints (undefined on violation — never fabricate):
// days exactly 7; day_no 1..7 unique; points/bonus non-negative finite;
// is_today boolean; status ∈ {1,2,3,4}; ≤1 Claimable; ≤1 is_today;
// scene ∈ {0..4}.
func parseMinimaxSigninPanel(data map[string]any) (*[]minimaxSigninDay, int64) {
	if data == nil {
		return nil, 0
	}
	scene := jsonNumberField(data, "scene")
	if !minimaxValidScene(scene) {
		return nil, 0
	}
	rawDays, ok := data["days"].([]any)
	if !ok || len(rawDays) != 7 {
		return nil, 0
	}
	days := make([]minimaxSigninDay, 0, 7)
	seen := map[int64]bool{}
	claimable, today := 0, 0
	for _, raw := range rawDays {
		day, ok := raw.(map[string]any)
		if !ok {
			return nil, 0
		}
		dayNo := jsonNumberField(day, "day_no")
		points := jsonNumberField(day, "points")
		status := jsonNumberField(day, "status")
		bonusPoints := jsonNumberField(day, "bonus_points")
		isToday, isTodayOK := day["is_today"].(bool)
		if dayNo < 1 || dayNo > 7 || dayNo != float64(int64(dayNo)) || seen[int64(dayNo)] {
			return nil, 0
		}
		if points < 0 || bonusPoints < 0 || !isTodayOK {
			return nil, 0
		}
		if !minimaxValidStatus(status) {
			return nil, 0
		}
		seen[int64(dayNo)] = true
		if status == minimaxStatusClaimable {
			claimable++
		}
		if isToday {
			today++
		}
		days = append(days, minimaxSigninDay{
			DayNo: int64(dayNo), Points: points, BonusPoints: bonusPoints,
			Status: int64(status), IsToday: isToday,
		})
	}
	if claimable > 1 || today > 1 {
		return nil, 0
	}
	return &days, int64(scene)
}

func minimaxValidStatus(s float64) bool {
	return s == minimaxStatusActive || s == minimaxStatusClaimable || s == minimaxStatusClaimed || s == minimaxStatusDisabled
}

func minimaxValidScene(s float64) bool {
	return s >= minimaxSceneUnknown && s <= minimaxSceneBroken
}

// minimaxStreak computes the consecutive-claimed count walking back from
// today (today claimed → start at today; today claimable → start at the
// previous day).
func minimaxStreak(days *[]minimaxSigninDay) int64 {
	var todayIdx = -1
	for i, d := range *days {
		if d.IsToday {
			todayIdx = i
			break
		}
	}
	if todayIdx < 0 {
		return 0
	}
	idx := todayIdx
	switch (*days)[todayIdx].Status {
	case minimaxStatusClaimed:
		// start at today
	case minimaxStatusClaimable:
		idx = todayIdx - 1
	default:
		return 0
	}
	streak := int64(0)
	for ; idx >= 0; idx-- {
		if (*days)[idx].Status != minimaxStatusClaimed {
			break
		}
		streak++
	}
	return streak
}

// MinimaxCheckinStatus is the normalized panel snapshot for the UI.
type MinimaxCheckinStatus struct {
	Active         bool
	TodayCheckedIn bool
	StreakDays     int64
	DailyCredit    float64
	TodayCredit    float64
}

// minimaxPanelToStatus maps the panel. ⚠️ dailyCredit = points (800), NOT
// points + bonus_points (1200). ⚠️ active is ALWAYS true (a fetched response
// implies an active activity — "no claimable" does NOT mean "closed"; the
// Qoder lesson: claiming success leaves the list non-empty).
func minimaxPanelToStatus(days *[]minimaxSigninDay) *MinimaxCheckinStatus {
	var today, claimable *minimaxSigninDay
	for i := range *days {
		d := &(*days)[i]
		if d.IsToday {
			today = d
		}
		if d.Status == minimaxStatusClaimable && claimable == nil {
			claimable = d
		}
	}
	claimedToday := today != nil && today.Status == minimaxStatusClaimed
	target := today
	if target == nil {
		target = claimable
	}
	return &MinimaxCheckinStatus{
		Active:         true,
		TodayCheckedIn: claimedToday,
		StreakDays:     minimaxStreak(days),
		DailyCredit:    targetPoints(target), // ⚠️ points 总数，不相加 bonus_points
		TodayCredit:    todayPointsIf(claimedToday, today),
	}
}

func targetPoints(d *minimaxSigninDay) float64 {
	if d == nil {
		return 0
	}
	return d.Points
}

func todayPointsIf(claimed bool, today *minimaxSigninDay) float64 {
	if !claimed || today == nil {
		return 0
	}
	return today.Points
}

// MinimaxSigninStatus queries the panel (timezone_id REQUIRED).
func (m *Manager) MinimaxSigninStatus(ctx context.Context, accountID, timezoneID string) (*MinimaxCheckinStatus, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "minimax" && acc.Provider != "minimaxintl") {
		return nil, errAccountNotFound(accountID)
	}
	cred, err := m.minimaxCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	cfg := MinimaxConfigFor(acc.Provider)
	// ⚠️ 官方客户端签名形态（2026-12-16 实测：裸请求假成功、积分不落账）。
	// 构造失败 fail-closed——绝不退回裸 Bearer。
	nowMs := nowMillis()
	signed, err := buildMinimaxSignedSigninRequest(cfg, cred, minimaxSigninStatusPath, http.MethodGet, "",
		nowMs, MinimaxTimezoneID(timezoneID), minimaxTimezoneOffsetSec(nowMs))
	if err != nil {
		return nil, err
	}
	payload, _, code, msg, ok := m.minimaxDoJSON(ctx, acc.Provider, http.MethodGet, signed.URL, "", signed.Headers)
	if !ok {
		return nil, fmt.Errorf("minimax: %s", minimaxSigninErrMsg(code, msg))
	}
	days, _ := parseMinimaxSigninPanel(unwrapEnvelopeData(payload))
	if days == nil {
		return nil, fmt.Errorf("minimax: 签到面板响应无法解析")
	}
	return minimaxPanelToStatus(days), nil
}

// ClaimMinimaxDaily claims the daily check-in. ⚠️ Idempotence = claim_result
// (1=claimed, 2=already), NOT the HTTP status (repeat claims are also 200).
func (m *Manager) ClaimMinimaxDaily(ctx context.Context, accountID, timezoneID string) (*ClaimOutcome, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "minimax" && acc.Provider != "minimaxintl") {
		return &ClaimOutcome{Kind: "failed", Message: errAccountNotFound(accountID).Error()}, nil
	}
	cred, err := m.minimaxCredentialFor(accountID)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	cfg := MinimaxConfigFor(acc.Provider)
	// ⚠️ 官方客户端签名形态（同上）；构造失败 fail-closed。
	nowMs := nowMillis()
	signed, err := buildMinimaxSignedSigninRequest(cfg, cred, minimaxSigninClaimPath, http.MethodPost, "{}",
		nowMs, MinimaxTimezoneID(timezoneID), minimaxTimezoneOffsetSec(nowMs))
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	payload, _, code, msg, ok := m.minimaxDoJSON(ctx, acc.Provider, http.MethodPost, signed.URL, "{}", signed.Headers)
	if !ok {
		return &ClaimOutcome{Kind: "failed", Message: minimaxSigninErrMsg(code, msg)}, nil
	}
	data := unwrapEnvelopeData(payload)
	claimResult := jsonNumberField(data, "claim_result")
	// ⚠️ 幂等：重复领取返回 2。
	if claimResult == minimaxClaimAlready {
		return &ClaimOutcome{Kind: "already-claimed", Message: "今日已签到"}, nil
	}
	if claimResult != minimaxClaimClaimed {
		return &ClaimOutcome{Kind: "failed", Message: "签到响应缺少有效的 claim_result"}, nil
	}
	// credit 取 points（总数，已含 bonus_points）。
	points := jsonNumberField(data, "points")
	if days, _ := parseMinimaxSigninPanel(fieldMap(data, "panel")); days != nil {
		_ = minimaxStreak(days) // streak 属 CheckinStatus 展示域；claim 回执只带 credit
	}
	return &ClaimOutcome{Kind: "claimed", Credit: points}, nil
}

func fieldMap(data map[string]any, key string) map[string]any {
	m, _ := data[key].(map[string]any)
	return m
}

// MinimaxBalance queries the credit balance. ⚠️ total_count is the RECORD
// COUNT of details[], NOT the balance (the production-data-refuted misread:
// after claiming 800, total_count=1 while remaining_amount="800.00" — at
// balance 0 the fields accidentally coincide, which is why the initial misread
// survived its own test). Balance = Σ details[].remaining_amount (STRING
// amounts — looseAmount tolerates both forms). details missing ⇒ 0 (truly
// zero), NOT a failure.
func (m *Manager) MinimaxBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "minimax" && acc.Provider != "minimaxintl") {
		return nil, errAccountNotFound(accountID)
	}
	cred, err := m.minimaxCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	cfg := MinimaxConfigFor(acc.Provider)
	// ref a95ac6d6 / d12448ae：credit/details 默认仅返回前 20 个包，必须带 ?page_size=100；
	// 若带参失败则回退裸 URL，防止上游收紧参数时整体不可用。
	payload, _, code, msg, ok := m.minimaxEnvelope(ctx, acc.Provider, cred, http.MethodGet,
		cfg.APIHost+minimaxCreditDetails+"?page_size=100", "")
	if !ok {
		payload, _, code, msg, ok = m.minimaxEnvelope(ctx, acc.Provider, cred, http.MethodGet,
			cfg.APIHost+minimaxCreditDetails, "")
	}
	if !ok {
		return nil, fmt.Errorf("minimax: %s（%d）", msg, code)
	}
	data := unwrapEnvelopeData(payload)
	details, isArr := data["details"].([]any)
	_, hasTotalCount := data["total_count"]
	if !isArr && !hasTotalCount {
		return nil, fmt.Errorf("minimax: 余额响应形状不对") // 不编造 0
	}
	total := 0.0
	pkgs := make([]CreditPackage, 0, len(details))
	for _, entry := range details {
		e, ok2 := entry.(map[string]any)
		if !ok2 {
			continue
		}
		remaining := looseAmount(e["remaining_amount"])
		if remaining == nil {
			continue
		}
		total += *remaining
		pkgTotal := *remaining
		if orig := looseAmount(e["initial_amount"]); orig != nil && *orig > 0 {
			pkgTotal = *orig
		} else if orig := looseAmount(e["total_amount"]); orig != nil && *orig > 0 {
			pkgTotal = *orig
		}
		name := firstNonEmpty(jsonStringField(e, "package_name"), jsonStringField(e, "source_name"), jsonStringField(e, "source"), "积分包")
		pkg := CreditPackage{
			Name:      name,
			Unit:      "credit",
			Total:     roundCredits(pkgTotal),
			Remaining: roundCredits(*remaining),
			Used:      roundCredits(pkgTotal - *remaining),
			Active:    *remaining > 0,
		}
		if exp := jsonNumberField(e, "expire_at_ms"); exp > 0 {
			expMs := int64(exp)
			if expMs <= 1e12 {
				expMs *= 1000
			}
			pkg.DeductionEndTime = expMs
			pkg.ExpiresAt = time.UnixMilli(expMs).UTC().Format(time.RFC3339)
		} else if exp := jsonNumberField(e, "expire_at"); exp > 0 {
			expMs := int64(exp)
			if expMs <= 1e12 {
				expMs *= 1000
			}
			pkg.DeductionEndTime = expMs
			pkg.ExpiresAt = time.UnixMilli(expMs).UTC().Format(time.RFC3339)
		}
		pkgs = append(pkgs, pkg)
	}
	return &CreditBalance{Total: roundCredits(total), Packages: pkgs, IsCredit: true}, nil
}

// looseAmount parses money amounts tolerating string forms ("800.00").
// ⚠️ Empty string → nil (Number(”) = 0 would misread empty as zero).
func looseAmount(v any) *float64 {
	switch t := v.(type) {
	case float64:
		f := t
		return &f
	case string:
		trimmed := strings.TrimSpace(t)
		if trimmed == "" {
			return nil
		}
		if isAllDigits(trimmed) || strings.Contains(trimmed, ".") && isAllDigits(strings.Replace(trimmed, ".", "", 1)) {
			var f float64
			if err := json.Unmarshal([]byte(trimmed), &f); err == nil {
				return &f
			}
		}
	}
	return nil
}

// minimaxAugment: header family swap (Authorization Bearer only — no
// x-api-key, and NO anthropic-version: 实测不需要，ref minimax.ts 同款判据)
// plus the protocol bridge.
//
// ⚠️ 进站 `/v1/messages`（Anthropic 原生）→ body 原样透传（只补 stream:true：
// 上游只实现了流式分支）；进站 OpenAI chat-completions 家族 → 转成 Anthropic
// Messages 体（用户实测：直接把 OpenAI 体发给上游会 404/参数错）。
func (m *Manager) minimaxAugment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	cred, err := m.minimaxCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	for k, v := range MinimaxInferHeaders(cred) {
		r.Header.Set(k, v)
	}
	return minimaxBuildRequest(minimaxIsAnthropicEntry(minimaxEntryPathOf(r)), body, upstreamModel)
}

// minimaxCredentialFor resolves + parses a minimax credential.
func (m *Manager) minimaxCredentialFor(accountID string) (*MinimaxCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "minimax" && acc.Provider != "minimaxintl") {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return nil, errCredentialMissing(accountID)
	}
	var cred MinimaxCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("jethub: parse minimax credential %s: %w", accountID, err)
	}
	if cred.AccessToken == "" {
		return nil, errCredentialMissing(accountID)
	}
	return &cred, nil
}

// SubmitMinimaxDeviceLogin persists a finished device flow (device-code login
// has no local callback; the UI polls /status with loginId).
func (m *Manager) SubmitMinimaxDeviceLogin(ctx context.Context, accountID string, grant *minimaxDeviceAuthorization) (*MinimaxCredential, error) {
	cred, err := m.PollMinimaxDeviceToken(ctx, grant)
	if err != nil {
		return nil, err
	}
	if err := m.CompleteMinimaxLogin(accountID, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

// CompleteMinimaxLogin persists the credential.
func (m *Manager) CompleteMinimaxLogin(accountID string, cred *MinimaxCredential) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	// 身份回填（ref 9c266b8）：登录响应体不含身份，必须另查 user/info 落盘
	// nickname / user_id / real_user_id——real_user_id 是签到签名的必需输入。
	// 尽力而为：失败不阻塞登录（展示信息），签到侧对缺失 fail-closed。
	if id := m.fetchMinimaxUserIdentity(context.Background(), acc.Provider, cred); id != nil {
		if cred.Nickname == "" {
			cred.Nickname = id.Name
		}
		if cred.UserID == "" {
			cred.UserID = id.UserID
		}
		if cred.RealUserID == "" {
			cred.RealUserID = id.RealUserID
		}
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, MinimaxExpiresAtMs(cred), MinimaxRefreshable(cred)); err != nil {
		return err
	}
	return nil
}

func init() {
	RegisterRefreshRunner("minimax", func(ctx context.Context, m *Manager) {
		m.RefreshAllMinimax(ctx)
	})
}

// RefreshMinimaxAccount renews one stored credential with per-ref lock,
// identity preservation (Nickname/UserID/AccountID) and RT history stack.
func (m *Manager) RefreshMinimaxAccount(ctx context.Context, accountID string) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	mu := m.refreshLockFor(acc.Provider, acc.CredentialRef)
	mu.Lock()
	defer mu.Unlock()

	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return fmt.Errorf("jethub: credential missing for %s", accountID)
	}
	var cred MinimaxCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return fmt.Errorf("jethub: parse minimax credential %s: %w", accountID, err)
	}
	if !MinimaxRefreshable(&cred) {
		if acc.Refreshable {
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
		}
		return ErrRefreshTokenExpired
	}
	refreshed, err := m.RefreshMinimaxCredentialFor(ctx, acc.Provider, &cred)
	if err != nil {
		if err == ErrRefreshTokenExpired && acc.Refreshable {
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
		}
		return err
	}
	// 继承身份字段（防止续期覆盖抹掉 Nickname / UserID / AccountID）
	if refreshed.Nickname == "" {
		refreshed.Nickname = cred.Nickname
	}
	if refreshed.UserID == "" {
		refreshed.UserID = cred.UserID
	}
	if refreshed.RealUserID == "" {
		refreshed.RealUserID = cred.RealUserID
	}
	if refreshed.AccountID == "" {
		refreshed.AccountID = cred.AccountID
	}
	// 身份自愈补写（ref 9c266b8 的 repairAccountNicknames 同款）：存量凭据
	// 缺 real_user_id 时（签到签名必需），续期 opportunistically 补一次。
	if refreshed.Nickname == "" || refreshed.UserID == "" || refreshed.RealUserID == "" {
		if id := m.fetchMinimaxUserIdentity(ctx, acc.Provider, refreshed); id != nil {
			if refreshed.Nickname == "" {
				refreshed.Nickname = id.Name
			}
			if refreshed.UserID == "" {
				refreshed.UserID = id.UserID
			}
			if refreshed.RealUserID == "" {
				refreshed.RealUserID = id.RealUserID
			}
		}
	}
	// 保留最近 3 代历史 RT 栈（ref 05802276）
	if cred.RefreshToken != "" && cred.RefreshToken != refreshed.RefreshToken {
		prev := append([]string{cred.RefreshToken}, cred.PreviousRefreshTokens...)
		if len(prev) > 3 {
			prev = prev[:3]
		}
		refreshed.PreviousRefreshTokens = prev
	} else {
		refreshed.PreviousRefreshTokens = cred.PreviousRefreshTokens
	}
	credJSON, err := json.Marshal(refreshed)
	if err != nil {
		return err
	}
	return m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, MinimaxExpiresAtMs(refreshed), MinimaxRefreshable(refreshed))
}

// RefreshAllMinimax 周期性对账并续期即将过期的 minimax / minimaxintl 账号。
func (m *Manager) RefreshAllMinimax(ctx context.Context) {
	now := nowMillis()
	for _, provider := range []string{"minimax", "minimaxintl"} {
		for _, acc := range m.Accounts(provider) {
			cred, err := m.minimaxCredentialFor(acc.ID)
			if err != nil || cred == nil {
				continue
			}
			want := MinimaxRefreshable(cred)
			if acc.Refreshable != want {
				_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Refreshable = want })
			}
			if !want {
				continue
			}
			exp := MinimaxExpiresAtMs(cred)
			if exp > 0 && exp-now > time.Hour.Milliseconds() {
				continue
			}
			if err := m.RefreshMinimaxAccount(ctx, acc.ID); err != nil && m.logger != nil {
				m.logger.Warn("[jethub] %s 账号 %s 续期失败: %v", provider, acc.ID, err)
			}
		}
	}
}
