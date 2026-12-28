package jethub

// MonkeyCode（国内站 monkeycode-ai.com + 国际站 monkeycode-ai.net）完整适配实现。
//
// 对齐 ref/deepseek-harness-codearts/src/monkeycode-product.ts / monkeycode.ts /
// monkeycode-credits.ts / monkeycode-browser-login.ts：
//   - 双站参数化（monkeycode / monkeycodeintl），物理隔离账号池；
//   - 推理端点：POST https://proxy.monkeycode-ai.{com|net}/v1/messages（Anthropic Messages）；
//   - 认证头：x-api-key: oma_… + anthropic-version: 2023-06-01 +
//     X-OhMyAgent-Signature: v1=<hex HMAC-SHA256(signing_secret, prompt)>；
//     ⚠️ 签名必须在最终请求体序列化之后基于 4 级 prompt 提取顺序计算；
//   - 网关无 /v1/models（恒 405），目录为 9 条静态快照；
//   - 平台余额/订阅/每日签到走 Cookie（monkeycode_ai_session），余额单位千分之一积分（/1000），
//     每日签到复用 cap_pow.go 求解 Cap PoW；
//   - 登录两路：① chromedp 捕获 HttpOnly monkeycode_ai_session（须经 /api/v1/users/status
//     验证非匿名登录态）→ POST /api/v1/users/ohmyagent/api-keys 换 oma_ + signing_secret；
//     ② 手填 apiKey + signingSecret（+ 可选 sessionCookie）。

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

const (
	monkeycodeSessionCookieName    = "monkeycode_ai_session"
	monkeycodeAnthropicVersion     = "2023-06-01"
	monkeycodeGatewayMessagesPath  = "/messages"
	monkeycodeWalletPath           = "/api/v1/users/wallet"
	monkeycodeSubscriptionPath     = "/api/v1/users/subscription"
	monkeycodeProfilePath          = "/api/v1/users/status"
	monkeycodeCheckinPath          = "/api/v1/users/wallet/checkin"
	monkeycodeCaptchaChallengePath = "/api/v1/public/captcha/challenge"
	monkeycodeCaptchaRedeemPath    = "/api/v1/public/captcha/redeem"
	monkeycodeAPIKeysPath          = "/api/v1/users/ohmyagent/api-keys"
)

// monkeycodeDefaultSystemPrompt 是未提供 system 时注入的默认系统提示词
// （ref 253bc8a / bf4eb33）。
//
// ⚠️ **不能省略**：MonkeyCode 网关的签名对象是请求体里的 system 提示词，
// 且服务端要求它非空。OpenAI 兼容客户端可能只发 user 消息，这时如果
// payload 没有 system，网关会回 `403 invalid ohmyagent request` ——
// 看起来像账号失效，实际只是签名对象为空。
//
// 固定用这句与社区实现保持一致；它只在**完全没有 system**（含纯空白）时
// 使用，客户端自带的 system 永不被覆盖。
const monkeycodeDefaultSystemPrompt = "You are a helpful assistant."

type monkeycodeProduct struct {
	ID              string
	DisplayName     string
	GatewayBaseURL  string
	PlatformBaseURL string
	SessionHost     string
}

var monkeycodeProducts = map[string]*monkeycodeProduct{
	"monkeycode": {
		ID:              "monkeycode",
		DisplayName:     "MonkeyCode",
		GatewayBaseURL:  "https://proxy.monkeycode-ai.com/v1",
		PlatformBaseURL: "https://monkeycode-ai.com",
		SessionHost:     "monkeycode-ai.com",
	},
	"monkeycodeintl": {
		ID:              "monkeycodeintl",
		DisplayName:     "MonkeyCode (国际版)",
		GatewayBaseURL:  "https://proxy.monkeycode-ai.net/v1",
		PlatformBaseURL: "https://monkeycode-ai.net",
		SessionHost:     "monkeycode-ai.net",
	},
}

func monkeycodeProductFor(provider string) *monkeycodeProduct {
	if p, ok := monkeycodeProducts[provider]; ok {
		return p
	}
	return monkeycodeProducts["monkeycode"]
}

// MonkeycodeCredential 是 MonkeyCode（国内/国际站）持久化凭据（字段名 1:1 对齐上游）。
type MonkeycodeCredential struct {
	AccessToken   string `json:"access_token"`
	SigningSecret string `json:"signing_secret,omitempty"`
	Nickname      string `json:"nickname,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	SessionCookie string `json:"session_cookie,omitempty"`
	UserID        string `json:"user_id,omitempty"`
}

func init() {
	extract := func(cred jsonRaw) (string, error) {
		var c MonkeycodeCredential
		if err := jsonUnmarshal(cred, &c); err != nil {
			return "", fmt.Errorf("jethub: parse monkeycode credential: %w", err)
		}
		return c.AccessToken, nil
	}
	RegisterTokenExtractor("monkeycode", extract)
	RegisterTokenExtractor("monkeycodeintl", extract)
}

func maskMonkeycodeKey(key string) string {
	key = strings.TrimSpace(key)
	if len(key) < 12 {
		return ""
	}
	return key[:4] + "…" + key[len(key)-4:]
}

func (m *Manager) monkeycodeCredentialFor(accountID string) (*MonkeycodeCredential, *monkeycodeProduct, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "monkeycode" && acc.Provider != "monkeycodeintl") {
		return nil, nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return nil, nil, errCredentialMissing(accountID)
	}
	var cred MonkeycodeCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, nil, fmt.Errorf("jethub: parse %s credential %s: %w", acc.Provider, accountID, err)
	}
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, nil, errCredentialMissing(accountID)
	}
	return &cred, monkeycodeProductFor(acc.Provider), nil
}

// --- HMAC-SHA256 Prompt 签名（严格 4 级顺序，对齐 ref src/monkeycode.ts） ---

func monkeycodeTextOfBlock(block any) (string, bool) {
	if s, ok := block.(string); ok {
		return s, true
	}
	if obj, ok := block.(map[string]any); ok {
		if s, ok := obj["text"].(string); ok {
			return s, true
		}
	}
	return "", false
}

func monkeycodeFirstTextOfContent(content any) (string, bool) {
	if s, ok := content.(string); ok {
		return s, true
	}
	arr, ok := content.([]any)
	if !ok {
		return "", false
	}
	for _, block := range arr {
		if text, ok := monkeycodeTextOfBlock(block); ok {
			return text, true
		}
	}
	return "", false
}

// monkeycodeSigningPrompt 按严格 4 级顺序从序列化后的请求体提取签名用 prompt。
//
// ⚠️ 各级判空一律 **TrimSpace 后**判（ref bf4eb33）：`system: '   '` 这类
// 纯空白若原样下发，服务端 trim 后判空 ⇒ 403 复发。
func monkeycodeSigningPrompt(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	// ① 顶层 system：string 或数组首块 text
	if sys, ok := payload["system"].(string); ok && strings.TrimSpace(sys) != "" {
		return sys
	}
	if sysArr, ok := payload["system"].([]any); ok {
		if text, ok := monkeycodeFirstTextOfContent(sysArr); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	// ② 顶层 instructions：多块按 \n 全量 join
	if instr, ok := payload["instructions"].([]any); ok {
		var parts []string
		for _, block := range instr {
			if text, ok := monkeycodeFirstTextOfContent(block); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, text)
				continue
			}
			if text, ok := monkeycodeTextOfBlock(block); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	// ③ messages 首个 role === "system"
	if msgs, ok := payload["messages"].([]any); ok {
		for _, raw := range msgs {
			msg, ok := raw.(map[string]any)
			if !ok || msg["role"] != "system" {
				continue
			}
			if text, ok := monkeycodeFirstTextOfContent(msg["content"]); ok && strings.TrimSpace(text) != "" {
				return text
			}
		}
	}
	// ④ input 首个 role === "developer" | "system"
	if inputs, ok := payload["input"].([]any); ok {
		for _, raw := range inputs {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if msg["role"] != "developer" && msg["role"] != "system" {
				continue
			}
			if text, ok := monkeycodeFirstTextOfContent(msg["content"]); ok && strings.TrimSpace(text) != "" {
				return text
			}
		}
	}
	return ""
}

// monkeycodeGatewaySignature 计算 v1=<hex HMAC-SHA256(signingSecret, prompt)>。
func monkeycodeGatewaySignature(signingSecret, prompt string) string {
	mac := hmac.New(sha256.New, []byte(signingSecret))
	mac.Write([]byte(prompt))
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// --- 推理适配与响应拦截 ---

func (m *Manager) monkeycodeAugment(r *http.Request, body []byte, _, keyID, upstreamModel string) ([]byte, error) {
	cred, _, err := m.monkeycodeCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cred.SigningSecret) == "" {
		return nil, errors.New("jethub: monkeycode 账号缺少 signing_secret（无法生成网关签名，请重新登录或补填）")
	}
	out, err := minimaxBuildRequest(minimaxIsAnthropicEntry(minimaxEntryPathOf(r)), body, upstreamModel)
	if err != nil {
		return nil, err
	}
	// 签名必须基于最终序列化后的 body 计算。
	var parsed map[string]any
	_ = json.Unmarshal(out, &parsed)
	bodyChanged := false
	// R14 (issue #116): monkeycode-basic/deepseek-v4-flash 硬上限 max_tokens=65536，
	// 超过会回 502 InvalidParameter: Range of max_tokens should be [1, 65536]。
	if parsed != nil && upstreamModel == "monkeycode-basic/deepseek-v4-flash" {
		if mt, ok := parsed["max_tokens"].(float64); ok && mt > 65536 {
			parsed["max_tokens"] = 65536
			bodyChanged = true
		}
	}
	prompt := monkeycodeSigningPrompt(parsed)
	if parsed != nil && strings.TrimSpace(prompt) == "" {
		// 完全没有 system（含纯空白）⇒ 注入默认值（ref 253bc8a / bf4eb33）：
		// 网关的签名对象就是它，签空串或缺字段都会被拒成
		// `403 invalid ohmyagent request`。注入后重新序列化，签名基于
		// DEFAULT 计算（≠ 签空白原文）。
		parsed["system"] = monkeycodeDefaultSystemPrompt
		bodyChanged = true
		prompt = monkeycodeDefaultSystemPrompt
	}
	if bodyChanged {
		out, err = json.Marshal(parsed)
		if err != nil {
			return nil, err
		}
	}

	r.Header.Del("Authorization")
	r.Header.Set("x-api-key", cred.AccessToken)
	r.Header.Set("anthropic-version", monkeycodeAnthropicVersion)
	r.Header.Set("X-OhMyAgent-Signature", monkeycodeGatewaySignature(cred.SigningSecret, prompt))
	r.Header.Set("Content-Type", "application/json")
	if r.Header.Get("Accept") == "" {
		r.Header.Set("Accept", "text/event-stream")
	}
	return out, nil
}

func (m *Manager) monkeycodeInterceptResponse(clientReq *http.Request, resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil {
		return nil, 0, nil
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("monkeycode: 积分已耗尽（HTTP 402）：%.160s", strings.TrimSpace(string(raw))),
		}
	}
	if resp.StatusCode >= 500 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		rawStr := string(raw)
		lower := strings.ToLower(rawStr)
		if strings.Contains(lower, "积分已耗尽") || strings.Contains(lower, "额度已耗尽") || strings.Contains(lower, "insufficient") || strings.Contains(lower, "quota") {
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: fmt.Sprintf("monkeycode: 额度已耗尽（HTTP %d）：%.160s", resp.StatusCode, strings.TrimSpace(rawStr)),
			}
		}
		// R14 (PR #328, 46d23ab): 5xx 包裹的上下文超限，直接报明确错误而非换号重试。
		if strings.Contains(lower, "maximum context length") || strings.Contains(lower, "context length is") || strings.Contains(lower, "too many tokens") {
			_ = resp.Body.Close()
			return nil, 0, fmt.Errorf("monkeycode: 上下文长度超出模型上限（HTTP %d）：%.200s", resp.StatusCode, strings.TrimSpace(rawStr))
		}
		// R14 (PR #328, 44a23b5/46d23ab): 网关把上游 400 InvalidParameter 包成 502，
		// 仅与参数特征词共现时归参数错（防普通 5xx stackTrace 误伤）。
		if strings.Contains(lower, "invalidparameter") &&
			(strings.Contains(lower, "max_tokens") || strings.Contains(lower, "range of") || strings.Contains(lower, "should be") || strings.Contains(lower, "参数")) {
			_ = resp.Body.Close()
			return nil, 0, fmt.Errorf("monkeycode: 上游参数校验失败（HTTP %d，请检查 max_tokens 等参数）：%.200s", resp.StatusCode, strings.TrimSpace(rawStr))
		}
		resp.Body = io.NopCloser(strings.NewReader(rawStr))
		return nil, 0, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return m.minimaxInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	return nil, 0, nil
}

// monkeycodeFallbackModels 返回 9 条静态模型表（网关无 /v1/models，实测 405）。
func monkeycodeFallbackModels() ModelTable {
	return ModelTable{
		{ID: "monkeycode-basic/deepseek-flash", Alias: "DeepSeek Flash（basic 额度）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "monkeycode-basic/deepseek-v4-flash", Alias: "DeepSeek V4 Flash（basic 额度）", QuotaType: "limited", Note: "ctx 1048576; max 65536"},
		{ID: "monkeycode-pro/deepseek-flash", Alias: "DeepSeek Flash（pro 额度）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "monkeycode-pro/deepseek-v4-pro", Alias: "DeepSeek V4 Pro（pro 额度）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "monkeycode-ultra/deepseek-v4-pro", Alias: "DeepSeek V4 Pro（ultra 额度）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "deepseek-flash", Alias: "DeepSeek Flash（按积分计费）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "deepseek-v4-flash", Alias: "DeepSeek V4 Flash（按积分计费）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "deepseek-v4-pro", Alias: "DeepSeek V4 Pro（按积分计费）", QuotaType: "limited", Note: "ctx 1048576; max 128000"},
		{ID: "glm-5", Alias: "GLM-5（按积分计费）", QuotaType: "limited"},
	}
}

// --- 平台 Cookie API（余额 / 订阅 / 签到 / 换 Key / 用户资料） ---

func (m *Manager) monkeycodePlatformRequest(ctx context.Context, prod *monkeycodeProduct, path, method, cookie string, body any) (int, map[string]any, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = strings.NewReader(string(raw))
	}
	tctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, method, prod.PlatformBaseURL+path, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", prod.PlatformBaseURL+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.httpClient(prod.ID).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("平台接口请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, nil, fmt.Errorf("网页登录态未生效（HTTP %d）—— 请重新用「浏览器登录」完成登录", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, nil, fmt.Errorf("平台接口返回 HTTP %d：%.160s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if strings.TrimSpace(string(raw)) == "" {
		return resp.StatusCode, map[string]any{}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("平台接口返回了非 JSON 响应（可能会话失效重定向到登录页）")
	}
	if code, ok := parsed["code"].(float64); ok && code != 0 {
		msg := strings.TrimSpace(jsonStringField(parsed, "message"))
		if msg == "" {
			msg = fmt.Sprintf("业务码 %d", int(code))
		}
		return resp.StatusCode, nil, fmt.Errorf("平台接口拒绝：%s", msg)
	}
	return resp.StatusCode, parsed, nil
}

func monkeycodeUnwrapData(parsed map[string]any) map[string]any {
	if data, ok := parsed["data"].(map[string]any); ok && data != nil {
		return data
	}
	return parsed
}

type monkeycodeWallet struct {
	Balance           float64
	DailyTokenBalance *float64
	DailyTokenLimit   *float64
}

func (m *Manager) fetchMonkeycodeWallet(ctx context.Context, prod *monkeycodeProduct, cookie string) (*monkeycodeWallet, error) {
	_, parsed, err := m.monkeycodePlatformRequest(ctx, prod, monkeycodeWalletPath, http.MethodGet, cookie, nil)
	if err != nil {
		return nil, err
	}
	data := monkeycodeUnwrapData(parsed)
	rawBal, hasBal := data["balance"]
	if !hasBal {
		return nil, errors.New("钱包报文里没有 balance 字段（上游形态可能已变）")
	}
	milli, ok := jsonLooseFloat(rawBal)
	if !ok {
		return nil, errors.New("钱包 balance 字段无法解析为数字")
	}
	w := &monkeycodeWallet{
		Balance: math.Round(milli) / 1000.0,
	}
	if v, ok := jsonLooseFloat(data["daily_token_balance"]); ok {
		w.DailyTokenBalance = &v
	}
	if v, ok := jsonLooseFloat(data["daily_token_limit"]); ok {
		w.DailyTokenLimit = &v
	}
	return w, nil
}

func jsonLooseFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		if !math.IsNaN(t) && !math.IsInf(t, 0) {
			return t, true
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0, false
		}
		var f float64
		if _, err := fmt.Sscanf(s, "%f", &f); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	}
	return 0, false
}

// MonkeycodeBalance 查询 MonkeyCode（国内/国际站）积分余额与每日计费 token 额度。
func (m *Manager) MonkeycodeBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, prod, err := m.monkeycodeCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	cookie := normalizeSessionCookie(cred.SessionCookie, []string{monkeycodeSessionCookieName}, monkeycodeSessionCookieName)
	if cookie == "" {
		return nil, errors.New("未配置会话（session_cookie）—— 请用「浏览器登录」添加账号（仅填 Key 可推理但查不到余额）")
	}
	w, err := m.fetchMonkeycodeWallet(ctx, prod, cookie)
	if err != nil {
		return nil, err
	}
	pkgs := []CreditPackage{
		{
			Name:      "积分余额",
			Unit:      "credit",
			Remaining: w.Balance,
			Total:     w.Balance,
			Used:      0,
			Active:    true,
		},
	}
	if w.DailyTokenLimit != nil && w.DailyTokenBalance != nil {
		used := *w.DailyTokenLimit - *w.DailyTokenBalance
		if used < 0 {
			used = 0
		}
		pkgs = append(pkgs, CreditPackage{
			Name:      "每日额度",
			Unit:      "token",
			Remaining: *w.DailyTokenBalance,
			Total:     *w.DailyTokenLimit,
			Used:      used,
			Active:    true,
		})
	}
	return &CreditBalance{
		Total:    w.Balance,
		Packages: pkgs,
		IsCredit: true,
	}, nil
}

// ClaimMonkeycodeDaily 领取 MonkeyCode 每日签到积分（复用 Cap PoW 求解器 + 余额差值核算）。
func (m *Manager) ClaimMonkeycodeDaily(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	cred, prod, err := m.monkeycodeCredentialFor(accountID)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	cookie := normalizeSessionCookie(cred.SessionCookie, []string{monkeycodeSessionCookieName}, monkeycodeSessionCookieName)
	if cookie == "" {
		return &ClaimOutcome{
			Kind:    "failed",
			Message: "未配置会话（session_cookie）—— 签到接口只认网页登录态，请用「浏览器登录」添加账号",
		}, nil
	}
	// 1. 幂等预检 GET /api/v1/users/wallet/checkin
	if _, stRaw, serr := m.monkeycodePlatformRequest(ctx, prod, monkeycodeCheckinPath, http.MethodGet, cookie, nil); serr == nil {
		stData := monkeycodeUnwrapData(stRaw)
		if checked, ok := stData["checked_in"].(bool); ok && checked {
			return &ClaimOutcome{Kind: "already-claimed", Message: "今天已经签到过了"}, nil
		}
	}
	beforeWallet, beforeErr := m.fetchMonkeycodeWallet(ctx, prod, cookie)

	// 2. challenge → PoW → redeem → checkin
	_, chRaw, err := m.monkeycodePlatformRequest(ctx, prod, monkeycodeCaptchaChallengePath, http.MethodPost, cookie, map[string]any{})
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "获取签到验证题失败：" + err.Error()}, nil
	}
	token, ch, err := capReadChallenge(monkeycodeUnwrapData(chRaw))
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	solutions, err := capSolveChallenge(ctx, token, ch)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	_, rdRaw, err := m.monkeycodePlatformRequest(ctx, prod, monkeycodeCaptchaRedeemPath, http.MethodPost, cookie, map[string]any{
		"token":     token,
		"solutions": solutions,
	})
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "提交签到验证答案失败：" + err.Error()}, nil
	}
	captchaToken := capReadToken(monkeycodeUnwrapData(rdRaw))
	if captchaToken == "" {
		return &ClaimOutcome{Kind: "failed", Message: "签到验证未通过（redeem 未返回 token），请重试"}, nil
	}
	_, ciRaw, err := m.monkeycodePlatformRequest(ctx, prod, monkeycodeCheckinPath, http.MethodPost, cookie, map[string]any{
		"captcha_token": captchaToken,
	})
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "签到失败：" + err.Error()}, nil
	}
	ciData := monkeycodeUnwrapData(ciRaw)
	var credited float64
	for _, k := range []string{"credit", "credits", "reward", "reward_credit", "amount", "points"} {
		if v, ok := jsonLooseFloat(ciData[k]); ok && v > 0 {
			credited = v
			break
		}
	}
	if credited == 0 && beforeErr == nil && beforeWallet != nil {
		if afterWallet, aerr := m.fetchMonkeycodeWallet(ctx, prod, cookie); aerr == nil {
			delta := math.Round((afterWallet.Balance-beforeWallet.Balance)*1000) / 1000
			if delta > 0 {
				credited = delta
			}
		}
	}
	if credited > 0 {
		return &ClaimOutcome{
			Kind:    "claimed",
			Credit:  credited,
			Unit:    "credit",
			Message: fmt.Sprintf("签到成功，已领取 %.2f 积分", credited),
		}, nil
	}
	return &ClaimOutcome{
		Kind:    "claimed",
		Credit:  0,
		Unit:    "credit",
		Message: "签到成功（上游未返回增量，请刷新余额查看）",
	}, nil
}

// --- 登录：手工填写 + CDP 浏览器一键捕获 ---

// AddMonkeycodeAccount 添加或复用一个 MonkeyCode（国内/国际站）账号。
func (m *Manager) AddMonkeycodeAccount(provider, apiKey, signingSecret, sessionCookie, nickname string) (string, bool, error) {
	if provider != "monkeycode" && provider != "monkeycodeintl" {
		return "", false, fmt.Errorf("unknown monkeycode provider %q", provider)
	}
	key := strings.TrimSpace(apiKey)
	secret := strings.TrimSpace(signingSecret)
	if len(key) < 12 {
		return "", false, errors.New("API Key 格式不正确（通常为 oma_ 开头的网关密钥）")
	}
	if secret == "" {
		return "", false, errors.New("signing_secret 不能为空（OhMyAgent 网关必须提供签名密钥）")
	}
	cookie := normalizeSessionCookie(sessionCookie, []string{monkeycodeSessionCookieName}, monkeycodeSessionCookieName)
	nick := strings.TrimSpace(nickname)
	if nick == "" {
		nick = maskMonkeycodeKey(key)
	}
	for _, acc := range m.Accounts(provider) {
		if cred, _, err := m.monkeycodeCredentialFor(acc.ID); err == nil && cred.AccessToken == key {
			cred.SigningSecret = secret
			if cookie != "" {
				cred.SessionCookie = cookie
			}
			if nickname != "" {
				cred.Nickname = nick
				_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Nickname = nick })
			}
			if raw, merr := json.Marshal(cred); merr == nil {
				_ = m.SetCredential(provider, acc.CredentialRef, raw, 0, false)
			}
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
		Refreshable:   false,
	}); err != nil {
		return "", false, err
	}
	raw, err := json.Marshal(MonkeycodeCredential{
		AccessToken:   key,
		SigningSecret: secret,
		Nickname:      nick,
		SessionCookie: cookie,
	})
	if err != nil {
		return "", false, err
	}
	if err := m.SetCredential(provider, ref, raw, 0, false); err != nil {
		return "", false, err
	}
	return id, false, nil
}

func (m *Manager) fetchMonkeycodeProfile(ctx context.Context, prod *monkeycodeProduct, cookie string) (userID, nickname string, ok bool) {
	_, parsed, err := m.monkeycodePlatformRequest(ctx, prod, monkeycodeProfilePath, http.MethodGet, cookie, nil)
	if err != nil {
		return "", "", false
	}
	data := monkeycodeUnwrapData(parsed)
	user, uok := data["user"].(map[string]any)
	if !uok || user == nil {
		return "", "", false
	}
	uid := strings.TrimSpace(jsonStringField(user, "id"))
	if uid == "" {
		return "", "", false
	}
	return uid, strings.TrimSpace(jsonStringField(user, "nickname")), true
}

func (m *Manager) exchangeMonkeycodeSessionForKey(ctx context.Context, prod *monkeycodeProduct, cookie string) (apiKey, signingSecret string, err error) {
	_, parsed, err := m.monkeycodePlatformRequest(ctx, prod, monkeycodeAPIKeysPath, http.MethodPost, cookie, map[string]any{})
	if err != nil {
		return "", "", err
	}
	data := monkeycodeUnwrapData(parsed)
	apiKey = strings.TrimSpace(jsonStringField(data, "api_key"))
	signingSecret = strings.TrimSpace(jsonStringField(data, "signing_secret"))
	if apiKey == "" || signingSecret == "" {
		return "", "", errors.New("平台未返回 api_key / signing_secret（上游形态可能已变）")
	}
	return apiKey, signingSecret, nil
}

// StartMonkeycodeBrowserLogin 启动独立 profile 的 Chromium 捕获 HttpOnly
// monkeycode_ai_session（并用 /api/v1/users/status 校验非匿名会话后）自动换发
// oma_ api_key + signing_secret。
func (m *Manager) StartMonkeycodeBrowserLogin(ctx context.Context, provider string) (*StartedLogin, error) {
	prod := monkeycodeProductFor(provider)
	resultCh := make(chan LoginOutcome, 1)
	runCtx, cancel := context.WithCancel(ctx)

	var proxyURL string
	if m.ProxyEnabled(prod.ID) && m.proxyURL != nil {
		proxyURL = m.proxyURL.String()
	}

	go func() {
		defer cancel()
		vals, err := runCDPCaptureFn(runCtx, cdpCaptureSpec{
			LoginURL: prod.PlatformBaseURL,
			ProxyURL: proxyURL,
			Timeout:  4 * time.Minute,
			CheckCookies: func(cookies []*network.Cookie) (map[string]string, bool) {
				var sessVal string
				for _, c := range cookies {
					if c == nil || c.Value == "" || c.Name != monkeycodeSessionCookieName {
						continue
					}
					if !cookieMatchesDomain(c.Domain, prod.SessionHost, false) {
						continue
					}
					sessVal = c.Value
					break
				}
				if sessVal == "" {
					return nil, false
				}
				// ⚠️ 网页一打开就会下发匿名 monkeycode_ai_session，必须通过 /users/status
				// 验证确实已登录拿到非空 user.id 才结束捕获！
				cookieHeader := monkeycodeSessionCookieName + "=" + sessVal
				uid, nick, loggedIn := m.fetchMonkeycodeProfile(runCtx, prod, cookieHeader)
				if !loggedIn {
					return nil, false
				}
				return map[string]string{
					"cookie":   cookieHeader,
					"userId":   uid,
					"nickname": nick,
				}, true
			},
		})
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		cookie := vals["cookie"]
		uid := vals["userId"]
		nick := vals["nickname"]
		apiKey, secret, err := m.exchangeMonkeycodeSessionForKey(context.Background(), prod, cookie)
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		if nick == "" {
			nick = maskMonkeycodeKey(apiKey)
		}
		credJSON, _ := json.Marshal(MonkeycodeCredential{
			AccessToken:   apiKey,
			SigningSecret: secret,
			Nickname:      nick,
			SessionCookie: cookie,
			UserID:        uid,
		})
		resultCh <- LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      0,
			Refreshable:    false,
		}
	}()

	return &StartedLogin{
		LoginURL: prod.PlatformBaseURL,
		Result:   resultCh,
		cancel:   cancel,
	}, nil
}

// CompleteMonkeycodeBrowserLogin 将浏览器登录换得的 MonkeyCode 凭据落盘并更新昵称。
func (m *Manager) CompleteMonkeycodeBrowserLogin(provider, accountID string, credJSON []byte) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return errAccountNotFound(accountID)
	}
	var cred MonkeycodeCredential
	_ = json.Unmarshal(credJSON, &cred)
	if nick := strings.TrimSpace(cred.Nickname); nick != "" {
		_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = nick })
	}
	return m.SetCredential(provider, acc.CredentialRef, credJSON, 0, false)
}
