package jethub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// CodeArtsUserAgent 是官方 CodeArts Agent IDE 内核的出站 User-Agent
// （对齐 ref llm-adapter.ts CODEARTS_USER_AGENT；华为 WAF 按 UA 首 product token 拒发 403 TM.00000001）。
const CodeArtsUserAgent = "codearts/1.0.0-1147257973136832"

// codeartsMaxOutputCap is the upstream-verified output ceiling for the capped
// models (ref 916c647 / da0a2ad 实测 2026-10-01，R5 由 5334547 扩集合，并补入
// deepseek-v4.1-flash-1017):
// deepseek-v4-flash、deepseek-v4-pro、GLM-5.2、glm-5.3-flash、
// deepseek-v4.1-flash、deepseek-v4.1-flash-1017 都会拒绝 128000（INVALID_REQUEST），
// 65536 可用。其它模型不动。
const codeartsMaxOutputCap = 65536

// codeartsCappedModel reports whether the model is subject to the output cap.
func codeartsCappedModel(model string) bool {
	switch model {
	case "GLM-5.2", "deepseek-v4-flash", "deepseek-v4-pro",
		"glm-5.3-flash", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017":
		return true
	}
	return false
}

// codeartsClampMaxTokens caps max_tokens / max_completion_tokens on the
// outbound body for the capped models (ref normalizeMaxTokens semantics:
// min(value, 65536)). Returns the original slice when nothing changes so the
// common path keeps byte-for-byte passthrough.
func codeartsClampMaxTokens(body []byte, model string) []byte {
	if len(body) == 0 || !codeartsCappedModel(model) {
		return body
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	changed := false
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		if v, ok := obj[field].(float64); ok && v > codeartsMaxOutputCap {
			obj[field] = float64(codeartsMaxOutputCap)
			changed = true
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// isCodeArtsBenefitModel 查询远端 gateway/config 拉取并缓存的 benefit 模型集合
// （默认空集，不再硬编码静态兜底表，避免上游把模型改常规通道后盲带 maas_type: benefit 触发 4004.200）。
// 具体缓存与读取见 codearts_models.go。
func isCodeArtsBenefitModel(model string) bool {
	return isCodeArtsBenefitModelCached(model)
}

// CodeArtsAugmentHook returns the provider-specific augment function wired at
// app startup (Manager.SetAugmenter("codearts", ...)).
func (m *Manager) CodeArtsAugmentHook() RequestAugmenterFunc {
	return m.codeartsAugment
}

// CodeArtsAugment implements the provider augment hook: it signs the outbound
// request with SDK-HMAC-SHA256 using the account credential resolved by
// keyID, injecting maas_type: benefit for benefit models.
//
// Contract notes (from ref llm-adapter.ts):
//   - extra signed headers (maas_type) must also be sent verbatim;
//   - Chat-Id/Session-Id/lang headers are appended after signing;
//   - the body is forwarded unchanged except the output cap for the capped
//     models (ref 916c647/da0a2ad).
//
// R1-1 (ref 3bf2be7): when the retry loop resends after a benefit-not-found
// rejection it marks the client request with the header to drop; this hook
// then omits `maas_type` for that attempt. The marker must survive the header
// wipe below (the interceptor reads it to tell "already retried once").
func (m *Manager) codeartsAugment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	cred, err := m.credentialForAccount("codearts", keyID)
	if err != nil {
		return nil, err
	}
	dropHeader := retryDropHeaderOf(r)
	extra := map[string]string{}
	if isCodeArtsBenefitModel(upstreamModel) && dropHeader != "maas_type" {
		extra["maas_type"] = "benefit"
	}
	body = codeartsClampMaxTokens(body, upstreamModel)
	signed, err := SignHuaweiRequest(cred.AccessKeyID, cred.SecretAccessKey, cred.SecurityToken, "POST", r.URL.String(), body, extra)
	if err != nil {
		return nil, err
	}
	// Replace the outbound header set with the signed headers (they ARE the
	// request identity for Huawei APIG) + attribution headers.
	ApplySignedHeaders(r.Header.Set, signed)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", CodeArtsUserAgent)
	r.Header.Set("Chat-Id", chatSessionID(keyID))
	r.Header.Set("Session-Id", chatSessionID(keyID))
	r.Header.Set("lang", "en")
	r.Header.Set("Authorization", signed["Authorization"])
	if dropHeader != "" {
		r.Header.Set(upstreamerr.RetryDropHeaderMarker, dropHeader)
	}
	return body, nil
}

// chatSessionID derives a stable per-key session id (the plugin uses random
// UUIDs per adapter; a stable hex id per account keeps prompt_cache_key
// working across calls without extra state).
func chatSessionID(keyID string) string {
	sum := sha256.Sum256([]byte("jethub-codearts:" + keyID))
	return hex.EncodeToString(sum[:16])
}

// credentialForAccount resolves + parses the stored credential JSON.
func (m *Manager) credentialForAccount(provider, keyID string) (*CodeArtsCredential, error) {
	acc, ok := m.FindAccount(keyID)
	if !ok || acc.Provider != provider {
		return nil, fmt.Errorf("jethub: account %s not found for %s", keyID, provider)
	}
	raw, ok := m.Credential(provider, acc.CredentialRef)
	if !ok {
		return nil, fmt.Errorf("jethub: credential missing for account %s", keyID)
	}
	var cred CodeArtsCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("jethub: parse credential for %s: %w", keyID, err)
	}
	if cred.AccessKeyID == "" || cred.SecretAccessKey == "" || cred.SecurityToken == "" {
		return nil, fmt.Errorf("jethub: credential incomplete for %s (re-login required)", keyID)
	}
	return &cred, nil
}
