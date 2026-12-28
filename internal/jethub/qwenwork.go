package jethub

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// 千问办公（QwenWork）国内站（qwenwork）与国际站（qwenworkintl）产品配置、凭据、
// PKCE 网页授权登录、PAT 兑换、令牌续期、动态目录与三档积分钱包。
// 对齐上游 R14：src/qwenwork-product.ts / qwenwork.ts / qwenwork-oauth.ts / qwenwork-credits.ts。

const (
	qwenworkClientVersion = "2.9.1"
	qwenworkUserAgent     = "QwenWork/2.9.1 (Windows; x64)"
	qwenworkChatModesPath = "/api/desktop/chat-modes"
	qwenworkWalletsPath   = "/api/v1/adapter/user/wallets"
	qwenworkPollPath      = "/api/v1/deviceToken/poll"
	qwenworkRefreshPath   = "/api/v1/deviceToken/refresh"
	qwenworkPatPath       = "/api/v1/jobToken/exchange"
	qwenworkSelectPath    = "/device/selectAccounts"
	qwenworkRefreshLeadMs = 15 * 60 * 1000
	qwenworkPollInterval  = 2 * time.Second
	qwenworkLoginTimeout  = 5 * time.Minute
)

type qwenworkProtocol string

const (
	qwenworkProtoOpenAIChat      qwenworkProtocol = "openai/chat-completions"
	qwenworkProtoAnthropic       qwenworkProtocol = "anthropic/messages"
	qwenworkProtoOpenAIResponses qwenworkProtocol = "openai/responses"
	qwenworkProtoGemini          qwenworkProtocol = "gemini"
)

type qwenworkFallbackModel struct {
	ID                string
	Name              string
	Protocol          qwenworkProtocol
	RateMultiplier    float64
	SupportsImage     bool
	SupportsReasoning bool
	ContextWindow     int
}

type qwenworkProduct struct {
	ID             string
	Site           string
	DisplayName    string
	Origin         string
	GatewayBaseURL string
	ClientID       string
	RedirectURI    string
	ClientVersion  string
	UserAgent      string
	FallbackModels []qwenworkFallbackModel
}

var qwenworkCNFallbackModels = []qwenworkFallbackModel{
	{ID: "flash", Name: "标准", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "pro", Name: "高级", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 1, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "qwen4-max", Name: "Qwen4-Max", Protocol: qwenworkProtoAnthropic, RateMultiplier: 1.6, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "qwen3.8-max-preview", Name: "Qwen3.8-Max", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 1.8, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "qwen3.8-flash", Name: "Qwen3.8-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.1, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "kimi-k3.2-flash", Name: "Kimi-K3.2-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.35, SupportsImage: true, SupportsReasoning: true, ContextWindow: 999963},
	{ID: "minimax-m4", Name: "MiniMax-M4", Protocol: qwenworkProtoAnthropic, RateMultiplier: 0.64, SupportsImage: false, SupportsReasoning: true, ContextWindow: 500000},
	{ID: "step-5", Name: "Step-5", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.7, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "glm-5.4", Name: "GLM-5.4", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 1.2, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "ling-3.1-flash", Name: "Ling-3.1-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.1, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "deepseek-flash", Name: "DeepSeek-V4.1-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.1, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "deepseek-v4-pro", Name: "Deepseek-V4-Pro", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.2, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "glm-5.3", Name: "GLM-5.3", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 1.2, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "glm-5.3-flash", Name: "GLM-5.3-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.2, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "kimi-k3.1-pro", Name: "Kimi-K3.1-Pro", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 2.4, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "minimax-m3.1-flash", Name: "MiniMax-M3.1-Flash", Protocol: qwenworkProtoAnthropic, RateMultiplier: 0.8, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
}

var qwenworkIntlFallbackModels = []qwenworkFallbackModel{
	{ID: "qwen3.8-flash", Name: "Qwen3.8-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.1, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "glm-5.3", Name: "GLM-5.3", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 1.2, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "gpt-6.1-sol", Name: "GPT-6.1-Sol", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 2.4, SupportsImage: true, SupportsReasoning: true, ContextWindow: 400000},
	{ID: "qwen3.8-max", Name: "Qwen3.8-Max", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 1.8, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "deepseek-flash", Name: "DeepSeek-V4.1-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.1, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "glm-5.3-flash", Name: "GLM-5.3-Flash", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 0.2, SupportsImage: false, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "kimi-k3.1-pro", Name: "Kimi-K3.1-Pro", Protocol: qwenworkProtoOpenAIChat, RateMultiplier: 2.4, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "qwen4-max", Name: "Qwen4-Max", Protocol: qwenworkProtoAnthropic, RateMultiplier: 1.6, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
	{ID: "minimax-m4", Name: "MiniMax-M4", Protocol: qwenworkProtoAnthropic, RateMultiplier: 0.64, SupportsImage: false, SupportsReasoning: true, ContextWindow: 500000},
	{ID: "minimax-m3.1-flash", Name: "MiniMax-M3.1-Flash", Protocol: qwenworkProtoAnthropic, RateMultiplier: 0.8, SupportsImage: true, SupportsReasoning: true, ContextWindow: 1000000},
}

var qwenworkProducts = map[string]*qwenworkProduct{
	"qwenwork": {
		ID:             "qwenwork",
		Site:           "cn",
		DisplayName:    "千问办公",
		Origin:         "https://qwenwork.cn",
		GatewayBaseURL: "https://gateway.qwenwork.cn",
		ClientID:       "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb",
		RedirectURI:    "qwenwork-cn://",
		ClientVersion:  qwenworkClientVersion,
		UserAgent:      qwenworkUserAgent,
		FallbackModels: qwenworkCNFallbackModels,
	},
	"qwenworkintl": {
		ID:             "qwenworkintl",
		Site:           "intl",
		DisplayName:    "QwenWork (国际版)",
		Origin:         "https://qwenwork.ai",
		GatewayBaseURL: "https://gateway.qwenwork.ai",
		ClientID:       "cc65e5fc-05bd-4f5d-a4e8-0df19aa3d75a",
		RedirectURI:    "qwenwork://",
		ClientVersion:  qwenworkClientVersion,
		UserAgent:      qwenworkUserAgent,
		FallbackModels: qwenworkIntlFallbackModels,
	},
}

func qwenworkProductFor(provider string) *qwenworkProduct {
	if p, ok := qwenworkProducts[provider]; ok {
		return p
	}
	return qwenworkProducts["qwenwork"]
}

// QwenworkCredential 对齐上游 src/qwenwork.ts QwenworkCredential（snake_case 1:1 兼容备份）。
type QwenworkCredential struct {
	AccessToken           string `json:"access_token"`
	RefreshToken          string `json:"refresh_token"`
	ExpiresAt             int64  `json:"expires_at"`
	RefreshTokenExpiresAt int64  `json:"refresh_token_expires_at,omitempty"`
	ClientID              string `json:"client_id"`
	RedirectURI           string `json:"redirect_uri"`
	Site                  string `json:"site"`
	LoginDeviceID         string `json:"login_device_id,omitempty"`
	UserID                string `json:"user_id,omitempty"`
	Sub                   string `json:"sub,omitempty"`
	Nickname              string `json:"nickname,omitempty"`
	Target                string `json:"target,omitempty"`
	TeamID                string `json:"team_id,omitempty"`
}

func init() {
	extract := func(cred jsonRaw) (string, error) {
		var c QwenworkCredential
		if err := jsonUnmarshal(cred, &c); err != nil {
			return "", fmt.Errorf("jethub: parse qwenwork credential: %w", err)
		}
		return c.AccessToken, nil
	}
	RegisterTokenExtractor("qwenwork", extract)
	RegisterTokenExtractor("qwenworkintl", extract)

	RegisterRefreshRunner("qwenwork", func(ctx context.Context, m *Manager) {
		m.RefreshAllQwenwork(ctx, "qwenwork")
	})
	RegisterRefreshRunner("qwenworkintl", func(ctx context.Context, m *Manager) {
		m.RefreshAllQwenwork(ctx, "qwenworkintl")
	})
}

func (m *Manager) qwenworkCredentialFor(accountID string) (*QwenworkCredential, *qwenworkProduct, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || (acc.Provider != "qwenwork" && acc.Provider != "qwenworkintl") {
		return nil, nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		return nil, nil, errCredentialMissing(accountID)
	}
	var cred QwenworkCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, nil, fmt.Errorf("jethub: parse %s credential %s: %w", acc.Provider, accountID, err)
	}
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, nil, errCredentialMissing(accountID)
	}
	return &cred, qwenworkProductFor(acc.Provider), nil
}

func qwenworkGatewayHeaders(prod *qwenworkProduct, token string, jsonBody bool) map[string]string {
	h := map[string]string{
		"Authorization":   "Bearer " + token,
		"User-Agent":      prod.UserAgent,
		"x-client-source": "desktop",
		"x-mule-language": "zh-CN",
	}
	if jsonBody {
		h["Content-Type"] = "application/json"
	}
	return h
}

func qwenworkFallbackModelTable(provider string) ModelTable {
	prod := qwenworkProductFor(provider)
	out := make(ModelTable, 0, len(prod.FallbackModels))
	for _, fm := range prod.FallbackModels {
		note := fmt.Sprintf("ctx %d", fm.ContextWindow)
		if fm.RateMultiplier > 0 {
			note = fmt.Sprintf("ctx %d; %.2gx", fm.ContextWindow, fm.RateMultiplier)
		}
		out = append(out, config.ModelDef{
			ID:        fm.ID,
			Alias:     fm.Name,
			QuotaType: "limited",
			Note:      note,
		})
	}
	return out
}

// --- 协议缓存与动态目录（/api/desktop/chat-modes） ---

var qwenworkProtoCache = struct {
	mu sync.RWMutex
	m  map[string]qwenworkProtocol // key = provider + ":" + modelID
}{m: map[string]qwenworkProtocol{}}

func qwenworkProtocolFor(provider, modelID string) qwenworkProtocol {
	qwenworkProtoCache.mu.RLock()
	if p, ok := qwenworkProtoCache.m[provider+":"+modelID]; ok {
		qwenworkProtoCache.mu.RUnlock()
		return p
	}
	qwenworkProtoCache.mu.RUnlock()
	prod := qwenworkProductFor(provider)
	for _, fm := range prod.FallbackModels {
		if fm.ID == modelID {
			return fm.Protocol
		}
	}
	return qwenworkProtoOpenAIChat
}

func qwenworkRecordProtocol(provider, modelID string, proto qwenworkProtocol) {
	qwenworkProtoCache.mu.Lock()
	qwenworkProtoCache.m[provider+":"+modelID] = proto
	qwenworkProtoCache.mu.Unlock()
}

func qwenworkProtocolOfEntry(entry map[string]any) qwenworkProtocol {
	if jsonStringField(entry, "protocol") == "gemini" || jsonStringField(entry, "default_protocol") == "gemini" {
		return qwenworkProtoGemini
	}
	switch jsonStringField(entry, "format") {
	case "anthropic/messages":
		return qwenworkProtoAnthropic
	case "openai/responses":
		return qwenworkProtoOpenAIResponses
	case "gemini":
		return qwenworkProtoGemini
	default:
		return qwenworkProtoOpenAIChat
	}
}

func parseQwenworkChatModes(provider string, payload map[string]any) ModelTable {
	if payload == nil {
		return nil
	}
	rawCatalog := payload["catalog"]
	if rawCatalog == nil {
		if data, ok := payload["data"].(map[string]any); ok {
			rawCatalog = data["catalog"]
		}
	}
	var entries []map[string]any
	switch c := rawCatalog.(type) {
	case []any:
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				entries = append(entries, m)
			}
		}
	case map[string]any:
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				entries = append(entries, m)
			}
		}
	}
	seen := map[string]bool{}
	var out ModelTable
	for _, entry := range entries {
		if b, ok := entry["enable"].(bool); ok && !b {
			continue
		}
		if b, ok := entry["enabled"].(bool); ok && !b {
			continue
		}
		if jsonStringField(entry, "source") == "user" {
			continue
		}
		id := strings.TrimSpace(jsonStringField(entry, "key"))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		displayName := ""
		if i18n, ok := entry["i18n"].(map[string]any); ok {
			if dn, ok := i18n["display_name"].(map[string]any); ok {
				displayName = firstNonEmpty(jsonStringField(dn, "zh"), jsonStringField(dn, "en"))
			}
		}
		if displayName == "" {
			displayName = firstNonEmpty(jsonStringField(entry, "display_name"), id)
		}
		proto := qwenworkProtocolOfEntry(entry)
		qwenworkRecordProtocol(provider, id, proto)
		out = append(out, config.ModelDef{
			ID:        id,
			Alias:     displayName,
			QuotaType: "limited",
		})
	}
	return out
}

// QwenworkModelsFor 动态拉取千问办公模型目录，失败自动退回兜底表。
func QwenworkModelsFor(ctx context.Context, m *Manager, provider string) ModelTable {
	prod := qwenworkProductFor(provider)
	var token string
	for _, acc := range m.Accounts(provider) {
		if !acc.Enabled {
			continue
		}
		cred, _, err := m.qwenworkCredentialFor(acc.ID)
		if err == nil && cred != nil && cred.AccessToken != "" {
			token = cred.AccessToken
			break
		}
	}
	if token == "" {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, prod.GatewayBaseURL+qwenworkChatModesPath, nil)
	if err != nil {
		return nil
	}
	for k, v := range qwenworkGatewayHeaders(prod, token, false) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient(provider).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	return parseQwenworkChatModes(provider, parsed)
}

// --- PKCE 网页授权登录 + PAT 兑换 + 令牌续期 ---

func qwenworkCreatePKCE() (verifier, challenge string) {
	var b [48]byte
	_, _ = rand.Read(b[:])
	verifier = base64.RawURLEncoding.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func qwenworkRandomUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func qwenworkBuildAuthURL(prod *qwenworkProduct, challenge, nonce, machineID string) string {
	qs := url.Values{}
	qs.Set("challenge", challenge)
	qs.Set("challenge_method", "S256")
	qs.Set("nonce", nonce)
	qs.Set("machine_id", machineID)
	qs.Set("client_id", prod.ClientID)
	qs.Set("redirect_uri", prod.RedirectURI)
	return prod.GatewayBaseURL + qwenworkSelectPath + "?" + qs.Encode()
}

func qwenworkNormalizeExpiryMs(v any, nowMs int64) int64 {
	switch val := v.(type) {
	case float64:
		if val > 1e12 {
			return int64(val)
		}
		if val > 0 {
			return int64(val * 1000)
		}
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
			if f > 1e12 {
				return int64(f)
			}
			return int64(f * 1000)
		}
		if ms := parseISOTime(s); ms > 0 {
			return ms
		}
	}
	return 0
}

func qwenworkBuildCredentialFromSources(prod *qwenworkProduct, sources []map[string]any, fallbackRT, machineID string, nowMs int64) (*QwenworkCredential, error) {
	pickStr := func(keys ...string) string {
		for _, src := range sources {
			for _, k := range keys {
				if s := strings.TrimSpace(jsonStringField(src, k)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	pickVal := func(keys ...string) any {
		for _, src := range sources {
			for _, k := range keys {
				if v, ok := src[k]; ok && v != nil && v != "" {
					return v
				}
			}
		}
		return nil
	}

	token := pickStr("device_token", "token", "access_token")
	if token == "" {
		return nil, errors.New("千问办公响应缺少有效的访问令牌")
	}
	refreshToken := firstNonEmpty(pickStr("refresh_token", "refreshToken"), fallbackRT)
	expiresAt := qwenworkNormalizeExpiryMs(pickVal("expires_at", "expiresAt"), nowMs)
	if expiresAt == 0 {
		if rel := jsonNumberField(sources[0], "expires_in"); rel > 0 {
			expiresAt = nowMs + int64(rel*1000)
		} else if rel := jsonNumberField(sources[0], "expiresIn"); rel > 0 {
			expiresAt = nowMs + int64(rel*1000)
		}
	}
	if expiresAt == 0 {
		expiresAt = jwtExpiresAtMs(token)
	}
	if expiresAt == 0 {
		expiresAt = nowMs + 3600*1000
	}
	rtExpiresAt := qwenworkNormalizeExpiryMs(pickVal("refresh_token_expires_at", "refreshTokenExpiresAt"), nowMs)
	userID := pickStr("user_id", "userId", "sub")
	sub := pickStr("sub")
	nickname := pickStr("user_name", "username", "nickname", "name")
	teamID := pickStr("team_id")
	orgID := pickStr("biz_org_id", "org_id")
	target := pickStr("target", "accountTarget")
	if target != "biz" && target != "c" {
		if orgID != "" || teamID != "" {
			target = "biz"
		} else {
			target = "c"
		}
	}

	return &QwenworkCredential{
		AccessToken:           token,
		RefreshToken:          refreshToken,
		ExpiresAt:             expiresAt,
		RefreshTokenExpiresAt: rtExpiresAt,
		ClientID:              prod.ClientID,
		RedirectURI:           prod.RedirectURI,
		Site:                  prod.Site,
		LoginDeviceID:         machineID,
		UserID:                userID,
		Sub:                   sub,
		Nickname:              nickname,
		Target:                target,
		TeamID:                teamID,
	}, nil
}

// StartQwenworkLogin 启动千问办公 PKCE 网页授权登录并后台轮询 deviceToken。
func (m *Manager) StartQwenworkLogin(ctx context.Context, provider string) (*StartedLogin, error) {
	prod := qwenworkProductFor(provider)
	verifier, challenge := qwenworkCreatePKCE()
	nonce := qwenworkRandomUUID()
	machineID := qwenworkRandomUUID()
	loginURL := qwenworkBuildAuthURL(prod, challenge, nonce, machineID)

	result := make(chan LoginOutcome, 1)
	go func() {
		cred, err := m.pollQwenworkDeviceToken(ctx, prod, nonce, verifier, challenge, machineID)
		if err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		raw, err := json.Marshal(cred)
		if err != nil {
			deliver(result, LoginOutcome{Err: err})
			return
		}
		deliver(result, LoginOutcome{
			CredentialJSON: raw,
			ExpiresAt:      cred.ExpiresAt,
			Refreshable:    cred.RefreshToken != "",
		})
	}()
	return &StartedLogin{LoginURL: loginURL, Result: result}, nil
}

func (m *Manager) pollQwenworkDeviceToken(ctx context.Context, prod *qwenworkProduct, nonce, verifier, challenge, machineID string) (*QwenworkCredential, error) {
	deadline := time.Now().Add(qwenworkLoginTimeout)
	qs := url.Values{}
	qs.Set("nonce", nonce)
	qs.Set("verifier", verifier)
	qs.Set("challenge_method", "S256")
	pollURL := prod.GatewayBaseURL + qwenworkPollPath + "?" + qs.Encode()

	method := http.MethodGet
	postFallback := false
	transientRetries := 0

	for {
		if ctx.Err() != nil {
			return nil, errors.New("千问办公登录已取消")
		}
		if time.Now().After(deadline) {
			return nil, errors.New("千问办公扫码登录超时，请重试")
		}
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var req *http.Request
		var err error
		if method == http.MethodGet {
			req, err = http.NewRequestWithContext(reqCtx, http.MethodGet, pollURL, nil)
		} else {
			payload, _ := json.Marshal(map[string]string{
				"nonce":            nonce,
				"verifier":         verifier,
				"challenge_method": "S256",
			})
			req, err = http.NewRequestWithContext(reqCtx, http.MethodPost, pollURL, bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
		}
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", prod.UserAgent)

		resp, err := m.httpClient(prod.ID).Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return nil, errors.New("千问办公登录已取消")
			}
			select {
			case <-time.After(qwenworkPollInterval):
			case <-ctx.Done():
				return nil, errors.New("千问办公登录已取消")
			}
			continue
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		cancel()

		if resp.StatusCode == http.StatusMethodNotAllowed && !postFallback {
			postFallback = true
			method = http.MethodPost
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			select {
			case <-time.After(qwenworkPollInterval):
			case <-ctx.Done():
				return nil, errors.New("千问办公登录已取消")
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			if (resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests) && transientRetries < 2 {
				transientRetries++
				select {
				case <-time.After(qwenworkPollInterval):
				case <-ctx.Done():
					return nil, errors.New("千问办公登录已取消")
				}
				continue
			}
			return nil, fmt.Errorf("千问办公设备授权轮询失败（HTTP %d）", resp.StatusCode)
		}
		transientRetries = 0

		var parsed map[string]any
		if err := json.Unmarshal(bodyBytes, &parsed); err != nil || parsed == nil {
			select {
			case <-time.After(qwenworkPollInterval):
			case <-ctx.Done():
				return nil, errors.New("千问办公登录已取消")
			}
			continue
		}
		var sources []map[string]any
		if inner, ok := parsed["data"].(map[string]any); ok {
			sources = append(sources, inner)
		}
		sources = append(sources, parsed)

		cred, err := qwenworkBuildCredentialFromSources(prod, sources, "", machineID, nowMillis())
		if err == nil && cred != nil {
			// 校验 nonce / code_challenge 防串号
			for _, src := range sources {
				if bn := jsonStringField(src, "nonce"); bn != "" && bn != nonce {
					return nil, errors.New("设备登录响应 nonce 与本次授权不匹配，请重新登录")
				}
				if bc := jsonStringField(src, "code_challenge"); bc != "" && bc != challenge {
					return nil, errors.New("设备登录响应 challenge 与本次授权不匹配，请重新登录")
				}
			}
			return cred, nil
		}

		// 检查显式拒绝
		errCode := strings.ToLower(firstNonEmpty(jsonStringField(sources[0], "error"), jsonStringField(sources[0], "code"), jsonStringField(sources[0], "status")))
		for _, k := range []string{"access_denied", "expired_token", "expired", "denied", "rejected", "authorization_failed"} {
			if strings.Contains(errCode, k) {
				return nil, fmt.Errorf("千问办公设备授权被拒绝或已过期（%s）", errCode)
			}
		}

		select {
		case <-time.After(qwenworkPollInterval):
		case <-ctx.Done():
			return nil, errors.New("千问办公登录已取消")
		}
	}
}

// ExchangeQwenworkPAT 使用 PAT（personal_token）兑换千问办公凭据。
func (m *Manager) ExchangeQwenworkPAT(ctx context.Context, provider, pat string) (*QwenworkCredential, error) {
	pat = strings.TrimSpace(pat)
	if pat == "" {
		return nil, errors.New("千问办公 PAT 不能为空")
	}
	prod := qwenworkProductFor(provider)
	payload, _ := json.Marshal(map[string]string{"personal_token": pat})
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, prod.GatewayBaseURL+qwenworkPatPath, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", prod.UserAgent)

	resp, err := m.httpClient(provider).Do(req)
	if err != nil {
		return nil, fmt.Errorf("千问办公 PAT 兑换失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("千问办公 PAT 兑换失败（HTTP %d）", resp.StatusCode)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return nil, errors.New("千问办公 PAT 兑换响应不是有效 JSON")
	}
	var sources []map[string]any
	if inner, ok := parsed["data"].(map[string]any); ok {
		sources = append(sources, inner)
	}
	sources = append(sources, parsed)
	return qwenworkBuildCredentialFromSources(prod, sources, "", qwenworkRandomUUID(), nowMillis())
}

// CompleteQwenworkLogin 持久化凭据并回填展示昵称。
func (m *Manager) CompleteQwenworkLogin(accountID string, credJSON []byte, expiresAt int64, refreshable bool) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, expiresAt, refreshable); err != nil {
		return err
	}
	var cred QwenworkCredential
	if jsonUnmarshal(credJSON, &cred) == nil {
		nick := firstNonEmpty(cred.Nickname, cred.UserID, cred.Sub)
		if nick != "" {
			_ = m.UpdateAccount(accountID, func(a *Account) {
				a.Nickname = nick
			})
		}
	}
	return nil
}

// RefreshQwenworkAccount 续期单个千问办公账号凭据。
func (m *Manager) RefreshQwenworkAccount(ctx context.Context, accountID string) error {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return ErrNotFound
	}
	mu := m.refreshLockFor(acc.Provider, acc.CredentialRef)
	mu.Lock()
	defer mu.Unlock()

	cred, prod, err := m.qwenworkCredentialFor(accountID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cred.RefreshToken) == "" {
		return ErrRefreshTokenExpired
	}
	bodyMap := map[string]any{
		"refresh_token": cred.RefreshToken,
		"client_id":     prod.ClientID,
		"redirect_uri":  prod.RedirectURI,
	}
	if cred.Target == "biz" {
		// 关键：biz 无 team_id 时绝不带 target:"biz"，否则上游报 400 INVALID_REFRESH_REQUEST。
		if strings.TrimSpace(cred.TeamID) != "" {
			bodyMap["target"] = "biz"
			bodyMap["team_id"] = strings.TrimSpace(cred.TeamID)
		}
	} else {
		bodyMap["target"] = "c"
	}
	payload, _ := json.Marshal(bodyMap)
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, prod.GatewayBaseURL+qwenworkRefreshPath, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", prod.UserAgent)

	resp, err := m.httpClient(acc.Provider).Do(req)
	if err != nil {
		return fmt.Errorf("千问办公令牌续期失败：%w", err)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if isTerminalRefreshHTTP(resp.StatusCode, raw) {
			if latest, _, err2 := m.qwenworkCredentialFor(accountID); err2 == nil && latest.RefreshToken != "" && latest.RefreshToken != cred.RefreshToken {
				return nil
			}
			_ = m.UpdateAccount(accountID, func(a *Account) { a.Refreshable = false })
			return ErrRefreshTokenExpired
		}
		return fmt.Errorf("千问办公令牌续期失败（HTTP %d）", resp.StatusCode)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return errors.New("千问办公续期响应不是有效 JSON")
	}
	var sources []map[string]any
	if inner, ok := parsed["data"].(map[string]any); ok {
		sources = append(sources, inner)
	}
	sources = append(sources, parsed)
	next, err := qwenworkBuildCredentialFromSources(prod, sources, cred.RefreshToken, cred.LoginDeviceID, nowMillis())
	if err != nil {
		return err
	}
	// 保留既有昵称与账号信息
	if next.Nickname == "" {
		next.Nickname = cred.Nickname
	}
	if next.UserID == "" {
		next.UserID = cred.UserID
	}
	if next.TeamID == "" {
		next.TeamID = cred.TeamID
	}
	if cred.Target != "" {
		next.Target = cred.Target
	}
	credJSON, err := json.Marshal(next)
	if err != nil {
		return err
	}
	// 写回前重读比对 refresh_token，防覆盖并发新登录态
	if latest, _, err2 := m.qwenworkCredentialFor(accountID); err2 == nil && latest.RefreshToken != "" && latest.RefreshToken != cred.RefreshToken {
		return nil
	}
	qwenworkInvalidateMaasSession(acc.Provider, accountID)
	return m.SetCredential(acc.Provider, acc.CredentialRef, credJSON, next.ExpiresAt, next.RefreshToken != "")
}

// RefreshAllQwenwork 后台批量续期临期账号。
func (m *Manager) RefreshAllQwenwork(ctx context.Context, provider string) {
	now := nowMillis()
	for _, acc := range m.Accounts(provider) {
		if !acc.Enabled || !acc.Refreshable {
			continue
		}
		if acc.ExpiresAt > 0 && acc.ExpiresAt-now > qwenworkRefreshLeadMs {
			continue
		}
		_ = m.RefreshQwenworkAccount(ctx, acc.ID)
	}
}

// --- 三档积分与逐钱包精确到期余额（/api/v1/adapter/user/wallets） ---

func qwenworkParseTimeMs(v any) int64 {
	s, ok := v.(string)
	if !ok {
		return 0
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if ms := parseISOTime(s); ms > 0 {
		return ms
	}
	// 无时区日期时间按东八区解析
	cst := time.FixedZone("CST", 8*3600)
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, cst); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

// QwenworkBalance 查询千问办公三档积分与逐钱包到期余额。
func (m *Manager) QwenworkBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, prod, err := m.qwenworkCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, prod.GatewayBaseURL+qwenworkWalletsPath, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range qwenworkGatewayHeaders(prod, cred.AccessToken, false) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient(prod.ID).Do(req)
	if err != nil {
		return nil, fmt.Errorf("查询千问办公积分失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("千问办公积分响应解析失败（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || jsonStringField(env, "code") != "ok" {
		msg := firstNonEmpty(jsonStringField(env, "message"), jsonStringField(env, "msg"), jsonStringField(env, "code"))
		return nil, fmt.Errorf("查询千问办公积分失败（HTTP %d %s）", resp.StatusCode, msg)
	}
	data, _ := env["data"].(map[string]any)
	if data == nil {
		return nil, errors.New("查询千问办公积分失败：响应缺少 data")
	}

	readTier := func(key string) (float64, bool) {
		obj, ok := data[key].(map[string]any)
		if !ok {
			return 0, false
		}
		v, ok := obj["total_balance"].(float64)
		return v, ok
	}
	dailyVal, hasDaily := readTier("daily_credits")
	monthlyVal, hasMonthly := readTier("monthly_credits")
	longtermVal, hasLongterm := readTier("longterm_credits")
	if !hasDaily && !hasMonthly && !hasLongterm {
		return nil, errors.New("查询千问办公积分失败：响应缺少三档积分余额字段")
	}
	tierTotal := dailyVal + monthlyVal + longtermVal
	now := nowMillis()

	var activePkgs []CreditPackage
	var activeSum float64
	detailOK := false
	if aw, ok := data["active_wallets"].(map[string]any); ok {
		if wallets, ok := aw["wallets"].([]any); ok {
			detailOK = true
			for i, item := range wallets {
				rec, ok := item.(map[string]any)
				if !ok {
					detailOK = false
					continue
				}
				bal, ok := rec["balance"].(float64)
				if !ok {
					detailOK = false
					continue
				}
				if bal <= 0 {
					continue
				}
				endMs := qwenworkParseTimeMs(rec["valid_to"])
				if endMs == 0 {
					detailOK = false
					continue
				}
				if endMs > now {
					activeSum += bal
					activePkgs = append(activePkgs, CreditPackage{
						Name:             fmt.Sprintf("积分钱包 %d", i+1),
						Remaining:        bal,
						Total:            bal,
						Active:           true,
						DeductionEndTime: endMs,
					})
				}
			}
		}
	}

	if detailOK && (tierTotal <= 0 || len(activePkgs) > 0) {
		return &CreditBalance{
			Total:    activeSum,
			Packages: activePkgs,
		}, nil
	}

	// 回退三档虚拟包
	var fallbackPkgs []CreditPackage
	if dailyVal > 0 {
		fallbackPkgs = append(fallbackPkgs, CreditPackage{
			Name:             "每日积分",
			Remaining:        dailyVal,
			Total:            dailyVal,
			Active:           true,
			DeductionEndTime: NextUtc8DayStartMs(now),
		})
	}
	if monthlyVal > 0 {
		fallbackPkgs = append(fallbackPkgs, CreditPackage{
			Name:      "月度积分",
			Remaining: monthlyVal,
			Total:     monthlyVal,
			Active:    true,
		})
	}
	if longtermVal > 0 {
		fallbackPkgs = append(fallbackPkgs, CreditPackage{
			Name:      "长期积分",
			Remaining: longtermVal,
			Total:     longtermVal,
			Active:    true,
		})
	}
	return &CreditBalance{
		Total:    tierTotal,
		Packages: fallbackPkgs,
	}, nil
}
