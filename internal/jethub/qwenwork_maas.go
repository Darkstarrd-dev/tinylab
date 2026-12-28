package jethub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// 千问办公（QwenWork）MaaS 会话经纪（T1 → T2 铸造与 ttl/2 轮换）+ 多协议推理适配。
// 对齐上游 R14：src/qwenwork-maas.ts / qwenwork-adapter.ts。

const (
	qwenworkDesktopSessionsPath = "/api/desktop-sessions"
	qwenworkTokenExchangePath   = "/v1/access-tokens/exchange"
	qwenworkDefaultTTLMs        = 3_600_000
	qwenworkAnthropicVersion    = "2023-06-01"
)

type qwenworkMaasSession struct {
	AccessToken string
	BaseURL     string
	SessionID   string
	ExpiresAtMs int64
	TTLMs       int64
	MintedAtMs  int64
	T1FP        string
}

var qwenworkMaasCache = struct {
	mu sync.Mutex
	m  map[string]*qwenworkMaasSession // key = provider + ":" + accountID
}{m: map[string]*qwenworkMaasSession{}}

func qwenworkInvalidateMaasSession(provider, accountID string) {
	qwenworkMaasCache.mu.Lock()
	delete(qwenworkMaasCache.m, provider+":"+accountID)
	qwenworkMaasCache.mu.Unlock()
}

func qwenworkT1Fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

func qwenworkNormalizeMaasBaseURL(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if strings.HasSuffix(strings.ToLower(base), "/v1") {
		base = strings.TrimRight(base[:len(base)-3], "/")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("jethub: qwenwork 无效 MaaS base_url: %q", raw)
	}
	return base, nil
}

func qwenworkDeviceType() string {
	switch runtime.GOOS {
	case "windows":
		return "windows"
	case "darwin":
		return "macos"
	case "linux":
		return "linux"
	default:
		return "unknown"
	}
}

func qwenworkParseMaasSessionResponse(body []byte, fallbackSessionID, fallbackBaseURL string, fallbackTTL int64, nowMs int64) (*qwenworkMaasSession, error) {
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil || parsed == nil {
		return nil, errors.New("jethub: qwenwork MaaS 会话响应不是有效 JSON")
	}
	unwrap := func(key string) any {
		if v, ok := parsed[key]; ok && v != nil {
			return v
		}
		if d, ok := parsed["data"].(map[string]any); ok {
			return d[key]
		}
		return nil
	}
	unwrapStr := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := unwrap(k).(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	unwrapNum := func(keys ...string) int64 {
		for _, k := range keys {
			if f, ok := unwrap(k).(float64); ok && f > 0 {
				return int64(f)
			}
		}
		return 0
	}

	token := unwrapStr("access_token", "accessToken", "token")
	if token == "" {
		return nil, errors.New("jethub: qwenwork MaaS 会话响应缺少 access_token")
	}
	rawBase := firstNonEmpty(unwrapStr("base_url", "baseUrl"), fallbackBaseURL)
	baseURL, err := qwenworkNormalizeMaasBaseURL(rawBase)
	if err != nil {
		return nil, err
	}
	ttlMs := unwrapNum("ttl_ms", "ttlMs")
	if ttlMs == 0 {
		if rel := unwrapNum("expires_in", "ttl"); rel > 0 {
			if rel < 100_000 {
				ttlMs = rel * 1000
			} else {
				ttlMs = rel
			}
		}
	}
	if ttlMs <= 0 {
		ttlMs = fallbackTTL
	}
	if ttlMs <= 0 {
		ttlMs = qwenworkDefaultTTLMs
	}
	if ttlMs < 30_000 {
		ttlMs = 30_000
	}
	expMs := unwrapNum("expires_at_ms", "expiresAtMs", "expires_at")
	if expMs > 0 && expMs < 1e11 {
		expMs *= 1000
	}
	if expMs <= 0 {
		expMs = nowMs + ttlMs
	}
	return &qwenworkMaasSession{
		AccessToken: token,
		BaseURL:     baseURL,
		SessionID:   firstNonEmpty(unwrapStr("session_id", "sessionId"), fallbackSessionID),
		ExpiresAtMs: expMs,
		TTLMs:       ttlMs,
		MintedAtMs:  nowMs,
	}, nil
}

func (m *Manager) qwenworkResolveMaasSession(ctx context.Context, provider, accountID string, cred *QwenworkCredential, prod *qwenworkProduct) (*qwenworkMaasSession, error) {
	key := provider + ":" + accountID
	fp := qwenworkT1Fingerprint(cred.AccessToken)
	now := nowMillis()

	qwenworkMaasCache.mu.Lock()
	cached := qwenworkMaasCache.m[key]
	if cached != nil && cached.T1FP == fp && now-cached.MintedAtMs < cached.TTLMs/2 && now < cached.ExpiresAtMs-30_000 {
		out := *cached
		qwenworkMaasCache.mu.Unlock()
		return &out, nil
	}
	var oldCopy *qwenworkMaasSession
	if cached != nil && cached.T1FP == fp {
		c := *cached
		oldCopy = &c
	}
	qwenworkMaasCache.mu.Unlock()

	// 若已有旧 T2 且未过期，优先走 /v1/access-tokens/exchange 轮换
	if oldCopy != nil && oldCopy.BaseURL != "" && oldCopy.AccessToken != "" && now < oldCopy.ExpiresAtMs {
		if rotated, err := m.qwenworkExchangeMaasToken(ctx, provider, prod, oldCopy); err == nil {
			rotated.T1FP = fp
			qwenworkMaasCache.mu.Lock()
			qwenworkMaasCache.m[key] = rotated
			qwenworkMaasCache.mu.Unlock()
			out := *rotated
			return &out, nil
		}
	}

	// 铸造新 T2 会话：POST {gatewayBaseUrl}/api/desktop-sessions
	sessID := qwenworkRandomUUID()
	if oldCopy != nil && oldCopy.SessionID != "" {
		sessID = oldCopy.SessionID
	}
	minted, err := m.qwenworkMintMaasSession(ctx, provider, prod, cred.AccessToken, sessID)
	if err != nil {
		return nil, err
	}
	minted.T1FP = fp
	qwenworkMaasCache.mu.Lock()
	qwenworkMaasCache.m[key] = minted
	qwenworkMaasCache.mu.Unlock()
	out := *minted
	return &out, nil
}

func (m *Manager) qwenworkMintMaasSession(ctx context.Context, provider string, prod *qwenworkProduct, t1Token, sessionID string) (*qwenworkMaasSession, error) {
	payload, _ := json.Marshal(map[string]any{
		"session_id":     sessionID,
		"client_type":    "desktop",
		"client_version": prod.ClientVersion,
	})
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, prod.GatewayBaseURL+qwenworkDesktopSessionsPath, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	for k, v := range qwenworkGatewayHeaders(prod, t1Token, true) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient(provider).Do(req)
	if err != nil {
		return nil, fmt.Errorf("jethub: qwenwork desktop-sessions 失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("jethub: qwenwork desktop-sessions 返回 HTTP %d: %.200s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return qwenworkParseMaasSessionResponse(raw, sessionID, "", qwenworkDefaultTTLMs, nowMillis())
}

func (m *Manager) qwenworkExchangeMaasToken(ctx context.Context, provider string, prod *qwenworkProduct, old *qwenworkMaasSession) (*qwenworkMaasSession, error) {
	payload, _ := json.Marshal(map[string]any{"session_id": old.SessionID})
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, old.BaseURL+qwenworkTokenExchangePath, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+old.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", prod.UserAgent)
	resp, err := m.httpClient(provider).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return qwenworkParseMaasSessionResponse(raw, old.SessionID, old.BaseURL, old.TTLMs, nowMillis())
}

// qwenworkCustomize 解析动态 MaaS 会话（T2 + base_url），按模型协议构建请求体与 x-mm-* 头。
func (m *Manager) qwenworkCustomize(r *http.Request, body []byte, provider, keyID, upstreamModel string) (string, []byte, error) {
	cred, prod, err := m.qwenworkCredentialFor(keyID)
	if err != nil {
		return "", nil, err
	}
	sess, err := m.qwenworkResolveMaasSession(r.Context(), provider, keyID, cred, prod)
	if err != nil {
		return "", nil, err
	}
	proto := qwenworkProtocolFor(provider, upstreamModel)

	outBody := body
	urlPath := "/v1/chat/completions"
	isAnthropic := false
	if proto == qwenworkProtoAnthropic {
		urlPath = "/v1/messages"
		isAnthropic = true
		converted, convErr := minimaxBuildRequest(minimaxIsAnthropicEntry(minimaxEntryPathOf(r)), body, upstreamModel)
		if convErr != nil {
			return "", nil, convErr
		}
		outBody = converted
	} else if len(body) > 0 {
		var payload map[string]any
		if json.Unmarshal(body, &payload) == nil && payload != nil {
			if stream, _ := payload["stream"].(bool); stream {
				opts, _ := payload["stream_options"].(map[string]any)
				if opts == nil {
					payload["stream_options"] = map[string]any{"include_usage": true}
					if b, err := json.Marshal(payload); err == nil {
						outBody = b
					}
				}
			}
		}
	}

	reqID := qwenworkRandomUUID()
	traceID := strings.ReplaceAll(qwenworkRandomUUID(), "-", "")
	r.Header.Set("Authorization", "Bearer "+sess.AccessToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("User-Agent", prod.UserAgent)
	r.Header.Set("x-session-id", sess.SessionID)
	r.Header.Set("x-mm-client-request-id", reqID)
	r.Header.Set("x-mm-client-trace-id", traceID)
	r.Header.Set("x-mm-client-request-source", "qwenwork_desktop")
	r.Header.Set("x-mm-device-type", qwenworkDeviceType())
	if isAnthropic {
		r.Header.Set("anthropic-version", qwenworkAnthropicVersion)
	} else {
		r.Header.Del("anthropic-version")
	}

	return sess.BaseURL + urlPath, outBody, nil
}

func (m *Manager) qwenworkInterceptResponse(clientReq *http.Request, resp *http.Response, provider, keyID, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil {
		return nil, 0, nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		qwenworkInvalidateMaasSession(provider, keyID)
		return nil, 0, nil
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("%s: 积分额度不足（HTTP 402）：%.160s", provider, strings.TrimSpace(string(raw))),
		}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && qwenworkProtocolFor(provider, upstreamModel) == qwenworkProtoAnthropic {
		return m.minimaxInterceptResponse(clientReq, resp, upstreamModel, isStream)
	}
	return nil, 0, nil
}
