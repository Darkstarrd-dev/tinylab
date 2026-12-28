package jethub

// 腾讯 Marvis（应用宝 AI 助手）——R14 上游同步恢复渠道（ref marvis.ts /
// marvis-product.ts / marvis-credits.ts / marvis-auth.ts / marvis-browser-login.ts）。
//
// ## 两条腿、两套鉴权（严禁混用）
//   - 模型网关（`/v1/chat/completions`）：`Ual-Access-{Openid,Access-Token,Login-Type,Guid}` +
//     `Ual-Access-MarvisExt`（含现申请的 `qimei36` 与按本次 `busInfo` 现签的 `uskey`），
//     `User-Agent: AsyncOpenAI/Python 2.32.0`，**严禁带 UAL 签名头**。
//   - 业务接口（`/v3/marvis_get_wallet`、`/marvis_client/*`、`/marvis_client_login/*`）：
//     `Ual-Access-{Businessid,Timestamp,Nonce,Signature}` + 四件身份头。

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/upstreamerr"
)

const (
	marvisChatPath     = "/v1/chat/completions"
	marvisBalancePath  = "/v3/marvis_get_wallet"
	marvisRefreshPath  = "/marvis_client_login/marvis_refresh_token"
	marvisUserInfoPath = "/marvis_client/marvis_get_user_info"
	marvisCallbackPath = "marvis_client_login/marvis_oauth"

	marvisAccessKey  = "fpzkeTlcGLVP37qiOWd29MyaOqaJYxMi"
	marvisBusinessID = "marvis_client"

	marvisClientUA  = "AsyncOpenAI/Python 2.32.0"
	marvisBrowserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Marvis/1.60.3300.408 Chrome/152.0.7977.130 Electron/44.7.0 Safari/537.36"

	marvisQQAppID = "1903794758"
	marvisWXAppID = "wxb650708317d56f88"

	marvisDefaultClientVersion  = "1.60.3800.870"
	marvisClientPlatform        = "Windows"
	marvisClientPlatformVersion = "1.60.3800.108"
	marvisOSVersion             = "Windows-10-10.0.20348"

	marvisDefaultSlotID = "deepseek-v4-pro-external"

	marvisBrowserLoginTimeout = 4 * time.Minute
	marvisRequestTimeout      = 15 * time.Second
)

// marvisBaseURL 为 var，方便单测指向 mock 站。
var marvisBaseURL = "https://yybadaccess.3g.qq.com"

func marvisRedirectURI() string { return marvisBaseURL + "/" + marvisCallbackPath }

// MarvisCredential 是持久化凭据（字段名与上游严格一致）。
type MarvisCredential struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	OpenID       string `json:"openid"`
	GUID         string `json:"guid"`
	LoginType    string `json:"login_type"` // "1"=QQ, "2"=WeChat
	Nickname     string `json:"nickname,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
}

func init() {
	RegisterTokenExtractor("marvis", func(cred jsonRaw) (string, error) {
		c, ok := parseMarvisCredential(cred)
		if !ok {
			return "", fmt.Errorf("marvis: invalid credential")
		}
		return c.AccessToken, nil
	})
	RegisterRefreshRunner("marvis", func(ctx context.Context, m *Manager) {
		for _, acc := range m.Accounts("marvis") {
			_ = m.RefreshMarvisAccount(ctx, acc.ID)
		}
	})
}

func parseMarvisCredential(raw []byte) (*MarvisCredential, bool) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, false
	}
	var c MarvisCredential
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, false
	}
	if c.AccessToken == "" || c.OpenID == "" || c.GUID == "" {
		return nil, false
	}
	if c.LoginType != "1" && c.LoginType != "2" {
		return nil, false
	}
	return &c, true
}

// ImportMarvisCredentialFromRaw 支持标准 MarvisCredential JSON 或 magpie plugin-auth.json 导入。
func ImportMarvisCredentialFromRaw(raw string) (*MarvisCredential, bool) {
	if c, ok := parseMarvisCredential([]byte(raw)); ok {
		return c, true
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &root); err != nil || root == nil {
		return nil, false
	}
	entry := root
	if sub, ok := root["marvis"].(map[string]any); ok && sub != nil {
		entry = sub
	}
	meta, _ := entry["metadata"].(map[string]any)
	access, _ := entry["access"].(string)
	refresh, _ := entry["refresh"].(string)
	openid := ""
	if meta != nil {
		openid, _ = meta["openid"].(string)
	}
	if openid == "" {
		openid, _ = entry["uid"].(string)
	}
	guid := ""
	if meta != nil {
		guid, _ = meta["guid"].(string)
	}
	if access == "" || refresh == "" || openid == "" || guid == "" {
		return nil, false
	}
	loginType := "1"
	if meta != nil && meta["loginType"] == "2" {
		loginType = "2"
	}
	cred := &MarvisCredential{
		AccessToken:  access,
		RefreshToken: refresh,
		OpenID:       openid,
		GUID:         guid,
		LoginType:    loginType,
	}
	if meta != nil {
		if nick, ok := meta["nickname"].(string); ok && nick != "" {
			cred.Nickname = nick
		}
	}
	if exp, ok := entry["expires"].(float64); ok && exp > 0 && !math.IsNaN(exp) && !math.IsInf(exp, 0) {
		cred.ExpiresAt = strconv.FormatInt(int64(exp), 10)
	}
	return cred, true
}

// MarvisCredentialExpiresAtMs 返回 Marvis 凭据的毫秒级过期时间戳（0 表示未知）。
func MarvisCredentialExpiresAtMs(c *MarvisCredential) int64 { return marvisCredentialExpiresAtMs(c) }

func marvisCredentialExpiresAtMs(c *MarvisCredential) int64 {
	if c == nil || strings.TrimSpace(c.ExpiresAt) == "" {
		return 0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(c.ExpiresAt), 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v > 1e12 {
		return int64(v)
	}
	return int64(v * 1000)
}

func marvisFallbackTTLMs(loginType string) int64 {
	if loginType == "2" {
		return 2 * time.Hour.Milliseconds()
	}
	return 7 * 24 * time.Hour.Milliseconds()
}

func marvisLanguageOf(loginType string) string {
	if loginType == "2" {
		return "WX"
	}
	return "QC"
}

func marvisAccountLabel(nickname, loginType string) string {
	platform := "QQ"
	if loginType == "2" {
		platform = "微信"
	}
	name := strings.TrimSpace(nickname)
	if name == "" {
		return platform
	}
	return platform + "·" + name
}

// ── 静态目录（11 个文本模型，与上游 marvis-product.ts 完全一致） ─────────

func marvisFallbackModels() ModelTable {
	return ModelTable{
		{ID: "deepseek-v4.1-flash-external", Alias: "deepseek-v4.1-flash-external", QuotaType: "limited", Note: "ctx 1000000"},
		{ID: "deepseek-v4-pro-external", Alias: "deepseek-v4-pro-external", QuotaType: "limited", Note: "ctx 1000000"},
		{ID: "deepseek-v4.1-flash-official", Alias: "deepseek-v4.1-flash-official", QuotaType: "limited", Note: "ctx 1000000"},
		{ID: "hy3-preview-agent-real", Alias: "hy3-preview-agent-real", QuotaType: "limited", Note: "ctx 1000000"},
		{ID: "hunyuan-turbos-vision", Alias: "hunyuan-turbos-vision", QuotaType: "limited", Note: "ctx 32000"},
		{ID: "venus-vision-llm", Alias: "venus-vision-llm", QuotaType: "limited", Note: "ctx 200000"},
		{ID: "main-auto", Alias: "main-auto", QuotaType: "limited", Note: "ctx 200000"},
		{ID: "file-auto", Alias: "file-auto", QuotaType: "limited", Note: "ctx 200000"},
		{ID: "computer-auto", Alias: "computer-auto", QuotaType: "limited", Note: "ctx 200000"},
		{ID: "browser-auto", Alias: "browser-auto", QuotaType: "limited", Note: "ctx 200000"},
		{ID: "app-auto", Alias: "app-auto", QuotaType: "limited", Note: "ctx 200000"},
	}
}

func normalizeMarvisModelID(model string) string {
	trimmed := strings.TrimSpace(model)
	lower := strings.ToLower(trimmed)
	if lower == "0" || lower == "deepseek-v4-1-flash-261017" {
		return marvisDefaultSlotID
	}
	for _, md := range marvisFallbackModels() {
		if strings.ToLower(md.ID) == lower {
			return md.ID
		}
	}
	return trimmed
}

// ── UAL 签名与两套请求头（严格分离） ──────────────────────────────────────

// marvisUALSignature 计算 `/v3/*` 业务接口签名：md5(query + timestamp + accessKey + nonce)。
func marvisUALSignature(query, timestamp, nonce string) string {
	sum := md5.Sum([]byte(query + timestamp + marvisAccessKey + nonce))
	return hex.EncodeToString(sum[:])
}

// marvisBusinessHeaders 构造业务接口请求头（含 UAL 签名四件套）。
func marvisBusinessHeaders(cred *MarvisCredential, query string) map[string]string {
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	var rb [2]byte
	_, _ = rand.Read(rb[:])
	nonce := strconv.Itoa(1000 + int(rb[0])*35+int(rb[1])%35)
	if len(nonce) > 4 {
		nonce = nonce[:4]
	}
	return map[string]string{
		"Accept":                  "*/*",
		"Content-Type":            "application/json; charset=utf-8",
		"User-Agent":              marvisBrowserUA,
		"Ual-Access-Businessid":   marvisBusinessID,
		"Ual-Access-Timestamp":    ts,
		"Ual-Access-Nonce":        nonce,
		"Ual-Access-Signature":    marvisUALSignature(query, ts, nonce),
		"Ual-Access-Guid":         cred.GUID,
		"Ual-Access-Access-Token": cred.AccessToken,
		"Ual-Access-Login-Type":   cred.LoginType,
		"Ual-Access-Openid":       cred.OpenID,
	}
}

// marvisExtPayload 固定键序构造紧凑 JSON（不能有空格）。
type marvisExtPayload struct {
	Qimei36               string `json:"qimei36"`
	OSVersion             string `json:"osVersion"`
	GUID                  string `json:"guid"`
	Uskey                 string `json:"uskey"`
	Nonce                 string `json:"nonce"`
	ReqScene              int    `json:"reqScene"`
	TaskType              string `json:"taskType"`
	ClientVersion         string `json:"clientVersion"`
	ClientPlatform        string `json:"clientPlatform"`
	ClientPlatformVersion string `json:"clientPlatformVersion"`
	IsIoa                 bool   `json:"isIoa"`
}

func marvisRandomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func marvisNewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// marvisLLMHeaders 构造推理接口请求头（严禁带 UAL 签名头）。
func marvisLLMHeaders(ctx context.Context, client *http.Client, cred *MarvisCredential, model, accept string) (map[string]string, error) {
	if model == "" {
		model = "main-auto"
	}
	if accept == "" {
		accept = "application/json"
	}
	id := marvisRandomHex(16)
	convID := "conv_" + id
	respID := "resp_" + id
	nonce := marvisNewUUID()
	agentTag := "main"
	scene := "agent_chat"

	qimei36, err := marvisFreshQimei36Fn(ctx, client)
	if err != nil {
		return nil, err
	}
	dev18, err := marvisDeriveDev18(cred.OpenID, qimei36)
	if err != nil {
		return nil, err
	}
	busInfo := strings.Join([]string{
		"marvisAgentTag=" + agentTag,
		"marvisConversationID=" + convID,
		"marvisResponseID=" + respID,
		"marvisScene=" + scene,
		"model=" + model,
		"nonce=" + nonce,
		"originOpenID=" + cred.OpenID,
	}, "&")
	uskey, err := marvisMintUskey(qimei36, busInfo, &marvisMintUskeyOptions{Dev18: dev18})
	if err != nil {
		return nil, err
	}
	extBytes, _ := json.Marshal(marvisExtPayload{
		Qimei36:               qimei36,
		OSVersion:             marvisOSVersion,
		GUID:                  cred.GUID,
		Uskey:                 uskey,
		Nonce:                 nonce,
		ReqScene:              0,
		TaskType:              "user",
		ClientVersion:         marvisDefaultClientVersion,
		ClientPlatform:        marvisClientPlatform,
		ClientPlatformVersion: marvisClientPlatformVersion,
		IsIoa:                 false,
	})
	return map[string]string{
		"Accept":                      accept,
		"Content-Type":                "application/json",
		"User-Agent":                  marvisClientUA,
		"X-Stainless-Lang":            "python",
		"X-Stainless-Package-Version": "2.32.0",
		"X-Stainless-OS":              "Windows",
		"X-Stainless-Arch":            "other:amd64",
		"X-Stainless-Runtime":         "CPython",
		"X-Stainless-Runtime-Version": "3.11.9",
		"X-Stainless-Async":           "async:asyncio",
		"X-Stainless-Raw-Response":    "true",
		"X-Stainless-Read-Timeout":    "600.0",
		"X-Stainless-Retry-Count":     "0",
		"Authorization":               "Bearer placeholder",
		"Ual-Access-Openid":           cred.OpenID,
		"Ual-Access-Access-Token":     cred.AccessToken,
		"Ual-Access-Login-Type":       "6",
		"Ual-Access-Guid":             cred.GUID,
		"Ual-Access-Requestid":        respID,
		"Marvis-AgentTag":             agentTag,
		"Marvis-Conversation-ID":      convID,
		"Marvis-Response-ID":          respID,
		"Marvis-Scene":                scene,
		"Marvis-Protocol-Version":     "1000",
		"X-Device-GUID":               cred.GUID,
		"Ual-Access-MarvisExt":        string(extBytes),
	}, nil
}

// ── 推理 Augment 与响应拦截 ───────────────────────────────────────────────

func (m *Manager) marvisCredentialFor(accountID string) (*MarvisCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "marvis" {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential("marvis", acc.CredentialRef)
	if !ok {
		return nil, fmt.Errorf("jethub: marvis credential missing for account %s", accountID)
	}
	cred, ok := parseMarvisCredential(raw)
	if !ok {
		return nil, fmt.Errorf("jethub: marvis credential invalid for account %s", accountID)
	}
	return cred, nil
}

func (m *Manager) marvisAugment(r *http.Request, body []byte, _, keyID, upstreamModel string) ([]byte, error) {
	cred, err := m.marvisCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	normModel := normalizeMarvisModelID(upstreamModel)
	var doc map[string]any
	if json.Unmarshal(body, &doc) == nil && doc != nil {
		if normModel != "" {
			doc["model"] = normModel
		}
		if patched, merr := json.Marshal(doc); merr == nil {
			body = patched
		}
	}
	accept := "application/json"
	if s, ok := doc["stream"].(bool); ok && s {
		accept = "text/event-stream"
	}
	headers, err := marvisLLMHeaders(r.Context(), m.httpClient("marvis"), cred, normModel, accept)
	if err != nil {
		return nil, err
	}
	// 严禁把 UAL 签名头带到模型网关
	r.Header.Del("Ual-Access-Businessid")
	r.Header.Del("Ual-Access-Timestamp")
	r.Header.Del("Ual-Access-Nonce")
	r.Header.Del("Ual-Access-Signature")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return body, nil
}

func marvisBusinessCodeOf(body string) (int, bool) {
	var env struct {
		Code any `json:"code"`
	}
	if json.Unmarshal([]byte(body), &env) != nil || env.Code == nil {
		return 0, false
	}
	switch v := env.Code.(type) {
	case float64:
		return int(v), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func (m *Manager) marvisInterceptResponse(resp *http.Response, upstreamModel string) (io.Reader, int64, error) {
	// 200 非 SSE 响应可能内嵌业务码 4100403（认证失效）
	if resp.StatusCode == http.StatusOK {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.Contains(ct, "text/event-stream") {
			return nil, 0, nil
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if code, ok := marvisBusinessCodeOf(string(raw)); ok && code == 4100403 {
			return nil, 0, fmt.Errorf("marvis: 登录态已过期（code 4100403），请续期或重新登录")
		}
		return bytes.NewReader(raw), 0, nil
	}
	if resp.StatusCode < 400 {
		return nil, 0, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	text := string(raw)
	lower := strings.ToLower(text)
	code, hasCode := marvisBusinessCodeOf(text)

	// ① 上下文超限（优先于额度/限流）
	if strings.Contains(lower, "context length") ||
		strings.Contains(lower, "context window") ||
		(strings.Contains(lower, "context") && strings.Contains(lower, "limit")) ||
		strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "reduce the length") ||
		strings.Contains(lower, "too many tokens") ||
		strings.Contains(lower, "input tokens exceed") {
		resp.StatusCode = http.StatusRequestEntityTooLarge
		return bytes.NewReader(raw), 0, nil
	}
	// ② 4100404 uskey/QIMEI 门禁（非账号/IP 问题，不锁号）
	if (hasCode && code == 4100404) || resp.StatusCode == http.StatusForbidden {
		return nil, 0, fmt.Errorf("marvis: HTTP %d（uskey/QIMEI 门禁拦截，非账号/IP 问题，code=%d）：%.240s", resp.StatusCode, code, text)
	}
	// ③ 额度耗尽 → 锁到 UTC+8 次日零点
	if resp.StatusCode == http.StatusPaymentRequired ||
		strings.Contains(lower, "insufficient") ||
		strings.Contains(lower, "quota") ||
		strings.Contains(lower, "balance") {
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("marvis: 令牌额度耗尽（%s）", upstreamModel),
		}
	}
	// ④ 模型侧不可用（4130001 无效模型 id / 4100402 / HTTP 404），优先于通用 400/422
	if (hasCode && (code == 4130001 || code == 4100402)) || resp.StatusCode == http.StatusNotFound {
		return nil, 0, fmt.Errorf("marvis: model_unavailable（模型 %s 不可用，HTTP %d，code=%d）：%.240s", upstreamModel, resp.StatusCode, code, text)
	}
	// ⑤ 瞬时参数抖动 3000101 → 视为瞬时 503 允许换号重试
	if hasCode && code == 3000101 {
		resp.StatusCode = http.StatusServiceUnavailable
		return bytes.NewReader(raw), 0, nil
	}
	return bytes.NewReader(raw), 0, nil
}

// ── 钱包余额查询（/v3/marvis_get_wallet） ─────────────────────────────────

func readMarvisAmount(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && x >= 0 {
			return math.Floor(x), true
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 {
			return math.Floor(f), true
		}
	}
	return 0, false
}

// MarvisBalance 查询 Marvis 令牌钱包余额。
func (m *Manager) MarvisBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, err := m.marvisCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	body := "{}"
	reqCtx, cancel := context.WithTimeout(ctx, marvisRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, marvisBaseURL+marvisBalancePath, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range marvisBusinessHeaders(cred, body) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("marvis").Do(req)
	if err != nil {
		return nil, fmt.Errorf("marvis: 令牌余额查询失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("marvis: 登录态已过期或凭据无效（HTTP %d），请重新登录", resp.StatusCode)
	}
	var doc struct {
		Code any    `json:"code"`
		Msg  string `json:"msg"`
		Data *struct {
			TotalTokens  any `json:"total_tokens"`
			UsedTokens   any `json:"used_tokens"`
			FrozenTokens any `json:"frozen_tokens"`
			AvailTokens  any `json:"avail_tokens"`
			Status       any `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("marvis: 余额响应非 JSON（HTTP %d）", resp.StatusCode)
	}
	if fmt.Sprintf("%v", doc.Code) != "0" {
		return nil, fmt.Errorf("marvis: 未返回令牌余额（code=%v %s）", doc.Code, doc.Msg)
	}
	if doc.Data == nil {
		return nil, fmt.Errorf("marvis: 钱包响应缺少 data")
	}
	total, okTotal := readMarvisAmount(doc.Data.TotalTokens)
	used, okUsed := readMarvisAmount(doc.Data.UsedTokens)
	if !okTotal || !okUsed {
		return nil, fmt.Errorf("marvis: 钱包响应缺少 total_tokens/used_tokens")
	}
	avail, okAvail := readMarvisAmount(doc.Data.AvailTokens)
	if !okAvail {
		avail = math.Max(0, total-used)
	}
	active := fmt.Sprintf("%v", doc.Data.Status) == "1"
	return &CreditBalance{
		Total: avail,
		Packages: []CreditPackage{{
			Name:      "令牌用量",
			Unit:      "token",
			Remaining: avail,
			Total:     total,
			Used:      used,
			Active:    active,
		}},
	}, nil
}

// ── 续期（/marvis_client_login/marvis_refresh_token） ─────────────────────

// RefreshMarvisAccount 刷新指定 Marvis 账号令牌并写回。
func (m *Manager) RefreshMarvisAccount(ctx context.Context, accountID string) error {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "marvis" {
		return errAccountNotFound(accountID)
	}
	cred, err := m.marvisCredentialFor(accountID)
	if err != nil {
		return err
	}
	reqBody, _ := json.Marshal(map[string]any{
		"userInfo": map[string]any{
			"openId":       cred.OpenID,
			"refreshToken": cred.RefreshToken,
			"accessToken":  cred.AccessToken,
			"loginType":    "Marvis",
		},
	})
	reqCtx, cancel := context.WithTimeout(ctx, marvisRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, marvisBaseURL+marvisRefreshPath, bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	for k, v := range marvisBusinessHeaders(cred, string(reqBody)) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("marvis").Do(req)
	if err != nil {
		return fmt.Errorf("marvis: 续期请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var doc struct {
		Code     int    `json:"code"`
		Msg      string `json:"msg"`
		UserInfo *struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    any    `json:"expires_in"`
		} `json:"user_info"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("marvis: 续期响应非 JSON（HTTP %d）", resp.StatusCode)
	}
	if doc.Code != 0 {
		if doc.Code == -107 || doc.Code == -101 {
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
		}
		return fmt.Errorf("marvis: 续期失败（code %d %s）", doc.Code, doc.Msg)
	}
	next := *cred
	if doc.UserInfo != nil {
		if doc.UserInfo.AccessToken != "" {
			next.AccessToken = doc.UserInfo.AccessToken
		}
		if doc.UserInfo.RefreshToken != "" {
			next.RefreshToken = doc.UserInfo.RefreshToken
		}
		if sec, ok := readMarvisAmount(doc.UserInfo.ExpiresIn); ok && sec > 0 {
			next.ExpiresAt = strconv.FormatInt(time.Now().UnixMilli()+int64(sec)*1000, 10)
		}
	}
	credJSON, _ := json.Marshal(next)
	return m.SetCredential("marvis", acc.CredentialRef, credJSON, marvisCredentialExpiresAtMs(&next), next.RefreshToken != "")
}

// ── 浏览器登录（CDP 回调拦截 + code 换证） ────────────────────────────────

func marvisAuthorizeURL(loginType, guid, state string) string {
	if loginType == "2" {
		q := url.Values{
			"appid":         {marvisWXAppID},
			"redirect_uri":  {marvisRedirectURI() + "?login_type=WX"},
			"response_type": {"code"},
			"scope":         {"snsapi_login"},
			"state":         {guid},
		}
		return "https://open.weixin.qq.com/connect/qrconnect?" + q.Encode()
	}
	q := url.Values{
		"which":         {"Login"},
		"display":       {"pc"},
		"response_type": {"code"},
		"client_id":     {marvisQQAppID},
		"redirect_uri":  {marvisRedirectURI() + "?login_type=QC"},
		"state":         {state},
	}
	return "https://graph.qq.com/oauth2.0/authorize?" + q.Encode()
}

func isMarvisCallbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if !strings.Contains(strings.ToLower(u.Path), marvisCallbackPath) {
		return false
	}
	q := u.Query()
	return q.Has("code") || q.Has("error")
}

// runMarvisCDPCaptureFn 允许单测注入替身；默认通过 cdp_capture.go 复用 chromedp 拦截 OAuth 回调。
var runMarvisCDPCaptureFn = runMarvisCDPCaptureViaURL

func runMarvisCDPCaptureViaURL(ctx context.Context, authURL, proxyURL string, timeout time.Duration) (string, error) {
	vals, err := runCDPCaptureFn(ctx, cdpCaptureSpec{
		LoginURL:       authURL,
		ProxyURL:       proxyURL,
		Timeout:        timeout,
		LocalStorageJS: `location.href`,
		CheckLocalStorage: func(raw string) (map[string]string, bool) {
			if isMarvisCallbackURL(raw) {
				return map[string]string{"url": raw}, true
			}
			return nil, false
		},
	})
	if err != nil {
		return "", err
	}
	return vals["url"], nil
}

func (m *Manager) marvisExchangeCode(ctx context.Context, code, loginType, guid, state string) (*MarvisCredential, error) {
	q := url.Values{
		"login_type": {marvisLanguageOf(loginType)},
		"code":       {code},
	}
	if state != "" {
		q.Set("state", state)
	}
	u := marvisRedirectURI() + "?" + q.Encode()
	reqCtx, cancel := context.WithTimeout(ctx, marvisRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", marvisBrowserUA)
	req.Header.Set("Ual-Access-Guid", guid)

	base := m.httpClient("marvis")
	noRedir := *base
	noRedir.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedir.Do(req)
	if err != nil {
		return nil, fmt.Errorf("marvis: 换取登录凭据失败：%w", err)
	}
	defer resp.Body.Close()

	cookies := map[string]string{}
	for _, c := range resp.Cookies() {
		name := strings.ToLower(strings.TrimSpace(c.Name))
		val, err := url.QueryUnescape(c.Value)
		if err != nil {
			val = c.Value
		}
		cookies[name] = val
	}
	if access := cookies["accesstoken"]; access != "" {
		openid := cookies["openid"]
		if openid == "" {
			return nil, fmt.Errorf("marvis: 登录响应缺少 openid")
		}
		refresh := cookies["refreshtoken"]
		if refresh == "" {
			return nil, fmt.Errorf("marvis: 登录响应缺少 refresh_token")
		}
		expMs := time.Now().UnixMilli() + marvisFallbackTTLMs(loginType)
		if rawExp := cookies["access_token_expire_time"]; rawExp != "" {
			if f, err := strconv.ParseFloat(rawExp, 64); err == nil && f > 0 {
				if f > 1e12 {
					expMs = int64(f)
				} else {
					expMs = int64(f * 1000)
				}
			}
		}
		return &MarvisCredential{
			AccessToken:  access,
			RefreshToken: refresh,
			OpenID:       openid,
			GUID:         guid,
			LoginType:    loginType,
			Nickname:     cookies["nickname"],
			ExpiresAt:    strconv.FormatInt(expMs, 10),
		}, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return nil, fmt.Errorf("marvis: 换证响应缺少 access_token（HTTP %d）：%.200s", resp.StatusCode, string(raw))
}

func (m *Manager) marvisFetchUserProfile(ctx context.Context, cred *MarvisCredential) string {
	bodyBytes, _ := json.Marshal(map[string]any{
		"userInfo": map[string]any{
			"openId":       cred.OpenID,
			"accessToken":  cred.AccessToken,
			"refreshToken": cred.RefreshToken,
			"loginType":    marvisLanguageOf(cred.LoginType),
			"guid":         cred.GUID,
		},
	})
	reqCtx, cancel := context.WithTimeout(ctx, marvisRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, marvisBaseURL+marvisUserInfoPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return ""
	}
	for k, v := range marvisBusinessHeaders(cred, string(bodyBytes)) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("marvis").Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var doc struct {
		Ret      int    `json:"ret"`
		NickName string `json:"nick_name"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&doc) == nil && doc.Ret == 0 {
		return strings.TrimSpace(doc.NickName)
	}
	return ""
}

// StartMarvisBrowserLogin 启动隔离 Chromium 窗口并在回调后换取凭据。
func (m *Manager) StartMarvisBrowserLogin(ctx context.Context, loginType string) (*StartedLogin, error) {
	if loginType != "2" {
		loginType = "1"
	}
	guid := marvisRandomHex(16)
	state := guid
	if loginType == "1" {
		state = "0." + strconv.FormatInt(time.Now().UnixNano()%1_000_000_000, 10)
	}
	authURL := marvisAuthorizeURL(loginType, guid, state)
	var proxyURL string
	if m.ProxyEnabled("marvis") && m.proxyURL != nil {
		proxyURL = m.proxyURL.String()
	}

	resultCh := make(chan LoginOutcome, 1)
	runCtx, cancel := context.WithCancel(ctx)
	go func() {
		defer cancel()
		cbURL, err := runMarvisCDPCaptureFn(runCtx, authURL, proxyURL, marvisBrowserLoginTimeout)
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		u, err := url.Parse(cbURL)
		if err != nil {
			resultCh <- LoginOutcome{Err: fmt.Errorf("marvis: 回调 URL 无效：%w", err)}
			return
		}
		if e := u.Query().Get("error"); e != "" {
			resultCh <- LoginOutcome{Err: fmt.Errorf("marvis: 授权未完成（%s）", e)}
			return
		}
		code := u.Query().Get("code")
		if code == "" {
			resultCh <- LoginOutcome{Err: fmt.Errorf("marvis: 回调缺少 code")}
			return
		}
		cred, err := m.marvisExchangeCode(runCtx, code, loginType, guid, state)
		if err != nil {
			resultCh <- LoginOutcome{Err: err}
			return
		}
		if nick := m.marvisFetchUserProfile(runCtx, cred); nick != "" {
			cred.Nickname = nick
		} else if cred.Nickname == "" && len(cred.OpenID) >= 8 {
			cred.Nickname = cred.OpenID[:8]
		}
		credJSON, _ := json.Marshal(cred)
		resultCh <- LoginOutcome{
			CredentialJSON: credJSON,
			ExpiresAt:      marvisCredentialExpiresAtMs(cred),
			Refreshable:    cred.RefreshToken != "",
		}
	}()

	return &StartedLogin{
		LoginURL: authURL,
		Result:   resultCh,
		cancel:   cancel,
	}, nil
}

// CompleteMarvisLogin 写凭据并回填账号昵称。
func (m *Manager) CompleteMarvisLogin(accountID string, credJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	if err := m.SetCredential("marvis", acc.CredentialRef, credJSON, expiresAt, refreshable); err != nil {
		return err
	}
	if cred, ok := parseMarvisCredential(credJSON); ok {
		if label := marvisAccountLabel(cred.Nickname, cred.LoginType); label != "" {
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Nickname = label })
		}
	}
	return nil
}

// 确保 config 包被引用（ModelTable 依赖）。
var _ = config.ModelDef{}
