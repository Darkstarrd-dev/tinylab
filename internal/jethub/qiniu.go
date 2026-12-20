package jethub

// Qiniu（七牛云 AI）适配实现。
//
// 对齐 ref/deepseek-harness-codearts/src/qiniu-product.ts / qiniu.ts /
// qiniu-messages.ts / qiniu-adapter.ts：
//   - 端点：https://api.qnaigc.com/v1/chat/completions（标准 OpenAI SSE）；
//   - 凭据：长期静态 API Key（access_token 字段，不绑死 sk- 前缀，仅要求 ≥16 位安全字符）；
//   - 远端目录：GET /v1/models（5min 成功 / 30s 失败 / 无账号不打公网，离线回落 77 条实测快照）；
//   - 请求增广：sanitizeOpenAITools(body, false) 修复 GitHub #217 工具 schema 400；
//   - 响应拦截：上下文超限放行、401/403 先于额度恒归 auth 不锁池、402/额度文案锁至 UTC+8 次日零点、
//     200 + 非 SSE HTML 风控页拦截防误判空流。

import (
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

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/upstreamerr"
)

var (
	qiniuBaseURL  = "https://api.qnaigc.com/v1"
	qiniuChatPath = "/chat/completions"
	qiniuModels   = "/models"
)

var qiniuKeyShapeRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{16,}$`)

// QiniuCredential 是七牛云静态 API Key 持久化凭据（字段名必须为 access_token）。
type QiniuCredential struct {
	AccessToken string `json:"access_token"`
	Nickname    string `json:"nickname,omitempty"`
	ExpiresAt   string `json:"expires_at,omitempty"`
	UserID      string `json:"user_id,omitempty"`
}

func init() {
	RegisterTokenExtractor("qiniu", func(cred jsonRaw) (string, error) {
		var c QiniuCredential
		if err := jsonUnmarshal(cred, &c); err != nil {
			return "", fmt.Errorf("jethub: parse qiniu credential: %w", err)
		}
		return c.AccessToken, nil
	})
	RegisterCatalogInvalidator("qiniu", InvalidateQiniuCatalogCache)
	// 软刷新（ref badd46fa）：手动强刷/周期刷新失败保留既有目录。
	RegisterCatalogRefresher("qiniu", func() {
		qiniuCatalogCache.mu.Lock()
		qiniuCatalogCache.fetched = time.Time{}
		qiniuCatalogCache.failed = false
		qiniuCatalogCache.mu.Unlock()
	})
}

// maskQiniuKey 将合法 API Key 打码为 前4…后4，不合法返回空串。
func maskQiniuKey(key string) string {
	trimmed := strings.TrimSpace(key)
	if !qiniuKeyShapeRe.MatchString(trimmed) {
		return ""
	}
	return trimmed[:4] + "…" + trimmed[len(trimmed)-4:]
}

func (m *Manager) qiniuCredentialFor(accountID string) (*QiniuCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != "qiniu" {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential("qiniu", acc.CredentialRef)
	if !ok {
		return nil, errCredentialMissing(accountID)
	}
	var cred QiniuCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("jethub: parse qiniu credential %s: %w", accountID, err)
	}
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, errCredentialMissing(accountID)
	}
	return &cred, nil
}

// AddQiniuAccount 添加或复用一个七牛云 API Key 账号。
func (m *Manager) AddQiniuAccount(apiKey, nickname string) (string, bool, error) {
	key := strings.TrimSpace(apiKey)
	if !qiniuKeyShapeRe.MatchString(key) {
		return "", false, errors.New("API Key 格式不正确（至少 16 位字母/数字/下划线/短横线/点号）")
	}
	nick := strings.TrimSpace(nickname)
	if nick == "" {
		nick = maskQiniuKey(key)
	}
	// 按 access_token 去重复用
	for _, acc := range m.Accounts("qiniu") {
		if cred, err := m.qiniuCredentialFor(acc.ID); err == nil && cred.AccessToken == key {
			if nickname != "" && acc.Nickname != nick {
				_ = m.UpdateAccount(acc.ID, func(a *Account) { a.Nickname = nick })
			}
			return acc.ID, true, nil
		}
	}
	id, ref := NewAccountID("qiniu")
	if err := m.AddAccount(Account{
		ID:            id,
		Provider:      "qiniu",
		Nickname:      nick,
		Enabled:       true,
		CredentialRef: ref,
		CreatedAt:     nowMillis(),
		Refreshable:   false,
	}); err != nil {
		return "", false, err
	}
	credRaw, err := json.Marshal(QiniuCredential{AccessToken: key, Nickname: nick})
	if err != nil {
		return "", false, err
	}
	if err := m.SetCredential("qiniu", ref, credRaw, 0, false); err != nil {
		return "", false, err
	}
	return id, false, nil
}

// qiniuAugment 注入 Bearer 鉴权与 Accept 头，并清洗 tools JSON Schema（GitHub #217）。
func (m *Manager) qiniuAugment(r *http.Request, body []byte, _, keyID, _ string) ([]byte, error) {
	cred, err := m.qiniuCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	r.Header.Set("Content-Type", "application/json")
	if r.Header.Get("Accept") == "" {
		r.Header.Set("Accept", "text/event-stream")
	}
	if len(body) > 0 {
		var payload map[string]any
		if json.Unmarshal(body, &payload) == nil && payload != nil {
			if sanitizeOpenAITools(payload, false) {
				if out, err := json.Marshal(payload); err == nil {
					body = out
				}
			}
		}
	}
	return body, nil
}

// qiniuInterceptResponse 分类七牛云响应错误并守住 200 HTML 风控页。
// 顺序严格对齐 ref qiniu-product.ts::classifyQiniuError：
// 1) 上下文超限不写限流、不换号；
// 2) 401/403 先于额度恒归 auth（绝不写次日锁封池）；
// 3) 402/额度文案锁至 UTC+8 次日零点；
// 4) 200 + text/html 风控页显式报错而非当空流。
func (m *Manager) qiniuInterceptResponse(resp *http.Response, _ string, isStream bool) (io.Reader, int64, error) {
	if resp == nil || resp.Body == nil {
		return nil, 0, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if isStream && ct != "" && !strings.Contains(ct, "text/event-stream") && strings.Contains(ct, "text/html") {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			return nil, 0, fmt.Errorf("qiniu: 上游返回 HTML 页面（非 SSE 流，可能触发风控）：%.160s", strings.TrimSpace(string(raw)))
		}
		return nil, 0, nil
	}
	// 非 2xx：读取一次错误体用于语义判定，再按需放回或返回语义错误。
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	bodyStr := string(raw)
	lower := strings.ToLower(bodyStr)
	// 1) 上下文超限：不写冷却、直接交由代理原样回传客户端触发压缩。
	if strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "context length") ||
		strings.Contains(lower, "context window") ||
		strings.Contains(lower, "too many tokens") ||
		strings.Contains(lower, "input tokens exceed") {
		resp.Body = io.NopCloser(strings.NewReader(bodyStr))
		return nil, 0, nil
	}
	// 2) 401/403 先于额度判 auth（不变式 1：绝不把认证故障放大成次日封池）。
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		resp.Body = io.NopCloser(strings.NewReader(bodyStr))
		return nil, 0, nil
	}
	// 3) 429 限流交代理常规退避（尊重 Retry-After）。
	if resp.StatusCode == http.StatusTooManyRequests ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "throttl") {
		resp.Body = io.NopCloser(strings.NewReader(bodyStr))
		return nil, 0, nil
	}
	// 4) 402 或额度/余额耗尽文案：锁至 UTC+8 次日零点（七牛每日 250 额度按 UTC+8 重置）。
	if resp.StatusCode == http.StatusPaymentRequired ||
		strings.Contains(lower, "insufficient") ||
		strings.Contains(lower, "quota") ||
		strings.Contains(lower, "balance") {
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("qiniu: 每日额度已用尽（HTTP %d）：%.160s", resp.StatusCode, strings.TrimSpace(bodyStr)),
		}
	}
	resp.Body = io.NopCloser(strings.NewReader(bodyStr))
	return nil, 0, nil
}

// --- 远端目录与 77 条实测快照 ---

var qiniuCatalogCache = struct {
	mu       sync.Mutex
	models   ModelTable
	fetched  time.Time
	failed   bool
	inflight bool
}{}

// InvalidateQiniuCatalogCache 清空七牛云远端模型目录缓存。
func InvalidateQiniuCatalogCache() {
	qiniuCatalogCache.mu.Lock()
	qiniuCatalogCache.models = nil
	qiniuCatalogCache.fetched = time.Time{}
	qiniuCatalogCache.failed = false
	qiniuCatalogCache.mu.Unlock()
}

// QiniuModelsFor 挂在 Product.ModelsFor：5min 成功 / 30s 失败 / 无账号不打公网。
func QiniuModelsFor(m *Manager) ModelTable {
	if m == nil {
		return qiniuFallbackModels()
	}
	qiniuCatalogCache.mu.Lock()
	now := time.Now()
	if len(qiniuCatalogCache.models) > 0 && now.Sub(qiniuCatalogCache.fetched) < 5*time.Minute {
		out := qiniuCatalogCache.models
		qiniuCatalogCache.mu.Unlock()
		return out
	}
	if qiniuCatalogCache.failed && now.Sub(qiniuCatalogCache.fetched) < 30*time.Second {
		qiniuCatalogCache.mu.Unlock()
		return qiniuFallbackModels()
	}
	if qiniuCatalogCache.inflight {
		qiniuCatalogCache.mu.Unlock()
		return qiniuFallbackModels()
	}
	var apiKey string
	for _, acc := range m.Accounts("qiniu") {
		if !acc.Enabled {
			continue
		}
		if cred, err := m.qiniuCredentialFor(acc.ID); err == nil && cred != nil && cred.AccessToken != "" {
			apiKey = cred.AccessToken
			break
		}
	}
	if apiKey == "" {
		qiniuCatalogCache.mu.Unlock()
		return qiniuFallbackModels()
	}
	qiniuCatalogCache.inflight = true
	qiniuCatalogCache.mu.Unlock()

	tctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var parsed ModelTable
	if req, err := http.NewRequestWithContext(tctx, http.MethodGet, qiniuBaseURL+qiniuModels, nil); err == nil {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Accept", "application/json")
		if resp, rerr := m.httpClient("qiniu").Do(req); rerr == nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				parsed = parseQiniuRemoteCatalog(raw)
			}
		}
	}
	qiniuCatalogCache.mu.Lock()
	qiniuCatalogCache.inflight = false
	qiniuCatalogCache.fetched = time.Now()
	qiniuCatalogCache.failed = len(parsed) == 0
	if len(parsed) > 0 {
		qiniuCatalogCache.models = parsed
	}
	kept := qiniuCatalogCache.models // 失败时 = 旧目录（keep-on-failure，ref badd46fa）
	qiniuCatalogCache.mu.Unlock()
	if len(parsed) > 0 {
		return parsed
	}
	if len(kept) > 0 {
		return kept // 旧比没有强：刷新失败保留既有目录
	}
	return qiniuFallbackModels()
}

func parseQiniuRemoteCatalog(raw []byte) ModelTable {
	var doc struct {
		Data []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ContextLength int    `json:"context_length"`
			ContextWindow int    `json:"context_window"`
			Limit         *struct {
				Context int `json:"context"`
			} `json:"limit"`
			Modalities *struct {
				Input []string `json:"input"`
			} `json:"modalities"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &doc) != nil || len(doc.Data) == 0 {
		return nil
	}
	fbCtx := map[string]int{}
	for _, entry := range qiniuRemoteSnapshot {
		fbCtx[entry.id] = entry.ctx
	}
	seen := map[string]bool{}
	var out ModelTable
	for _, item := range doc.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ctxWin := item.ContextLength
		if ctxWin <= 0 {
			ctxWin = item.ContextWindow
		}
		if ctxWin <= 0 && item.Limit != nil {
			ctxWin = item.Limit.Context
		}
		if ctxWin <= 0 {
			ctxWin = fbCtx[id]
		}
		note := ""
		if ctxWin > 0 {
			note = fmt.Sprintf("ctx %d", ctxWin)
		}
		if item.Modalities != nil {
			for _, m := range item.Modalities.Input {
				if strings.EqualFold(m, "image") {
					if note != "" {
						note += "; image"
					} else {
						note = "image"
					}
					break
				}
			}
		}
		alias := strings.TrimSpace(item.Name)
		if alias == "" {
			alias = id
		}
		out = append(out, config.ModelDef{
			ID:        id,
			Alias:     alias,
			QuotaType: "limited",
			Note:      note,
		})
	}
	return out
}

type qiniuSnapshotItem struct {
	id  string
	ctx int
}

// qiniuRemoteSnapshot 对齐 ref qiniu-product.ts QINIU_REMOTE_SNAPSHOT（77 条实测快照）。
var qiniuRemoteSnapshot = []qiniuSnapshotItem{
	{"meituan/longcat-flash-lite", 256000},
	{"qwen3-vl-30b-a3b-thinking", 128000},
	{"doubao-1.5-pro-32k", 128000},
	{"doubao-1.5-thinking-pro", 128000},
	{"doubao-1.5-vision-pro", 128000},
	{"glm-4.5", 131072},
	{"kimi-k2", 128000},
	{"qwen-turbo", 1000000},
	{"qwen-vl-max-2025-01-25", 128000},
	{"qwen2.5-vl-72b-instruct", 128000},
	{"qwen3-235b-a22b", 128000},
	{"qwen3-30b-a3b", 40000},
	{"qwen3-235b-a22b-instruct-2507", 262144},
	{"qwen3-235b-a22b-thinking-2507", 262144},
	{"qwen3-coder-480b-a35b-instruct", 262000},
	{"doubao-seed-1.6", 256000},
	{"doubao-seed-1.6-flash", 256000},
	{"doubao-seed-1.6-thinking", 256000},
	{"qwen3-next-80b-a3b-thinking", 131072},
	{"qwen3-next-80b-a3b-instruct", 131072},
	{"z-ai/glm-4.6", 200000},
	{"moonshotai/kimi-k2-thinking", 256000},
	{"z-ai/glm-4.7", 200000},
	{"qwen3-30b-a3b-thinking-2507", 126000},
	{"tencent/hy3-preview", 262144},
	{"qwen/qwen3.6-27b", 262100},
	{"nvidia/nemotron-3-ultra-550b-a55b0-free", 1000000},
	{"moonshotai/kimi-k3-free", 1048576},
	{"z-ai/glm-5.1", 200000},
	{"moonshotai/kimi-k2.6", 262000},
	{"qwen/qwen3.7-max", 1000000},
	{"minimax/minimax-m3", 1000000},
	{"moonshotai/kimi-k2.7-code", 262144},
	{"z-ai/glm-5.2", 1000000},
	{"qwen/qwen3.7-plus", 1000000},
	{"bytedance/doubao-seed-2-1-pro", 256000},
	{"bytedance/doubao-seed-2-1-turbo", 256000},
	{"stepfun/step-3.7-flash", 256000},
	{"moonshotai/kimi-k3", 1048576},
	{"deepseek/deepseek-v4-flash-20260731", 1000000},
	{"qwen/qwen3.8-max", 1000000},
	{"deepseek/deepseek-v4-pro-0813", 1000000},
	{"z-ai/glm-5.3", 1000000},
	{"deepseek/deepseek-v4-flash-vision-exp", 1000000},
	{"qwen/qwen3.8-flash-next", 1000000},
	{"z-ai/glm-5.3-flash", 1000000},
	{"tencent/hy4-preview", 1000000},
	{"deepseek/deepseek-v4.1-flash", 1000000},
	{"qwen/qwen3.7-flash", 1000000},
	{"xiaomi/mimo-v2.6-pro", 1000000},
	{"xiaomi/mimo-v2.6-flash", 1000000},
	{"bytedance/doubao-seed-2-1-lite", 1024000},
	{"deepseek/deepseek-v4.1-flash-1017", 1000000},
	{"minimax/minimax-m3.1-flash", 1000000},
	{"qiniu/conatus-free", 1000000},
	{"moonshotai/kimi-k3.1-pro", 1048576},
	{"moonshotai/kimi-k3.1-pro-highspeed", 1048576},
	{"doubao-seed-2.0-code", 256000},
	{"doubao-seed-2.0-pro", 256000},
	{"minimax/minimax-m2.5-highspeed", 204800},
	{"MiniMax-M1", 1000000},
	{"doubao-seed-2.0-mini", 256000},
	{"minimax/minimax-m2", 200000},
	{"moonshotai/kimi-k2.5", 256000},
	{"minimax/minimax-m2.5", 204800},
	{"minimax/minimax-m2.7", 204800},
	{"doubao-seed-2.0-lite", 256000},
	{"qwen3.5-397b-a17b", 256000},
	{"qwen-max-2025-01-25", 128000},
	{"qwen3-32b", 40000},
	{"qwen3-max-preview", 256000},
	{"qwen3-30b-a3b-instruct-2507", 128000},
	{"minimax/minimax-m2.1", 204800},
	{"z-ai/glm-5", 200000},
	{"qwen3-max", 262144},
	{"qwen/qwen3.6-plus", 1000000},
	{"qwen/qwen3.5-plus", 1000000},
}

func qiniuFallbackModels() ModelTable {
	out := make(ModelTable, 0, len(qiniuRemoteSnapshot))
	for _, entry := range qiniuRemoteSnapshot {
		out = append(out, config.ModelDef{
			ID:        entry.id,
			Alias:     entry.id,
			QuotaType: "limited",
			Note:      fmt.Sprintf("ctx %d", entry.ctx),
		})
	}
	return out
}
