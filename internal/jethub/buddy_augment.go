package jethub

import (
	"encoding/json"
	"net/http"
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
		if len(body) > 0 {
			var parsed map[string]any
			if err := json.Unmarshal(body, &parsed); err == nil && parsed != nil {
				schemaChanged := sanitizeOpenAITools(parsed, false)
				fpChanged := rewriteTencentBodyMessages(parsed, p.ID)
				if schemaChanged || fpChanged {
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
		r.Header.Set("User-Agent", resolveBuddyUserAgent(p, upstreamModel))
		return body, nil
	}
}

type simpleError struct{ msg string }

func (e *simpleError) Error() string { return e.msg }

func errAccountNotFound(id string) error { return &simpleError{"jethub: account " + id + " not found"} }
func errCredentialMissing(id string) error {
	return &simpleError{"jethub: credential missing for " + id}
}
