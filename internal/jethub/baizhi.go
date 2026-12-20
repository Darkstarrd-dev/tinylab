package jethub

// 百智云（BaiZhiCloud）完整适配实现。
//
// 对齐 ref/deepseek-harness-codearts/src/baizhi-product.ts / baizhi.ts /
// baizhi-credits.ts / baizhi-browser-login.ts：
//   - 推理端点：POST https://ai-models.app.baizhi.cloud/api/anthropic/v1/messages
//     （Anthropic Messages 协议，头 x-api-key + anthropic-version: 2023-06-01，复用 minimax 转换桥）；
//   - 逐模型 max_tokens 硬限夹取（大小写不敏感）：qwen3.6-plus/3.5-plus/3.5-flash = 65536，
//     qwen-flash = 32768，其余默认 100000；
//   - 远端目录：GET /api/anthropic/v1/models（5min/30s 缓存，离线回落 16 条能力表）；
//   - 控制台余额与签到：Cookie 认证（sl-session + baizhi_session，精确域 baizhi.cloud），
//     1/100 积分换算，每日临时积分签到复用 cap_pow.go 求解 Cap PoW；
//   - 登录两路：① chromedp 独立 profile 一键捕获双 Cookie 并自动从 ai-models console 换 sk- Key；
//     ② 手工粘贴 API Key（+ 可选 session_cookie）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/upstreamerr"
)

var (
	baizhiBaseURL         = "https://ai-models.app.baizhi.cloud/api/anthropic"
	baizhiPlatformBaseURL = "https://baizhi.cloud"
	baizhiConsoleBaseURL  = "https://ai-models.app.baizhi.cloud"
)

const (
	baizhiMessagesPath             = "/v1/messages"
	baizhiModelsPath               = "/v1/models"
	baizhiAnthropicVersion         = "2023-06-01"
	baizhiWalletBalancePath        = "/api/v1/user/wallet/balance"
	baizhiProfilePath              = "/api/v1/user/profile"
	baizhiDailyTemporaryCreditPath = "/api/v1/user/wallet/daily-temporary-credit"
	baizhiCaptchaChallengePath     = "/api/v1/public/captcha/challenge"
	baizhiCaptchaRedeemPath        = "/api/v1/public/captcha/redeem"
	baizhiConsoleAPIKeysPath       = "/api/console/api-keys"

	baizhiSessionCookieName   = "baizhi_session"
	baizhiSLSessionCookieName = "sl-session"
	baizhiConsoleHost         = "baizhi.cloud"

	baizhiMaxOutputDefault   = 100000
	baizhiQwenMaxOutput      = 65536
	baizhiQwenFlashMaxOutput = 32768
	baizhiDailyCreditTotal   = 100.0
)

var (
	baizhiKeyShapeRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]{16,}$`)
	baizhiSKKeyRe       = regexp.MustCompile(`^sk-[A-Za-z0-9_-]{16,}$`)
	baizhiRedactBearer  = regexp.MustCompile(`(?i)\b(Bearer|Basic|Digest)[:\s=]+[A-Za-z0-9._~+/=-]+`)
	baizhiRedactCookie  = regexp.MustCompile(`(?i)(?:baizhi_session|sl-session)\s*[=:：＝]\s*[^;,\s]+`)
	baizhiRedactSecrets = regexp.MustCompile(`(?i)((?:x-)?api[-_]?key|secret[-_]?key|client[-_]?secret|session(?:[-_]?(?:id|cookie|key|token))?|access[-_]?token|refresh[-_]?token|authorization|password|passwd|cookie|token|secret|sid)["']?\s*[=:：＝]\s*["']?[^"'}\s]+`)
	baizhiRedactSK      = regexp.MustCompile(`\bsk-[A-Za-z0-9._-]{8,}`)
)

// BaizhiCredential 百智云持久化凭据（字段名 1:1 对齐上游 src/baizhi.ts）。
type BaizhiCredential struct {
	AccessToken   string `json:"access_token"`
	Nickname      string `json:"nickname,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	SessionCookie string `json:"session_cookie,omitempty"`
	UserID        string `json:"user_id,omitempty"`
}

func init() {
	RegisterTokenExtractor("baizhi", func(cred jsonRaw) (string, error) {
		var c BaizhiCredential
		if err := jsonUnmarshal(cred, &c); err != nil {
			return "", fmt.Errorf("jethub: parse baizhi credential: %w", err)
		}
		return c.AccessToken, nil
	})
	RegisterCatalogInvalidator("baizhi", InvalidateBaizhiCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("baizhi", func() {
		baizhiCatalogCache.mu.Lock()
		baizhiCatalogCache.fetched = time.Time{}
		baizhiCatalogCache.failed = false
		baizhiCatalogCache.mu.Unlock()
	})
}

// normalizeSessionCookie 归一用户粘贴或 CDP 捕获的 Cookie 串（baizhi 与 monkeycode 共用）。
// 支持去掉 "Cookie:" 前缀；若已是 "name=val" 形态直接返回，否则按 defaultName 补前缀。
func normalizeSessionCookie(raw string, knownNames []string, defaultName string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "cookie:") {
		s = strings.TrimSpace(s[len("cookie:"):])
	}
	if s == "" {
		return ""
	}
	for _, name := range knownNames {
		if strings.Contains(s, name+"=") {
			return s
		}
	}
	if strings.Contains(s, "=") {
		return s
	}
	if defaultName != "" {
		return defaultName + "=" + s
	}
	return s
}

// redactBaizhiText 脱敏上游错误报文，避免把凭据或 cookie 回显到界面或日志。
func redactBaizhiText(text string) string {
	s := baizhiRedactBearer.ReplaceAllString(text, "$1 ***")
	s = baizhiRedactCookie.ReplaceAllString(s, "cookie=***")
	s = baizhiRedactSecrets.ReplaceAllString(s, "$1=***")
	s = baizhiRedactSK.ReplaceAllString(s, "sk-***")
	return s
}

func maskBaizhiKey(key string) string {
	trimmed := strings.TrimSpace(key)
	if !baizhiKeyShapeRe.MatchString(trimmed) {
		return ""
	}
	return trimmed[:4] + "…" + trimmed[len(trimmed)-4:]
}

func (m *Manager) baizhiCredentialFor(accountID string) (*BaizhiCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "baizhi" {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential("baizhi", acc.CredentialRef)
	if !ok {
		return nil, errCredentialMissing(accountID)
	}
	var cred BaizhiCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("jethub: parse baizhi credential %s: %w", accountID, err)
	}
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, errCredentialMissing(accountID)
	}
	return &cred, nil
}

// AddBaizhiAccount 添加或复用百智云账号（支持手填 sk- Key + 可选 sessionCookie）。
func (m *Manager) AddBaizhiAccount(apiKey, sessionCookie, nickname string) (string, bool, error) {
	key := strings.TrimSpace(apiKey)
	if !baizhiKeyShapeRe.MatchString(key) {
		return "", false, errors.New("API Key 格式不正确（至少 16 位合法字符，通常以 sk- 开头）")
	}
	cookie := normalizeSessionCookie(sessionCookie, []string{baizhiSessionCookieName, baizhiSLSessionCookieName}, baizhiSessionCookieName)
	nick := strings.TrimSpace(nickname)
	if nick == "" {
		nick = maskBaizhiKey(key)
	}
	for _, acc := range m.Accounts("baizhi") {
		if cred, err := m.baizhiCredentialFor(acc.ID); err == nil && cred.AccessToken == key {
			changed := false
			if cookie != "" && cred.SessionCookie != cookie {
				cred.SessionCookie = cookie
				changed = true
			}
			if nickname != "" && acc.Nickname != nick {
				cred.Nickname = nick
				_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Nickname = nick })
				changed = true
			}
			if changed {
				if raw, err := json.Marshal(cred); err == nil {
					_ = m.SetCredential("baizhi", acc.CredentialRef, raw, 0, false)
				}
			}
			return acc.ID, true, nil
		}
	}
	id, ref := NewAccountID("baizhi")
	if err := m.AddAccount(Account{
		ID:            id,
		Provider:      "baizhi",
		Nickname:      nick,
		Enabled:       true,
		CredentialRef: ref,
		CreatedAt:     nowMillis(),
		Refreshable:   false,
	}); err != nil {
		return "", false, err
	}
	credRaw, err := json.Marshal(BaizhiCredential{
		AccessToken:   key,
		Nickname:      nick,
		SessionCookie: cookie,
	})
	if err != nil {
		return "", false, err
	}
	if err := m.SetCredential("baizhi", ref, credRaw, 0, false); err != nil {
		return "", false, err
	}
	return id, false, nil
}

// --- 模型能力与远端目录 ---

type baizhiCap struct {
	id         string
	ctx        int
	image      bool
	maxTokens  int
}

var baizhiKnownCaps = []baizhiCap{
	{"deepseek-v4-pro", 1048576, false, baizhiMaxOutputDefault},
	{"deepseek-v4-flash", 1048576, false, baizhiMaxOutputDefault},
	{"deepseek-v4-flash-vision-exp", 1048576, true, baizhiMaxOutputDefault},
	{"deepseek-flash", 1048576, false, baizhiMaxOutputDefault},
	{"minimax-m2.7", 0, true, baizhiMaxOutputDefault},
	{"minimax-m2.5", 0, false, baizhiMaxOutputDefault},
	{"minimax-m3.1-flash", 0, false, baizhiMaxOutputDefault},
	{"glm-5.1", 0, true, baizhiMaxOutputDefault},
	{"glm-5", 0, false, baizhiMaxOutputDefault},
	{"glm-4.7", 0, false, baizhiMaxOutputDefault},
	{"kimi-k2.6", 0, true, baizhiMaxOutputDefault},
	{"kimi-k2.5", 0, false, baizhiMaxOutputDefault},
	{"qwen3.6-plus", 0, false, baizhiQwenMaxOutput},
	{"qwen3.5-plus", 0, true, baizhiQwenMaxOutput},
	{"qwen3.5-flash", 0, false, baizhiQwenMaxOutput},
	{"qwen-flash", 0, false, baizhiQwenFlashMaxOutput},
}

// baizhiMaxOutputTokensFor 按模型返回实测硬限（大小写不敏感，防 qwen 400）。
func baizhiMaxOutputTokensFor(modelID string) int {
	key := strings.ToLower(strings.TrimSpace(modelID))
	for _, c := range baizhiKnownCaps {
		if strings.ToLower(c.id) == key && c.maxTokens > 0 {
			return c.maxTokens
		}
	}
	return baizhiMaxOutputDefault
}

func baizhiCapOf(modelID string) (baizhiCap, bool) {
	key := strings.ToLower(strings.TrimSpace(modelID))
	for _, c := range baizhiKnownCaps {
		if strings.ToLower(c.id) == key {
			return c, true
		}
	}
	return baizhiCap{}, false
}

func baizhiModelNote(c baizhiCap) string {
	var parts []string
	if c.ctx > 0 {
		parts = append(parts, fmt.Sprintf("ctx %d", c.ctx))
	}
	if c.maxTokens > 0 {
		parts = append(parts, fmt.Sprintf("max %d", c.maxTokens))
	}
	if c.image {
		parts = append(parts, "image")
	}
	return strings.Join(parts, "; ")
}

func baizhiFallbackModels() ModelTable {
	out := make(ModelTable, 0, len(baizhiKnownCaps))
	for _, c := range baizhiKnownCaps {
		out = append(out, config.ModelDef{
			ID:        c.id,
			Alias:     c.id,
			QuotaType: "limited",
			Note:      baizhiModelNote(c),
		})
	}
	return out
}

var baizhiCatalogCache = struct {
	mu       sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

// InvalidateBaizhiCatalogCache 清空百智云远端模型目录缓存。
func InvalidateBaizhiCatalogCache() {
	baizhiCatalogCache.mu.Lock()
	baizhiCatalogCache.models = nil
	baizhiCatalogCache.fetched = time.Time{}
	baizhiCatalogCache.failed = false
	baizhiCatalogCache.mu.Unlock()
}

// BaizhiModelsFor 挂在 Product.ModelsFor：GET /api/anthropic/v1/models（无账号不打公网）。
func BaizhiModelsFor(m *Manager) ModelTable {
	if m == nil {
		return baizhiFallbackModels()
	}
	baizhiCatalogCache.mu.Lock()
	now := time.Now()
	if len(baizhiCatalogCache.models) > 0 && now.Sub(baizhiCatalogCache.fetched) < 5*time.Minute {
		out := baizhiCatalogCache.models
		baizhiCatalogCache.mu.Unlock()
		return out
	}
	if baizhiCatalogCache.failed && now.Sub(baizhiCatalogCache.fetched) < 30*time.Second {
		baizhiCatalogCache.mu.Unlock()
		return baizhiFallbackModels()
	}
	if baizhiCatalogCache.inflight {
		baizhiCatalogCache.mu.Unlock()
		return baizhiFallbackModels()
	}
	var apiKey string
	for _, acc := range m.Accounts("baizhi") {
		if !acc.Enabled {
			continue
		}
		if cred, err := m.baizhiCredentialFor(acc.ID); err == nil && cred != nil && cred.AccessToken != "" {
			apiKey = cred.AccessToken
			break
		}
	}
	if apiKey == "" {
		baizhiCatalogCache.mu.Unlock()
		return baizhiFallbackModels()
	}
	baizhiCatalogCache.inflight = true
	baizhiCatalogCache.mu.Unlock()

	tctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var parsed ModelTable
	if req, err := http.NewRequestWithContext(tctx, http.MethodGet, baizhiBaseURL+baizhiModelsPath, nil); err == nil {
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", baizhiAnthropicVersion)
		req.Header.Set("Accept", "application/json")
		if resp, rerr := m.httpClient("baizhi").Do(req); rerr == nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
				var doc struct {
					Data []struct {
						ID          string `json:"id"`
						DisplayName string `json:"display_name"`
					} `json:"data"`
				}
				if json.Unmarshal(raw, &doc) == nil && len(doc.Data) > 0 {
					seen := map[string]bool{}
					for _, item := range doc.Data {
						id := strings.TrimSpace(item.ID)
						if id == "" || seen[id] {
							continue
						}
						seen[id] = true
						alias := strings.TrimSpace(item.DisplayName)
						if alias == "" {
							alias = id
						}
						note := ""
						if c, ok := baizhiCapOf(id); ok {
							note = baizhiModelNote(c)
						}
						parsed = append(parsed, config.ModelDef{
							ID:        id,
							Alias:     alias,
							QuotaType: "limited",
							Note:      note,
						})
					}
				}
			}
		}
	}
	baizhiCatalogCache.mu.Lock()
	baizhiCatalogCache.inflight = false
	baizhiCatalogCache.fetched = time.Now()
	baizhiCatalogCache.failed = len(parsed) == 0
	if len(parsed) > 0 {
		baizhiCatalogCache.models = parsed
	}
	kept := baizhiCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	baizhiCatalogCache.mu.Unlock()
	if len(parsed) > 0 {
		return parsed
	}
	if len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录（路由项不掉静态兜底）
	}
	return baizhiFallbackModels()
}

// --- 推理适配（Anthropic Messages 协议，复用 minimax 转换桥） ---

func (m *Manager) baizhiAugment(r *http.Request, body []byte, _, keyID, upstreamModel string) ([]byte, error) {
	cred, err := m.baizhiCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	// 百智云 Anthropic 端点只认 x-api-key（不认 Bearer），先清掉可能由上游默认带入的 Authorization。
	r.Header.Del("Authorization")
	r.Header.Set("x-api-key", cred.AccessToken)
	r.Header.Set("anthropic-version", baizhiAnthropicVersion)
	r.Header.Set("Content-Type", "application/json")
	if r.Header.Get("Accept") == "" {
		r.Header.Set("Accept", "text/event-stream")
	}

	out, err := minimaxBuildRequest(minimaxIsAnthropicEntry(minimaxEntryPathOf(r)), body, upstreamModel)
	if err != nil {
		return nil, err
	}
	// 逐模型 max_tokens 硬限夹取（防止 qwen3.6-plus/qwen-flash 等超限 400）。
	var parsed map[string]any
	if json.Unmarshal(out, &parsed) == nil && parsed != nil {
		limit := baizhiMaxOutputTokensFor(upstreamModel)
		if cur, ok := minimaxPositiveInt(parsed["max_tokens"]); !ok || cur > limit {
			parsed["max_tokens"] = limit
			if updated, merr := json.Marshal(parsed); merr == nil {
				out = updated
			}
		}
	}
	return out, nil
}

func (m *Manager) baizhiInterceptResponse(clientReq *http.Request, resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil {
		return nil, 0, nil
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("baizhi: 积分/额度不足（HTTP 402）：%.160s", redactBaizhiText(string(raw))),
		}
	}
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity {
		// ⚠️ 400/422 先走文案通道，再归 invalid_request（ref eac699b + 0481f4c，
		// 真实报障）：百智云把「余额不足」回成 **HTTP 400 + 文案**
		// （{"type":"error","error":{"type":"invalid_request_error",
		// "message":"余额不足"}}）。若状态码优先一律归 invalid_request，
		// 额度错误永远触发不了换号冷却。
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		detail := strings.TrimSpace(string(raw))
		// ① 上下文超限必须先判（ref 0481f4c 复审实测：注释承诺了、实现里没调
		//    的教训）：命中一律 invalid_request（换号无用），绝不能在额度
		//    判据里被抢走——否则「maximum context length … insufficient …」
		//    会被误判成额度、把整池该模型封到次日。
		if baizhiIsContextOverflow(detail) {
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			return nil, 0, nil
		}
		// ② 窄额度文案命中 ⇒ quota（BillingLockError：账号×模型锁至 UTC+8
		//    次日 + 换号），判据见 baizhiQuotaText。
		if baizhiQuotaText(strings.ToLower(detail)) {
			_ = resp.Body.Close()
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: fmt.Sprintf("baizhi: 积分/额度不足（HTTP %d）：%.160s", resp.StatusCode, redactBaizhiText(detail)),
			}
		}
		// ③ 其余（含上下文超限）归 invalid_request，正文还回交给通用分类。
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return m.minimaxInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	return nil, 0, nil
}

// baizhiContextOverflowRe 上下文超限话术（ref isBaizhiContextOverflow 的
// baizhi 专属正则部分；分隔符放宽到 空格/下划线/连字符，覆盖
// context_length_exceeded 一类的机器码形态）。
var baizhiContextOverflowRe = regexp.MustCompile(`(?i)context[\s_-]?length|context[\s_-]?window|maximum context|上下文(?:长度|窗口|超长)`)

// baizhiIsContextOverflow 判断错误文案是否为上下文超限（换号无用）。
func baizhiIsContextOverflow(detail string) bool {
	return baizhiContextOverflowRe.MatchString(detail)
}

// baizhiQuotaText 是 400/422 专属的**额度文案**判据（与 minimax / loomy
// 同口径，ref eac699b + 0481f4c）。
//
// ⚠️ 判据必须窄：不能拿裸「insufficient」去判 400——「上下文窗口
// insufficient」这类**请求错**会误判成额度，把一次参数错误写成次日 0 点
// 冷却（「全池被封」的形态）。故：
//   - insufficient 必须与「钱」义词（point/credit/balance/quota）共现；
//   - ⚠️ **tokens? 不算「钱」义词**（2026-12-18 复审实测）：
//     "insufficient tokens for model x" / "insufficient tokens to complete
//     the request" 是**上下文/输入长度**的话术，曾被判成 quota ⇒ 换号 +
//     写次日 0 点冷却（全池该模型封到次日）。max_tokens / input_tokens
//     本来就只是参数字段名；
//   - 中文用「余额/额度/积分 + 不足/耗尽」的组合，不是裸「余额」。
func baizhiQuotaText(lower string) bool {
	// ① insufficient 与钱义词共现（子串）。特意不含 tokens?（见上）。
	if strings.Contains(lower, "insufficient") {
		for _, w := range []string{"point", "credit", "balance", "quota"} {
			if strings.Contains(lower, w) {
				return true
			}
		}
	}
	// ② 明确额度短语（不含 insufficient）。
	for _, p := range []string{
		"credits exhausted", "balance is too low", "balance not enough",
		"not enough balance", "not enough credit", "out of credits",
	} {
		if strings.Contains(lower, p) {
			return true
		}
	}
	// ③ 中文「钱义词 + 不足/耗尽」组合。
	for _, w := range []string{"积分", "额度", "余额"} {
		if strings.Contains(lower, w) && (strings.Contains(lower, "不足") || strings.Contains(lower, "耗尽")) {
			return true
		}
	}
	// ④ quota exceeded / exhausted。
	if strings.Contains(lower, "quota") && (strings.Contains(lower, "exceeded") || strings.Contains(lower, "exhausted")) {
		return true
	}
	return false
}

// --- 控制台 Cookie 请求（余额 / 每日签到 / 浏览器换 Key） ---

func (m *Manager) baizhiPlatformRequest(ctx context.Context, baseURL, path, method, cookie string, body any) (int, map[string]any, error) {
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
	req, err := http.NewRequestWithContext(tctx, method, baseURL+path, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", baizhiPlatformBaseURL+"/console/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.httpClient("baizhi").Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("网络请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, nil, fmt.Errorf("网页登录态未生效（HTTP %d）—— 请重新用「浏览器登录」完成百智云登录", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return resp.StatusCode, nil, fmt.Errorf("请求过于频繁（HTTP 429），请稍后再试")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		excerpt := redactBaizhiText(strings.TrimSpace(string(raw)))
		if len(excerpt) > 160 {
			excerpt = excerpt[:160]
		}
		return resp.StatusCode, nil, fmt.Errorf("HTTP %d：%s", resp.StatusCode, excerpt)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("上游返回的不是合法 JSON")
	}
	return resp.StatusCode, parsed, nil
}

type baizhiWallet struct {
	UserID       int64
	Available    float64
	Temporary    float64
	Permanent    float64
	Frozen       float64
	DailyClaimed *bool
	BillingMode  string
	CreditLimit  float64
}

func (m *Manager) fetchBaizhiWallet(ctx context.Context, cookie string) (*baizhiWallet, error) {
	_, parsed, err := m.baizhiPlatformRequest(ctx, baizhiPlatformBaseURL, baizhiWalletBalancePath, http.MethodGet, cookie, nil)
	if err != nil {
		return nil, err
	}
	data := unwrapEnvelopeData(parsed)
	if data == nil {
		data = parsed
	}
	availRaw, hasAvail := data["available_credit_cents"].(float64)
	if !hasAvail {
		return nil, errors.New("上游未下发积分余额（缺少 available_credit_cents）")
	}
	w := &baizhiWallet{
		UserID:      int64(jsonNumberField(data, "user_id")),
		Available:   roundCredits(availRaw / 100.0),
		Temporary:   roundCredits(jsonNumberField(data, "temporary_credit_cents") / 100.0),
		Permanent:   roundCredits(jsonNumberField(data, "permanent_credit_cents") / 100.0),
		Frozen:      roundCredits(jsonNumberField(data, "frozen_credit_cents") / 100.0),
		BillingMode: jsonStringField(data, "billing_mode"),
		CreditLimit: roundCredits(jsonNumberField(data, "credit_limit_cents") / 100.0),
	}
	if b, ok := data["daily_temporary_credit_claimed"].(bool); ok {
		w.DailyClaimed = &b
	}
	return w, nil
}

// BaizhiBalance 查询百智云控制台积分钱包余额（需 session_cookie）。
func (m *Manager) BaizhiBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, err := m.baizhiCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	cookie := normalizeSessionCookie(cred.SessionCookie, []string{baizhiSessionCookieName, baizhiSLSessionCookieName}, baizhiSessionCookieName)
	if cookie == "" {
		return nil, errors.New("未配置会话（session_cookie）—— 请用「浏览器登录」添加账号（仅填 API Key 可推理但查不到积分）")
	}
	w, err := m.fetchBaizhiWallet(ctx, cookie)
	if err != nil {
		return nil, err
	}
	var pkgs []CreditPackage
	if w.BillingMode == "postpaid" {
		total := w.Available
		used := 0.0
		if w.CreditLimit > 0 {
			if w.CreditLimit > total {
				total = w.CreditLimit
			}
			used = roundCredits(w.CreditLimit - w.Available)
			if used < 0 {
				used = 0
			}
		}
		pkgs = append(pkgs, CreditPackage{
			Name:      "授信额度",
			Unit:      "credit",
			Remaining: w.Available,
			Total:     total,
			Used:      used,
			Active:    true,
		})
	} else {
		dailyTotal := baizhiDailyCreditTotal
		if w.Temporary > dailyTotal {
			dailyTotal = w.Temporary
		}
		dailyUsed := roundCredits(dailyTotal - w.Temporary)
		if dailyUsed < 0 {
			dailyUsed = 0
		}
		if w.DailyClaimed != nil && !*w.DailyClaimed && w.Temporary == 0 {
			dailyUsed = 0
		}
		pkgs = append(pkgs,
			CreditPackage{
				Name:      "每日积分",
				Unit:      "credit",
				Remaining: w.Temporary,
				Total:     dailyTotal,
				Used:      dailyUsed,
				Active:    true,
			},
			CreditPackage{
				Name:      "充值积分",
				Unit:      "credit",
				Remaining: w.Permanent,
				Total:     w.Permanent,
				Used:      0,
				Active:    true,
			},
		)
	}
	if w.Frozen > 0 {
		pkgs = append(pkgs, CreditPackage{
			Name:      "冻结积分",
			Unit:      "credit",
			Remaining: 0,
			Total:     w.Frozen,
			Used:      w.Frozen,
			Active:    false,
		})
	}
	bal := &CreditBalance{
		Total:    w.Available,
		Packages: pkgs,
		IsCredit: true,
	}
	m.RecordAccountBalance("baizhi", accountID, bal)
	return bal, nil
}

// ClaimBaizhiDaily 领取百智云每日临时积分（+100，复用 Cap PoW 求解器）。
func (m *Manager) ClaimBaizhiDaily(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	cred, err := m.baizhiCredentialFor(accountID)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	cookie := normalizeSessionCookie(cred.SessionCookie, []string{baizhiSessionCookieName, baizhiSLSessionCookieName}, baizhiSessionCookieName)
	if cookie == "" {
		return &ClaimOutcome{
			Kind:    "failed",
			Message: "未配置会话（session_cookie）—— 请用「浏览器登录」添加或补填百智云会话",
		}, nil
	}
	// 1. 幂等预检：今天已领直接返回，不跑 PoW。
	if before, berr := m.fetchBaizhiWallet(ctx, cookie); berr == nil && before.DailyClaimed != nil && *before.DailyClaimed {
		return &ClaimOutcome{Kind: "already-claimed", Message: "今天已经领取过每日积分"}, nil
	}
	// 2. 获取 Cap 挑战
	_, chRaw, err := m.baizhiPlatformRequest(ctx, baizhiPlatformBaseURL, baizhiCaptchaChallengePath, http.MethodPost, cookie, map[string]any{})
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "获取签到验证题失败：" + err.Error()}, nil
	}
	chData := unwrapEnvelopeData(chRaw)
	if chData == nil {
		chData = chRaw
	}
	token, ch, err := capReadChallenge(chData)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	// 3. 本地求解 PoW
	solutions, err := capSolveChallenge(ctx, token, ch)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	// 4. 兑换 captcha_token
	_, rdRaw, err := m.baizhiPlatformRequest(ctx, baizhiPlatformBaseURL, baizhiCaptchaRedeemPath, http.MethodPost, cookie, map[string]any{
		"token":     token,
		"solutions": solutions,
	})
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "提交签到验证答案失败：" + err.Error()}, nil
	}
	rdData := unwrapEnvelopeData(rdRaw)
	if rdData == nil {
		rdData = rdRaw
	}
	captchaToken := capReadToken(rdData)
	if captchaToken == "" {
		return &ClaimOutcome{Kind: "failed", Message: "签到验证未通过（redeem 未返回 token），请重试"}, nil
	}
	// 5. 领取每日临时积分
	_, claimRaw, err := m.baizhiPlatformRequest(ctx, baizhiPlatformBaseURL, baizhiDailyTemporaryCreditPath, http.MethodPost, cookie, map[string]any{
		"captcha_token": captchaToken,
	})
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: "领取每日积分失败：" + err.Error()}, nil
	}
	claimData := unwrapEnvelopeData(claimRaw)
	if claimData == nil {
		claimData = claimRaw
	}
	claimed, hasClaimed := claimData["claimed"].(bool)
	if !hasClaimed {
		return &ClaimOutcome{Kind: "failed", Message: "每日积分响应缺少 claimed 字段（上游形态可能已变）"}, nil
	}
	if !claimed {
		// 复核钱包区分「今日已领」与「上游未发放（可能需图形验证）」
		after, aerr := m.fetchBaizhiWallet(ctx, cookie)
		if aerr == nil && after.DailyClaimed != nil && *after.DailyClaimed {
			return &ClaimOutcome{Kind: "already-claimed", Message: "今天已经领取过每日积分"}, nil
		}
		return &ClaimOutcome{
			Kind:    "failed",
			Message: fmt.Sprintf("领取接口返回 claimed=false 且钱包仍未标记已领，请前往 %s/console/ 完成验证后刷新", baizhiPlatformBaseURL),
		}, nil
	}
	cents := jsonNumberField(claimData, "amount_credit_cents")
	credit := roundCredits(cents / 100.0)
	return &ClaimOutcome{
		Kind:    "claimed",
		Credit:  credit,
		Unit:    "credit",
		Message: fmt.Sprintf("签到成功，已领取 %.2f 每日积分", credit),
	}, nil
}

// exchangeBaizhiSessionForKey 用控制台 Cookie 从大模型商店换取第一把 active 的 sk- 密钥。
func (m *Manager) exchangeBaizhiSessionForKey(ctx context.Context, cookie string) (apiKey, keyName string, err error) {
	_, parsed, err := m.baizhiPlatformRequest(ctx, baizhiConsoleBaseURL, baizhiConsoleAPIKeysPath, http.MethodGet, cookie, nil)
	if err != nil {
		return "", "", err
	}
	data := unwrapEnvelopeData(parsed)
	if data == nil {
		data = parsed
	}
	items, _ := data["items"].([]any)
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		st := strings.TrimSpace(jsonStringField(item, "status"))
		if st != "" && st != "active" {
			continue
		}
		k := strings.TrimSpace(jsonStringField(item, "api_key"))
		if baizhiSKKeyRe.MatchString(k) {
			return k, strings.TrimSpace(jsonStringField(item, "name")), nil
		}
	}
	return "", "", errors.New("该大模型商店账号下暂无可用的 sk- 密钥，请前往 https://ai-models.app.baizhi.cloud/console/keys 新建一把，或改用手动填写 API Key")
}

func (m *Manager) fetchBaizhiProfile(ctx context.Context, cookie string) (userID, name string) {
	_, parsed, err := m.baizhiPlatformRequest(ctx, baizhiPlatformBaseURL, baizhiProfilePath, http.MethodGet, cookie, nil)
	if err != nil {
		return "", ""
	}
	data := unwrapEnvelopeData(parsed)
	if data == nil {
		data = parsed
	}
	if id := int64(jsonNumberField(data, "id")); id > 0 {
		userID = fmt.Sprintf("%d", id)
	}
	name = strings.TrimSpace(jsonStringField(data, "name"))
	return userID, name
}

// StartBaizhiBrowserLogin 启动独立 profile 的 Chromium 打开百智云控制台，
// 捕获精确 domain === "baizhi.cloud" 的 sl-session + baizhi_session 双 Cookie，
// 并自动换取 sk- API Key 落盘。
func (m *Manager) StartBaizhiBrowserLogin(ctx context.Context) (*StartedLogin, error) {
	resultCh := make(chan LoginOutcome, 1)
	runCtx, cancel := context.WithCancel(ctx)

	var proxyURL string
	if m.ProxyEnabled("baizhi") && m.proxyURL != nil {
		proxyURL = m.proxyURL.String()
	}

	go func() {
		defer cancel()
		vals, err := runCDPCaptureFn(runCtx, cdpCaptureSpec{
			LoginURL: baizhiPlatformBaseURL + "/console",
			ProxyURL: proxyURL,
			Timeout:  4 * time.Minute,
			CheckCookies: func(cookies []*network.Cookie) (map[string]string, bool) {
				var sl, sess string
				for _, c := range cookies {
					if c == nil || c.Value == "" {
						continue
					}
					// 必须精确匹配 domain === "baizhi.cloud"（排除子域 ai-models.* 的同名 sl-session）
					if !cookieMatchesDomain(c.Domain, baizhiConsoleHost, true) {
						continue
					}
					switch c.Name {
					case baizhiSLSessionCookieName:
						sl = c.Value
					case baizhiSessionCookieName:
						sess = c.Value
					}
				}
				if sl != "" && sess != "" {
					return map[string]string{
						"cookie": fmt.Sprintf("%s=%s; %s=%s", baizhiSLSessionCookieName, sl, baizhiSessionCookieName, sess),
					}, true
				}
				return nil, false
			},
		})
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		cookie := vals["cookie"]
		apiKey, keyName, err := m.exchangeBaizhiSessionForKey(context.Background(), cookie)
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		uid, profileName := m.fetchBaizhiProfile(context.Background(), cookie)
		nick := firstNonEmpty(profileName, keyName, maskBaizhiKey(apiKey))
		credJSON, _ := json.Marshal(BaizhiCredential{
			AccessToken:   apiKey,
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
		LoginURL: baizhiPlatformBaseURL + "/console",
		Result:   resultCh,
		cancel:   cancel,
	}, nil
}

// CompleteBaizhiBrowserLogin 将浏览器登录换得的百智云凭据落盘并更新昵称。
func (m *Manager) CompleteBaizhiBrowserLogin(accountID string, credJSON []byte) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return errAccountNotFound(accountID)
	}
	var cred BaizhiCredential
	_ = json.Unmarshal(credJSON, &cred)
	if nick := strings.TrimSpace(cred.Nickname); nick != "" {
		_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = nick })
	}
	return m.SetCredential("baizhi", acc.CredentialRef, credJSON, 0, false)
}
