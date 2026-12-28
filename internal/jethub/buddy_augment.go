package jethub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// Buddy chat augment (ref buddy-adapter.ts send()): Bearer auth + X-Domain +
// X-Product-Code + the attribution header family + per-model-family UA.
// Body passes through unchanged (OpenAI-compatible SSE).
func (m *Manager) buddyAugment(p *BuddyProduct) RequestAugmenterFunc {
	return func(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
		acc, ok := m.FindAccount(keyID)
		if !ok || (acc.Provider != p.ID && acc.Provider != "buddy" && acc.Provider != "workbuddy") {
			return nil, errAccountNotFound(keyID)
		}
		raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
		if !ok {
			return nil, errCredentialMissing(keyID)
		}
		var cred BuddyCredential
		if err := jsonUnmarshal(raw, &cred); err != nil {
			return nil, err
		}
		if cred.AccessToken == "" {
			return nil, errCredentialMissing(keyID)
		}
		// ⚠️ R7（上游 commit e261cd6 / 1361706）：不剥离 reasoning_effort，保留思考输出。
		// 工具 JSON Schema 清洗（防 400 `11129`）+ 腾讯系内容指纹窄脱敏（防 11128 内容拦截）：
		// 仅当任一发生实际改写时才重新 Marshal；无变化保持原 slice 字节透传。
		// prompt_cache_key 账户级隔离注入（ref 6e40c8e9）同款纪律：只在真正
		// 注入时重新 Marshal。
		if len(body) > 0 {
			var parsed map[string]any
			if err := json.Unmarshal(body, &parsed); err == nil && parsed != nil {
				schemaChanged := sanitizeOpenAITools(parsed, false)
				fpChanged := rewriteTencentBodyMessages(parsed, p.ID)
				cacheKeyChanged := ensureBuddyPromptCacheKey(parsed, keyID)
				if schemaChanged || fpChanged || cacheKeyChanged {
					if out, err := json.Marshal(parsed); err == nil {
						body = out
					}
				}
			}
		}
		// Full header reset: the signed/attribution set IS the request identity.
		r.Header.Set("Authorization", "Bearer "+cred.AccessToken)
		r.Header.Set("Content-Type", "application/json")
		// X-Domain: product config wins (credential.domain is a login-time
		// snapshot that goes stale after a product migration); empty-string
		// fallback chain preserved (product → credential → "").
		r.Header.Set(buddyHeaderDomain, firstNonEmpty(p.APIDomain, cred.Domain))
		r.Header.Set(buddyHeaderProductCode, p.ProductCode)
		// Attribution family: the billing "使用端" column groups by these; a
		// missing one shows "-" in the console. X-Product = attribution name,
		// NOT the deployment type.
		r.Header.Set("X-Agent-Purpose", "conversation")
		r.Header.Set("X-IDE-Name", p.AttributionName)
		r.Header.Set("X-IDE-Type", p.AttributionName)
		r.Header.Set("X-IDE-Version", p.ClientVersion)
		r.Header.Set(buddyHeaderProduct, p.AttributionName)
		// R14 (78d50b7, GitHub #234): 仅对 workbuddy 的 hy4.1-flash 注入稳定 X-Conversation-ID
		// （缓存命中率 4.0% → 95.5%）；绝不可扩大到 hy4flash / hy4flash-free（触发 403 code 11140）。
		if p.ID == "workbuddy" && upstreamModel == "hy4.1-flash" && r.Header.Get("X-Conversation-ID") == "" {
			r.Header.Set("X-Conversation-ID", buddyPromptCacheKey(keyID))
		}
		r.Header.Set("User-Agent", resolveBuddyUserAgent(p, upstreamModel))
		return body, nil
	}
}

// ensureBuddyPromptCacheKey 缺省时注入 prompt_cache_key（ref 6e40c8e9，
// issue #234）。返回是否真的注入（调用方据此决定要不要重新 Marshal）。
//
// ⚠️ 上游缺陷：adapter 用「每产品一个常量」当缓存分区键 ⇒ 该产品**所有
// 会话、所有账号**共用一个前缀缓存桶（隔离被取消）。本地桥**没有会话
// 概念**（/v1 透传无状态），最细粒度是**每账户**：注入按 keyID 派生的
// 稳定 hex（与 codearts 的 Chat-Id 同款形态），账户之间互相隔离；同一
// 账户内取值恒定（前缀缓存仍可用）。
// ⚠️ 客户端显式带了值 ⇒ 不覆盖（尊重客户端自己的会话语义）；非字符串
// 形态（异常）⇒ 不动。
// ⚠️ 如实登记：上游该修复自身无实测 A/B 收益（「语义纠正、零收益」），
// 本移植同样不承诺命中率提升——它不会更差：跨账户从共享一桶变为各一桶。
func ensureBuddyPromptCacheKey(parsed map[string]any, keyID string) bool {
	if v, ok := parsed["prompt_cache_key"]; ok {
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) != "" {
			return false // 客户端显式带值：不覆盖。
		}
		return false // 非字符串形态（异常）：不动。
	}
	parsed["prompt_cache_key"] = buddyPromptCacheKey(keyID)
	return true
}

// buddyPromptCacheKey 每账户稳定的 32 位 hex（与 codearts chatSessionID 同款形态）。
func buddyPromptCacheKey(keyID string) string {
	sum := sha256.Sum256([]byte("jethub-buddy:" + keyID))
	return hex.EncodeToString(sum[:16])
}

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

func errAccountNotFound(id string) error { return &simpleError{"jethub: account " + id + " not found"} }
func errCredentialMissing(id string) error {
	return &simpleError{"jethub: credential missing for " + id}
}
