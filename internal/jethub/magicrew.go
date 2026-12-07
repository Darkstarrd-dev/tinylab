package jethub

// Magicrew（国内站「超级麦吉」letsmagic.cn + 国际站「MagiCrew」magicrew.ai）完整适配实现。
//
// 对齐 ref/deepseek-harness-codearts/src/magicrew-product.ts / magicrew-auth.ts /
// magicrew-catalog.ts / magicrew-credits.ts / magicrew-checkin.ts / magicrew-browser-login.ts：
//   - 双站参数化（magicrew / magicrewintl），账号体系物理隔离；
//   - 全仓唯一真实 Chrome build UA（Chrome/141.0.7390.55，禁 .0.0.0 规避阿里 WAF 405）
//     + Origin + Referer（缺 Referer 网关回 403 空体）；
//   - 三层凭据：jwt (30d 业务 API) + apiKey (mgw_ 2h 推理) + refreshToken (7d 一次性轮换)；
//     续期经 m.refreshLockFor 串行执行 PUT /api/v1/model-gateway/tokens（不带 JWT）；
//   - 推理：OpenAI SSE，max_tokens >= 512，reasoning_effort ∈ {none, high}，
//     拦截 HTTP 200 + JSON {code != 1000} 业务错误信封（特别是 code:403 "token无效"）；
//   - 余额：GET /api/v1/quota/points/total（无时区 expires_at 按 UTC+8 解析并回读防越界），
//     限时包 + 永久残差，接入 permanentLockProviders；
//   - 签到：POST /api/v1/login-gift（必带空串 "" body）；国内新人任务 GET/PUT /api/v1/onboarding/tasks
//     （跳过 9303 first_ai_work）；
//   - 登录两路：① chromedp 原子读取 localStorage（裸键/MAGIC:user: 前缀键逐对回退）自动签发 mgw_ key；
//     ② 手填 JWT + organizationCode。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

const (
	// magicrewUserAgent 全仓唯一真实 Chrome build UA（禁 .0.0.0 规避国际站阿里 WAF 405）。
	magicrewUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.7390.55 Safari/537.36"

	magicrewGatewayTokensPath   = "/api/v1/model-gateway/tokens"
	magicrewModelsPath          = "/api/v1/flows/models"
	magicrewPointsPath          = "/api/v1/quota/points/total"
	magicrewChatPath            = "/v1/chat/completions"
	magicrewLoginGiftPath       = "/api/v1/login-gift"
	magicrewOnboardingTasksPath = "/api/v1/onboarding/tasks"
	magicrewProfilePath         = "/api/v1/contact/accounts/me/users"

	magicrewOKCode         = 1000
	magicrewCodeNotManual  = 9303
	magicrewMinMaxTokens   = 512
)

type magicrewProduct struct {
	ID                string
	Site              string
	DisplayName       string
	Host              string
	WebOrigin         string
	NeedsOrgOnGateway bool
}

var magicrewProducts = map[string]*magicrewProduct{
	"magicrew": {
		ID:                "magicrew",
		Site:              "cn",
		DisplayName:       "超级麦吉",
		Host:              "https://i-magic-service.letsmagic.cn",
		WebOrigin:         "https://www.letsmagic.cn",
		NeedsOrgOnGateway: false,
	},
	"magicrewintl": {
		ID:                "magicrewintl",
		Site:              "intl",
		DisplayName:       "MagiCrew",
		Host:              "https://magic-service.magicrew.ai",
		WebOrigin:         "https://www.magicrew.ai",
		NeedsOrgOnGateway: true,
	},
}

func magicrewProductFor(provider string) *magicrewProduct {
	if p, ok := magicrewProducts[provider]; ok {
		return p
	}
	return magicrewProducts["magicrew"]
}

// MagicrewCredential 持久化凭据结构（1:1 对齐上游 src/magicrew-auth.ts）。
type MagicrewCredential struct {
	JWT                   string `json:"jwt"`
	OrganizationCode      string `json:"organizationCode"`
	APIKey                string `json:"apiKey,omitempty"`
	APIKeyExpiresAt       int64  `json:"apiKeyExpiresAt,omitempty"`
	RefreshToken          string `json:"refreshToken,omitempty"`
	RefreshTokenExpiresAt int64  `json:"refreshTokenExpiresAt,omitempty"`
	Phone                 string `json:"phone,omitempty"`
	Nickname              string `json:"nickname,omitempty"`
}

func init() {
	extract := func(cred jsonRaw) (string, error) {
		var c MagicrewCredential
		if err := jsonUnmarshal(cred, &c); err != nil {
			return "", fmt.Errorf("jethub: parse magicrew credential: %w", err)
		}
		if strings.TrimSpace(c.APIKey) != "" {
			return strings.TrimSpace(c.APIKey), nil
		}
		return strings.TrimSpace(c.JWT), nil
	}
	RegisterTokenExtractor("magicrew", extract)
	RegisterTokenExtractor("magicrewintl", extract)
	RegisterRefreshRunner("magicrew", func(ctx context.Context, m *Manager) {
		m.RefreshAllMagicrew(ctx, "magicrew")
	})
	RegisterRefreshRunner("magicrewintl", func(ctx context.Context, m *Manager) {
		m.RefreshAllMagicrew(ctx, "magicrewintl")
	})
}

func (m *Manager) magicrewCredentialFor(accountID string) (*MagicrewCredential, *magicrewProduct, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "magicrew" && acc.Provider != "magicrewintl") {
		return nil, nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return nil, nil, errCredentialMissing(accountID)
	}
	var cred MagicrewCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, nil, fmt.Errorf("jethub: parse %s credential %s: %w", acc.Provider, accountID, err)
	}
	if strings.TrimSpace(cred.JWT) == "" && strings.TrimSpace(cred.APIKey) == "" {
		return nil, nil, errCredentialMissing(accountID)
	}
	return &cred, magicrewProductFor(acc.Provider), nil
}

// magicrewJWTExpMs 解析 JWT 的 exp（毫秒），失败返回 0。
func magicrewJWTExpMs(token string) int64 {
	token = strings.TrimPrefix(strings.TrimSpace(token), "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var payload struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Exp <= 0 {
		return 0
	}
	if payload.Exp > 1e12 {
		return payload.Exp
	}
	return payload.Exp * 1000
}

func magicrewExpiresAtMs(c *MagicrewCredential) int64 {
	if c == nil {
		return 0
	}
	if c.APIKeyExpiresAt > 0 {
		if c.APIKeyExpiresAt > 1e12 {
			return c.APIKeyExpiresAt
		}
		return c.APIKeyExpiresAt * 1000
	}
	return magicrewJWTExpMs(c.JWT)
}

func setMagicrewCommonHeaders(req *http.Request, prod *magicrewProduct, bearer, orgCode string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", magicrewUserAgent)
	req.Header.Set("Origin", prod.WebOrigin)
	req.Header.Set("Referer", prod.WebOrigin+"/")
	if strings.TrimSpace(bearer) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearer))
	}
	if strings.TrimSpace(orgCode) != "" {
		req.Header.Set("organization-code", strings.TrimSpace(orgCode))
	}
}

var magicrewDecimalRe = regexp.MustCompile(`^-?\d+(?:\.\d+)?$`)

func magicrewParseCode(raw any) (int, bool) {
	switch v := raw.(type) {
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return int(v), true
		}
	case string:
		s := strings.TrimSpace(v)
		if magicrewDecimalRe.MatchString(s) {
			if n, err := strconv.Atoi(s); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

func magicrewParseSignedDecimal(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v, true
		}
	case string:
		s := strings.TrimSpace(v)
		if magicrewDecimalRe.MatchString(s) {
			if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, true
			}
		}
	}
	return 0, false
}

var magicrewExpiresAtRe = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2}):(\d{2})$`)

// magicrewParseExpiresAt 将上游无时区字符串 "2026-11-27 13:47:42" 按 UTC+8 解析并回读校验，越界返回 0。
func magicrewParseExpiresAt(text string) int64 {
	m := magicrewExpiresAtRe.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) != 7 {
		return 0
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	second, _ := strconv.Atoi(m[6])
	loc := time.FixedZone("CST", 8*3600)
	t := time.Date(year, time.Month(month), day, hour, minute, second, 0, loc)
	// 回读校验防越界日期静默归一化（如 2026-13-45）
	if t.Year() != year || int(t.Month()) != month || t.Day() != day ||
		t.Hour() != hour || t.Minute() != minute || t.Second() != second {
		return 0
	}
	return t.UnixMilli()
}

// --- Gateway Key 签发与一次性 RefreshToken 串行续期 ---

type magicrewGatewayKey struct {
	APIKey                string
	RefreshToken          string
	APIKeyExpiresAt       int64
	RefreshTokenExpiresAt int64
}

func (m *Manager) magicrewCallJSON(ctx context.Context, prod *magicrewProduct, method, path, bearer, orgCode string, rawBody []byte) (int, map[string]any, error) {
	var bodyReader io.Reader
	if rawBody != nil {
		bodyReader = bytes.NewReader(rawBody)
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, method, prod.Host+path, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	setMagicrewCommonHeaders(req, prod, bearer, orgCode)
	resp, err := m.httpClient(prod.ID).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("网络异常：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return resp.StatusCode, nil, fmt.Errorf("HTTP %d（空响应）", resp.StatusCode)
		}
		return resp.StatusCode, map[string]any{}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if strings.HasPrefix(trimmed, "<") {
			return resp.StatusCode, nil, fmt.Errorf("上游返回 HTML 拦截页（HTTP %d，请检查代理或稍后重试）", resp.StatusCode)
		}
		return resp.StatusCode, nil, fmt.Errorf("上游返回的不是 JSON（HTTP %d）：%.160s", resp.StatusCode, trimmed)
	}
	if code, ok := magicrewParseCode(parsed["code"]); ok && code != magicrewOKCode {
		msg := strings.TrimSpace(jsonStringField(parsed, "message"))
		if msg == "" {
			msg = fmt.Sprintf("业务码 %d", code)
		}
		return resp.StatusCode, parsed, fmt.Errorf("%s", msg)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(jsonStringField(parsed, "message"))
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return resp.StatusCode, parsed, fmt.Errorf("%s", msg)
	}
	return resp.StatusCode, parsed, nil
}

func parseMagicrewGatewayKeyData(parsed map[string]any) (*magicrewGatewayKey, error) {
	data, _ := parsed["data"].(map[string]any)
	if data == nil {
		data = parsed
	}
	apiKey := strings.TrimSpace(jsonStringField(data, "api_key"))
	if apiKey == "" {
		return nil, errors.New("未返回 api_key")
	}
	normalizeExp := func(v float64) int64 {
		n := int64(v)
		if n <= 0 {
			return 0
		}
		if n > 1e12 {
			return n
		}
		return n * 1000
	}
	return &magicrewGatewayKey{
		APIKey:                apiKey,
		RefreshToken:          strings.TrimSpace(jsonStringField(data, "refresh_token")),
		APIKeyExpiresAt:       normalizeExp(jsonNumberField(data, "api_key_expires_at")),
		RefreshTokenExpiresAt: normalizeExp(jsonNumberField(data, "refresh_token_expires_at")),
	}, nil
}

// issueMagicrewGatewayKey 用登录 JWT 签发一把 2h 的 mgw_ 网关密钥（仅限登录与无 RT 兜底）。
func (m *Manager) issueMagicrewGatewayKey(ctx context.Context, prod *magicrewProduct, jwt, orgCode string) (*magicrewGatewayKey, error) {
	_, parsed, err := m.magicrewCallJSON(ctx, prod, http.MethodPost, magicrewGatewayTokensPath, jwt, orgCode, []byte(`{}`))
	if err != nil {
		return nil, fmt.Errorf("签发网关密钥失败：%w", err)
	}
	return parseMagicrewGatewayKeyData(parsed)
}

// refreshMagicrewGatewayKey 用一次性 refresh_token 串行续期（PUT，不带 JWT）。
func (m *Manager) refreshMagicrewGatewayKey(ctx context.Context, prod *magicrewProduct, refreshToken string) (*magicrewGatewayKey, error) {
	body, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	_, parsed, err := m.magicrewCallJSON(ctx, prod, http.MethodPut, magicrewGatewayTokensPath, "", "", body)
	if err != nil {
		return nil, fmt.Errorf("续期网关密钥失败：%w", err)
	}
	return parseMagicrewGatewayKeyData(parsed)
}

// RefreshMagicrewAccount 串行续期 Magicrew（国内/国际站）2h mgw_ 网关密钥。
func (m *Manager) RefreshMagicrewAccount(ctx context.Context, accountID string) error {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "magicrew" && acc.Provider != "magicrewintl") {
		return ErrNotFound
	}
	mu := m.refreshLockFor(acc.Provider, acc.CredentialRef)
	mu.Lock()
	defer mu.Unlock()

	cred, prod, err := m.magicrewCredentialFor(accountID)
	if err != nil {
		return err
	}
	var issued *magicrewGatewayKey
	if strings.TrimSpace(cred.RefreshToken) != "" {
		issued, err = m.refreshMagicrewGatewayKey(ctx, prod, cred.RefreshToken)
		// 若 refresh_token 失效但 30d JWT 仍在，尝试用 JWT 重新签发一把
		if err != nil && strings.TrimSpace(cred.JWT) != "" {
			if reissued, rerr := m.issueMagicrewGatewayKey(ctx, prod, cred.JWT, cred.OrganizationCode); rerr == nil {
				issued, err = reissued, nil
			}
		}
	} else if strings.TrimSpace(cred.JWT) != "" {
		issued, err = m.issueMagicrewGatewayKey(ctx, prod, cred.JWT, cred.OrganizationCode)
	} else {
		return ErrRefreshTokenExpired
	}
	if err != nil {
		return err
	}
	cred.APIKey = issued.APIKey
	if issued.RefreshToken != "" {
		cred.RefreshToken = issued.RefreshToken
	}
	if issued.APIKeyExpiresAt > 0 {
		cred.APIKeyExpiresAt = issued.APIKeyExpiresAt
	}
	if issued.RefreshTokenExpiresAt > 0 {
		cred.RefreshTokenExpiresAt = issued.RefreshTokenExpiresAt
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	return m.SetCredential(acc.Provider, acc.CredentialRef, raw, magicrewExpiresAtMs(cred), cred.RefreshToken != "" || cred.JWT != "")
}

// RefreshAllMagicrew 周期性对账并提前 20 分钟续期 2h 短寿命 mgw_ 密钥。
func (m *Manager) RefreshAllMagicrew(ctx context.Context, provider string) {
	now := nowMillis()
	leadMs := (20 * time.Minute).Milliseconds()
	for _, acc := range m.Accounts(provider) {
		cred, _, err := m.magicrewCredentialFor(acc.ID)
		if err != nil || cred == nil {
			continue
		}
		want := cred.RefreshToken != "" || cred.JWT != ""
		if acc.Refreshable != want {
			_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Refreshable = want })
		}
		if !want {
			continue
		}
		exp := magicrewExpiresAtMs(cred)
		if cred.APIKey != "" && exp > 0 && exp-now > leadMs {
			continue
		}
		if err := m.RefreshMagicrewAccount(ctx, acc.ID); err != nil && m.logger != nil {
			m.logger.Warn("[jethub] %s 账号 %s 续期失败: %v", provider, acc.ID, err)
		}
	}
}

// --- 推理增广与响应拦截 ---

func (m *Manager) magicrewAugment(r *http.Request, body []byte, _, keyID, _ string) ([]byte, error) {
	cred, prod, err := m.magicrewCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(cred.APIKey)
	if token == "" {
		token = strings.TrimSpace(cred.JWT)
	}
	setMagicrewCommonHeaders(r, prod, token, cred.OrganizationCode)
	if r.Header.Get("Accept") == "" {
		r.Header.Set("Accept", "text/event-stream")
	}
	if len(body) > 0 {
		var payload map[string]any
		if json.Unmarshal(body, &payload) == nil && payload != nil {
			modified := false
			// max_tokens 下限 512（防止 64 token 被 reasoning 吃满导致正文空串）
			if mt, ok := payload["max_tokens"].(float64); ok && mt > 0 && mt < magicrewMinMaxTokens {
				payload["max_tokens"] = magicrewMinMaxTokens
				modified = true
			}
			// reasoning_effort 白名单：仅放行 none / high，其余非法值上游 400
			if eff, ok := payload["reasoning_effort"].(string); ok {
				norm := strings.ToLower(strings.TrimSpace(eff))
				if norm != "none" && norm != "high" {
					delete(payload, "reasoning_effort")
					modified = true
				} else if norm != eff {
					payload["reasoning_effort"] = norm
					modified = true
				}
			}
			if sanitizeOpenAITools(payload, false) {
				modified = true
			}
			if modified {
				if out, err := json.Marshal(payload); err == nil {
					body = out
				}
			}
		}
	}
	return body, nil
}

func (m *Manager) magicrewInterceptResponse(resp *http.Response, accountID, _ string, isStream bool) (io.Reader, int64, error) {
	if resp == nil || resp.Body == nil {
		return nil, 0, nil
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("magicrew: 积分不足（HTTP 402）：%.160s", strings.TrimSpace(string(raw))),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/html") {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, 0, fmt.Errorf("magicrew: 上游返回 HTML 拦截页（非推理流）：%.160s", strings.TrimSpace(string(raw)))
	}
	// 拦截 HTTP 200 + application/json 隐藏业务错误信封（如 {"code":403,"message":"token无效"}）
	if strings.Contains(ct, "application/json") && isStream {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		var env map[string]any
		if json.Unmarshal(raw, &env) == nil && env != nil {
			if code, ok := magicrewParseCode(env["code"]); ok && code != magicrewOKCode {
				msg := strings.TrimSpace(jsonStringField(env, "message"))
				lower := strings.ToLower(msg)
				if strings.Contains(lower, "token无效") || strings.Contains(lower, "token invalid") || strings.Contains(lower, "unauthorized") {
					go func() { _ = m.RefreshMagicrewAccount(context.Background(), accountID) }()
					return nil, 0, fmt.Errorf("magicrew: 网关密钥失效（code=%d %s），已触发后台续期", code, msg)
				}
				if strings.Contains(lower, "积分") || strings.Contains(lower, "额度") || strings.Contains(lower, "insufficient") || strings.Contains(lower, "quota") {
					return nil, 0, &upstreamerr.BillingLockError{
						Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
						Reason: fmt.Sprintf("magicrew: 积分不足（code=%d %s）", code, msg),
					}
				}
				return nil, 0, fmt.Errorf("magicrew: 上游业务错误（code=%d %s）", code, msg)
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
	}
	return nil, 0, nil
}

// --- 余额、每日登录积分与国内新人任务 ---

// MagicrewBalance 查询超级麦吉 / MagiCrew 积分余额（多包到期 + 永久残差）。
func (m *Manager) MagicrewBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, prod, err := m.magicrewCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cred.JWT) == "" {
		return nil, errors.New("缺少网页 JWT，无法查询积分（请重新登录）")
	}
	if prod.NeedsOrgOnGateway && strings.TrimSpace(cred.OrganizationCode) == "" {
		return nil, fmt.Errorf("%s 缺少组织码（organizationCode），请在网页端选中组织后重新登录", prod.DisplayName)
	}
	_, parsed, err := m.magicrewCallJSON(ctx, prod, http.MethodGet, magicrewPointsPath, cred.JWT, cred.OrganizationCode, nil)
	if err != nil {
		return nil, fmt.Errorf("积分查询失败：%w", err)
	}
	data, _ := parsed["data"].(map[string]any)
	if data == nil {
		data = parsed
	}
	total, ok := magicrewParseSignedDecimal(data["total_points"])
	if !ok {
		return nil, errors.New("积分查询失败（响应缺少可解析的 total_points）")
	}
	rawBatches, _ := data["expiring_quota_details"].([]any)
	var pkgs []CreditPackage
	var timedSum float64
	for _, item := range rawBatches {
		b, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rem, ok := magicrewParseSignedDecimal(b["remaining_points"])
		if !ok || rem <= 0 {
			continue
		}
		timedSum += rem
		expMs := magicrewParseExpiresAt(jsonStringField(b, "expires_at"))
		pkgs = append(pkgs, CreditPackage{
			Name:             "限时积分",
			Unit:             "credit",
			Remaining:        roundCredits(rem),
			Total:            roundCredits(rem),
			Used:             0,
			Active:           true,
			DeductionEndTime: expMs,
		})
	}
	// 残差 = total - Σ限时积分，归永久积分包
	permanent := roundCredits(total - timedSum)
	if permanent > 0 {
		pkgs = append(pkgs, CreditPackage{
			Name:      "永久积分",
			Unit:      "credit",
			Remaining: permanent,
			Total:     permanent,
			Used:      0,
			Active:    true,
		})
	}
	bal := &CreditBalance{
		Total:    roundCredits(total),
		Packages: pkgs,
		IsCredit: true,
	}
	m.RecordAccountBalance(prod.ID, accountID, bal)
	return bal, nil
}

// ClaimMagicrewDaily 领取每日登录积分（POST /api/v1/login-gift，必带空串 "" body）。
func (m *Manager) ClaimMagicrewDaily(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	cred, prod, err := m.magicrewCredentialFor(accountID)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	if strings.TrimSpace(cred.JWT) == "" {
		return &ClaimOutcome{Kind: "failed", Message: "缺少网页 JWT，请重新登录"}, nil
	}
	if prod.NeedsOrgOnGateway && strings.TrimSpace(cred.OrganizationCode) == "" {
		return &ClaimOutcome{
			Kind:    "failed",
			Message: fmt.Sprintf("%s 缺少组织码（organizationCode），请在网页端选中一个组织后重新登录", prod.DisplayName),
		}, nil
	}
	// ⚠️ 必须带空串 "" body（不是 nil），Go 服务端校验请求体存在。
	_, parsed, err := m.magicrewCallJSON(ctx, prod, http.MethodPost, magicrewLoginGiftPath, cred.JWT, cred.OrganizationCode, []byte(""))
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "领取每日登录积分失败：" + err.Error()}, nil
	}
	data, _ := parsed["data"].(map[string]any)
	if data == nil {
		data = parsed
	}
	granted, _ := data["granted"].(bool)
	amt, _ := magicrewParseSignedDecimal(data["point_amount"])
	msg := strings.TrimSpace(jsonStringField(data, "message"))
	if !granted {
		if msg == "" {
			msg = "今日已领取登录积分"
		}
		return &ClaimOutcome{Kind: "already-claimed", Message: msg}, nil
	}
	if msg == "" {
		msg = fmt.Sprintf("成功领取每日登录积分 +%.0f", amt)
	}
	return &ClaimOutcome{
		Kind:    "claimed",
		Credit:  roundCredits(amt),
		Unit:    "credit",
		Message: msg,
	}, nil
}

// ClaimMagicrewOnboarding 领取国内站新手引导任务奖励（跳过 9303 first_ai_work，国际站 0 项不误报成功）。
func (m *Manager) ClaimMagicrewOnboarding(ctx context.Context, accountID string) (map[string]any, error) {
	cred, prod, err := m.magicrewCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cred.JWT) == "" {
		return nil, errors.New("缺少网页 JWT，请重新登录")
	}
	if prod.NeedsOrgOnGateway && strings.TrimSpace(cred.OrganizationCode) == "" {
		return nil, fmt.Errorf("%s 缺少组织码（organizationCode）", prod.DisplayName)
	}
	_, parsed, err := m.magicrewCallJSON(ctx, prod, http.MethodGet, magicrewOnboardingTasksPath, cred.JWT, cred.OrganizationCode, nil)
	if err != nil {
		return nil, fmt.Errorf("查询新人引导任务失败：%w", err)
	}
	data, _ := parsed["data"].(map[string]any)
	rawTasks, _ := data["tasks"].([]any)
	if len(rawTasks) == 0 {
		return map[string]any{
			"total":          0,
			"claimed":        0,
			"skipped":        0,
			"earned":         0,
			"manualRequired": []string{},
			"message":        "当前账号无可用新手引导任务",
		}, nil
	}
	var claimed, skipped int
	var earned float64
	var manualRequired []string
	var errs []string
	for _, raw := range rawTasks {
		t, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		code := strings.TrimSpace(jsonStringField(t, "code"))
		if code == "" {
			continue
		}
		status := strings.TrimSpace(jsonStringField(t, "status"))
		rewardStatus := strings.TrimSpace(jsonStringField(t, "reward_status"))
		if status == "COMPLETED" || rewardStatus == "GRANTED" {
			skipped++
			continue
		}
		if code == "first_ai_work" {
			manualRequired = append(manualRequired, code)
			continue
		}
		pts, _ := magicrewParseSignedDecimal(t["points"])
		_, putParsed, putErr := m.magicrewCallJSON(ctx, prod, http.MethodPut, magicrewOnboardingTasksPath+"/"+code+"/completion", cred.JWT, cred.OrganizationCode, []byte(`{}`))
		if putErr != nil {
			if c, ok := magicrewParseCode(putParsed["code"]); ok && c == magicrewCodeNotManual {
				manualRequired = append(manualRequired, code)
				continue
			}
			errs = append(errs, code+": "+putErr.Error())
			continue
		}
		claimed++
		if pdata, ok := putParsed["data"].(map[string]any); ok {
			if p, ok := magicrewParseSignedDecimal(pdata["points"]); ok && p > 0 {
				pts = p
			}
		}
		earned += pts
	}
	return map[string]any{
		"total":          len(rawTasks),
		"claimed":        claimed,
		"skipped":        skipped,
		"earned":         roundCredits(earned),
		"manualRequired": manualRequired,
		"errors":         errs,
	}, nil
}

// --- 登录：手动粘贴 JWT+OrgCode + CDP 独立 profile 原子读取 localStorage ---

func (m *Manager) fetchMagicrewProfileNickname(ctx context.Context, prod *magicrewProduct, jwt, orgCode string) string {
	tctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	_, parsed, err := m.magicrewCallJSON(tctx, prod, http.MethodGet, magicrewProfilePath, jwt, orgCode, nil)
	if err != nil {
		return ""
	}
	data, _ := parsed["data"].(map[string]any)
	if data == nil {
		return ""
	}
	if items, ok := data["items"].([]any); ok {
		for _, item := range items {
			if u, ok := item.(map[string]any); ok {
				if n := firstNonEmpty(jsonStringField(u, "nickname"), jsonStringField(u, "real_name"), jsonStringField(u, "name")); n != "" {
					return strings.TrimSpace(n)
				}
			}
		}
	}
	return strings.TrimSpace(firstNonEmpty(jsonStringField(data, "nickname"), jsonStringField(data, "name")))
}

// AddMagicrewAccount 通过手填 JWT + OrganizationCode 添加或复用超级麦吉 / MagiCrew 账号。
func (m *Manager) AddMagicrewAccount(provider, jwt, orgCode, nickname string) (string, bool, error) {
	if provider != "magicrew" && provider != "magicrewintl" {
		return "", false, fmt.Errorf("unknown magicrew provider %q", provider)
	}
	prod := magicrewProductFor(provider)
	jwt = strings.TrimPrefix(strings.TrimSpace(jwt), "Bearer ")
	orgCode = strings.TrimSpace(orgCode)
	if jwt == "" {
		return "", false, errors.New("JWT 不能为空")
	}
	if prod.NeedsOrgOnGateway && orgCode == "" {
		return "", false, errors.New("MagiCrew 国际版必须填写 organizationCode（组织码）")
	}
	issued, err := m.issueMagicrewGatewayKey(context.Background(), prod, jwt, orgCode)
	if err != nil {
		return "", false, err
	}
	nick := strings.TrimSpace(nickname)
	if nick == "" {
		nick = m.fetchMagicrewProfileNickname(context.Background(), prod, jwt, orgCode)
	}
	if nick == "" {
		nick = prod.DisplayName
	}
	cred := MagicrewCredential{
		JWT:                   jwt,
		OrganizationCode:      orgCode,
		APIKey:                issued.APIKey,
		APIKeyExpiresAt:       issued.APIKeyExpiresAt,
		RefreshToken:          issued.RefreshToken,
		RefreshTokenExpiresAt: issued.RefreshTokenExpiresAt,
		Nickname:              nick,
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return "", false, err
	}
	exp := magicrewExpiresAtMs(&cred)
	for _, acc := range m.Accounts(provider) {
		if existing, _, err := m.magicrewCredentialFor(acc.ID); err == nil && existing.JWT == jwt {
			if nick != "" {
				_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Nickname = nick })
			}
			_ = m.SetCredential(provider, acc.CredentialRef, raw, exp, cred.RefreshToken != "" || cred.JWT != "")
			return acc.ID, true, nil
		}
	}
	id, ref := NewAccountID(provider)
	if err := m.AddAccount(Account{
		ID:            id,
		Provider:      provider,
		Nickname:      nick,
		Enabled:       true,
		CredentialRef: ref,
		CreatedAt:     nowMillis(),
		Refreshable:   true,
	}); err != nil {
		return "", false, err
	}
	if err := m.SetCredential(provider, ref, raw, exp, true); err != nil {
		return "", false, err
	}
	return id, false, nil
}

// magicrewLocalStorageJS 一次性原子读取裸键与 MAGIC:user: 前缀键（避免逐键混配）。
const magicrewLocalStorageJS = `(() => {
  try {
    return JSON.stringify({
      a: localStorage.getItem('authorization'),
      ao: localStorage.getItem('MAGIC:user:authorization'),
      o: localStorage.getItem('organizationCode'),
      oo: localStorage.getItem('MAGIC:user:organizationCode'),
      t: localStorage.getItem('teamshareOrganizationCode'),
      to: localStorage.getItem('MAGIC:user:teamshareOrganizationCode'),
      n: localStorage.length
    });
  } catch (e) {
    return '';
  }
})()`

// parseMagicrewLocalStorage 逐对回退解析 localStorage（先裸键对，再 MAGIC:user: 对，绝不混配）。
func parseMagicrewLocalStorage(raw string, needsOrg bool) (jwt, org string, ok bool) {
	var doc struct {
		A  string `json:"a"`
		AO string `json:"ao"`
		O  string `json:"o"`
		OO string `json:"oo"`
		T  string `json:"t"`
		TO string `json:"to"`
	}
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return "", "", false
	}
	clean := func(s string) string {
		s = strings.TrimSpace(s)
		s = strings.Trim(s, `"`)
		return strings.TrimPrefix(strings.TrimSpace(s), "Bearer ")
	}
	// 第 1 对：裸键
	if a := clean(doc.A); a != "" {
		o := clean(doc.O)
		if o == "" {
			o = clean(doc.T)
		}
		if !needsOrg || o != "" {
			return a, o, true
		}
	}
	// 第 2 对：MAGIC:user: 前缀键
	if ao := clean(doc.AO); ao != "" {
		oo := clean(doc.OO)
		if oo == "" {
			oo = clean(doc.TO)
		}
		if !needsOrg || oo != "" {
			return ao, oo, true
		}
	}
	return "", "", false
}

// StartMagicrewBrowserLogin 启动独立 profile 的 Chromium 打开超级麦吉 / MagiCrew 官网，
// 原子读取 localStorage 中的 JWT 与 organizationCode，自动签发 mgw_ key 落盘。
func (m *Manager) StartMagicrewBrowserLogin(ctx context.Context, provider string) (*StartedLogin, error) {
	prod := magicrewProductFor(provider)
	resultCh := make(chan LoginOutcome, 1)
	runCtx, cancel := context.WithCancel(ctx)

	var proxyURL string
	if m.ProxyEnabled(prod.ID) && m.proxyURL != nil {
		proxyURL = m.proxyURL.String()
	}

	go func() {
		defer cancel()
		vals, err := runCDPCaptureFn(runCtx, cdpCaptureSpec{
			LoginURL:       prod.WebOrigin,
			ProxyURL:       proxyURL,
			Timeout:        4 * time.Minute,
			LocalStorageJS: magicrewLocalStorageJS,
			CheckLocalStorage: func(raw string) (map[string]string, bool) {
				jwt, org, ok := parseMagicrewLocalStorage(raw, prod.NeedsOrgOnGateway)
				if !ok {
					return nil, false
				}
				return map[string]string{"jwt": jwt, "org": org}, true
			},
		})
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		jwt := vals["jwt"]
		org := vals["org"]
		issued, err := m.issueMagicrewGatewayKey(context.Background(), prod, jwt, org)
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		nick := m.fetchMagicrewProfileNickname(context.Background(), prod, jwt, org)
		if nick == "" {
			nick = prod.DisplayName
		}
		cred := MagicrewCredential{
			JWT:                   jwt,
			OrganizationCode:      org,
			APIKey:                issued.APIKey,
			APIKeyExpiresAt:       issued.APIKeyExpiresAt,
			RefreshToken:          issued.RefreshToken,
			RefreshTokenExpiresAt: issued.RefreshTokenExpiresAt,
			Nickname:              nick,
		}
		credJSON, _ := json.Marshal(cred)
		resultCh <- LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      magicrewExpiresAtMs(&cred),
			Refreshable:    true,
		}
	}()

	return &StartedLogin{
		LoginURL: prod.WebOrigin,
		Result:   resultCh,
		cancel:   cancel,
	}, nil
}

// CompleteMagicrewBrowserLogin 将浏览器登录签发的 Magicrew 凭据落盘并更新昵称。
func (m *Manager) CompleteMagicrewBrowserLogin(provider, accountID string, credJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return errAccountNotFound(accountID)
	}
	var cred MagicrewCredential
	_ = json.Unmarshal(credJSON, &cred)
	if nick := strings.TrimSpace(cred.Nickname); nick != "" {
		_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = nick })
	}
	return m.SetCredential(provider, acc.CredentialRef, credJSON, expiresAt, refreshable)
}
