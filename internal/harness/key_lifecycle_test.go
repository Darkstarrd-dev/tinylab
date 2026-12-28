// key_lifecycle_test.go — Key 增删不读明文、单 Key pinnedKeyID 探活与
// recommendedAction、删除清理 manualPins & QuotaTracker（验收套件 1）。
package harness

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

// TestKeyAddNeverReturnsPlaintext 验证 key_add/key_list 的响应绝不携带
// Key 明文（安全红线 1），只含掩码/指纹/长度。
func TestKeyAddNeverReturnsPlaintext(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	secret := "sk-super-secret-value-1234567890"

	dto, apiErr := env.Svc.KeyAdd("prov-test", KeyAddRequest{Key: secret, Name: "Added"})
	if apiErr != nil {
		t.Fatalf("KeyAdd failed: %v", apiErr)
	}
	raw, _ := json.Marshal(dto)
	if strings.Contains(string(raw), secret) {
		t.Fatal("key_add response leaked plaintext key")
	}
	if dto.MaskedKey == "" || dto.Fingerprint == "" {
		t.Fatalf("key_add response missing maskedKey/fingerprint: %+v", dto)
	}
	if dto.KeyLength != len(secret) {
		t.Fatalf("keyLength = %d, want %d", dto.KeyLength, len(secret))
	}

	// key_list 同样不含明文。
	list, apiErr := env.Svc.KeyList("prov-test")
	if apiErr != nil {
		t.Fatalf("KeyList failed: %v", apiErr)
	}
	listRaw, _ := json.Marshal(list)
	if strings.Contains(string(listRaw), secret) {
		t.Fatal("key_list response leaked plaintext key")
	}
	// 新增的 key 出现在列表中（按指纹识别）。
	found := false
	for _, k := range list.Keys {
		if k.Fingerprint == dto.Fingerprint {
			found = true
		}
	}
	if !found {
		t.Fatal("added key not present in key_list")
	}
	// 注册表内部确实存了明文（功能正确性），但只存在于内存配置。
	p, _ := env.Reg.GetProvider("prov-test")
	stored := false
	for _, k := range p.Keys {
		if k.Key == secret {
			stored = true
		}
	}
	if !stored {
		t.Fatal("key not stored in registry")
	}
}

// TestKeyUpdateAndDelete 验证 key_update 部分更新与 key_delete。
func TestKeyUpdateAndDelete(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	dto, apiErr := env.Svc.KeyAdd("prov-test", KeyAddRequest{Key: "sk-x1", Name: "n1"})
	if apiErr != nil {
		t.Fatalf("KeyAdd: %v", apiErr)
	}
	inactive := false
	updated, apiErr := env.Svc.KeyUpdate("prov-test", dto.ID, KeyUpdateRequest{IsActive: &inactive, Name: new("n2")})
	if apiErr != nil {
		t.Fatalf("KeyUpdate: %v", apiErr)
	}
	if updated.IsActive || updated.Name != "n2" {
		t.Fatalf("update not applied: %+v", updated)
	}
	res, apiErr := env.Svc.KeyDelete("prov-test", []string{dto.ID})
	if apiErr != nil {
		t.Fatalf("KeyDelete: %v", apiErr)
	}
	if len(res.Deleted) != 1 || res.Deleted[0] != dto.ID {
		t.Fatalf("delete result wrong: %+v", res)
	}
	list, _ := env.Svc.KeyList("prov-test")
	for _, k := range list.Keys {
		if k.ID == dto.ID {
			t.Fatal("deleted key still listed")
		}
	}
}

// TestKeyDeleteCleansManualPinAndQuotaTracker 验证删除 Key 的两处清理
// 缺口闭环：Selector.manualPins 与 QuotaTracker。
func TestKeyDeleteCleansManualPinAndQuotaTracker(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	const kid = "key-a"
	// 制造清理目标：手动钉选 + 配额视图条目。
	env.Sel.SetManualKey("prov-test", kid)
	env.Quota.Update("Test Provider", "gpt-4o", kid, "Key A", 100, 50, 2)
	if env.Sel.ManualKey("prov-test") != kid {
		t.Fatal("precondition: manual pin not set")
	}
	foundQuota := quotaHas(env, kid)
	if !foundQuota {
		t.Fatal("precondition: quota entry not present")
	}

	if _, apiErr := env.Svc.KeyDelete("prov-test", []string{kid}); apiErr != nil {
		t.Fatalf("KeyDelete: %v", apiErr)
	}
	if env.Sel.ManualKey("prov-test") != "" {
		t.Fatal("manual pin not cleared after key delete")
	}
	if quotaHas(env, kid) {
		t.Fatal("quota tracker entry not removed after key delete")
	}
}

// TestKeyDeleteFreeHubRejected 验证 FreeHub provider 的 key 写操作被拦截。
func TestKeyDeleteFreeHubRejected(t *testing.T) {
	fh := newFakeFreeHub()
	env := newTestEnv(t, testEnvOpts{
		FakeProxy: true,
		FreeHub:   fh,
		Providers: []config.Provider{{
			ID: "jethub-cline", Name: "Cline (Jet Hub)", Prefix: "jh",
			APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "acct-1", Key: "cred", Name: "acct", IsActive: true}},
			Models: []config.ModelDef{{ID: "cline-free/x"}},
		}},
	})
	_, apiErr := env.Svc.KeyDelete("jethub-cline", []string{"acct-1"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubReadOnly {
		t.Fatalf("key_delete on freehub = %v, want FREEHUB_READ_ONLY", apiErr)
	}
	_, apiErr = env.Svc.KeyAdd("jethub-cline", KeyAddRequest{Key: "sk-new"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubReadOnly {
		t.Fatalf("key_add on freehub = %v, want FREEHUB_READ_ONLY", apiErr)
	}
}

// TestPinnedKeyProbeNoCooldownPollution 用真实 proxy + 按 Authorization
// 分流的 httptest 上游验证：
//  1. pinnedKeyID 精准探活（key-a → 200 keep；key-b → 429 cooldown_wait）；
//  2. 单次尝试不 failover（429 的 key 上游只收到 1 次请求）；
//  3. 不污染生产冷却态（探测后 key 无任何冷却/锁记录）；
//  4. 返回 traceId 且 trace_get 0ms 命中内存缓存。
func TestPinnedKeyProbeNoCooldownPollution(t *testing.T) {
	var keyARequests, keyBRequests atomic.Int64
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if strings.Contains(auth, "sk-test-b") {
			keyBRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		keyARequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","choices":[{"message":{"content":"pong"}}]}`))
	})
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true, UpstreamHandler: upstream})

	// 全部活跃 key 逐个钉选探活。
	resp, apiErr := env.Svc.ModelProbe(ProbeRequest{Mode: "key-test", ProviderID: "prov-test", ModelID: "gpt-4o"})
	if apiErr != nil {
		t.Fatalf("probe failed: %v", apiErr)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("expected 2 key results, got %d", len(resp.Results))
	}
	byKey := map[string]KeyTestResult{}
	for _, res := range resp.Results {
		byKey[res.KeyID] = res
	}
	a := byKey["key-a"]
	if !a.OK || a.StatusCode != 200 || a.RecommendedAction != "keep" {
		t.Fatalf("key-a probe = %+v, want 200/keep", a)
	}
	b := byKey["key-b"]
	if b.OK || b.StatusCode != 429 || b.RecommendedAction != "cooldown_wait" {
		t.Fatalf("key-b probe = %+v, want 429/cooldown_wait", b)
	}
	// 单次尝试不 failover：key-b 只收到 1 次请求（无重试/换 key）。
	if got := keyBRequests.Load(); got != 1 {
		t.Fatalf("key-b received %d upstream requests, want exactly 1 (single attempt, no failover)", got)
	}
	// 不污染生产冷却态：两个 key 都没有冷却/锁记录。
	for _, kid := range []string{"key-a", "key-b"} {
		ks := env.Reg.GetKeyState("prov-test", kid)
		if ks == nil {
			t.Fatalf("key state missing for %s", kid)
		}
		ks.Lock()
		locks := len(ks.ModelLocks)
		backoff := ks.BackoffLevel
		ks.Unlock()
		if locks != 0 || backoff != 0 {
			t.Fatalf("key %s polluted by probe: locks=%d backoff=%d", kid, locks, backoff)
		}
	}
	// traceId + 内存缓存命中。
	if a.TraceID == "" || b.TraceID == "" {
		t.Fatalf("probe results missing traceId: a=%q b=%q", a.TraceID, b.TraceID)
	}
	rec, ok := env.Svc.Traces().Get(a.TraceID)
	if !ok {
		t.Fatalf("trace %s not in memory cache", a.TraceID)
	}
	if rec.Status != "success" {
		t.Fatalf("trace status = %q, want success", rec.Status)
	}
}

// TestPinnedKeyProbeSingleKeyId 验证指定单个 keyId 的精准探活与
// disable/delete 建议映射（401 → disable，404 → delete）。
func TestPinnedKeyProbeSingleKeyId(t *testing.T) {
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(auth, "sk-test-b"):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid key"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"model gone"}}`))
		}
	})
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true, UpstreamHandler: upstream})

	resp, apiErr := env.Svc.ModelProbe(ProbeRequest{Mode: "key-test", ProviderID: "prov-test", ModelID: "gpt-4o", KeyID: "key-b"})
	if apiErr != nil {
		t.Fatalf("probe: %v", apiErr)
	}
	if len(resp.Results) != 1 || resp.Results[0].KeyID != "key-b" {
		t.Fatalf("expected single key-b result, got %+v", resp.Results)
	}
	if resp.Results[0].RecommendedAction != "disable" {
		t.Fatalf("401 → want disable, got %q", resp.Results[0].RecommendedAction)
	}

	resp2, apiErr := env.Svc.ModelProbe(ProbeRequest{Mode: "key-test", ProviderID: "prov-test", ModelID: "gpt-4o", KeyID: "key-a"})
	if apiErr != nil {
		t.Fatalf("probe: %v", apiErr)
	}
	if resp2.Results[0].RecommendedAction != "delete" {
		t.Fatalf("404 → want delete, got %q", resp2.Results[0].RecommendedAction)
	}
}

// TestPinnedKeyNotFound 验证钉选不存在的 keyId 返回 400 级错误（经真实
// proxy 路径的 errPinnedKeyNotFound 终态）。
func TestPinnedKeyNotFound(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	_, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "prov-test", ModelID: "gpt-4o", KeyID: "no-such-key",
	})
	// 钉选 key 不存在 → proxy 写 400 → invoke 归类为上游错误。
	if apiErr == nil {
		t.Fatal("expected error for nonexistent pinned key")
	}
	details, _ := apiErr.Details.(map[string]any)
	if details == nil || details["status"] != http.StatusBadRequest {
		t.Fatalf("expected status 400 in details, got %+v", apiErr.Details)
	}
}

// quotaHas 报告 QuotaTracker 中是否仍存在指定 key 的配额条目。
func quotaHas(env *testEnv, keyID string) bool {
	for _, bar := range env.Quota.All() {
		for _, kq := range bar.Keys {
			if kq.KeyID == keyID {
				return true
			}
		}
	}
	return false
}

// TestRedactedSecretPlaceholderRejected 验证 key_add、key_update 与 provider_validate
// 拒绝 "***"、"sk-***"、"sk-******"、"Basic ******"、"Token ******"、"sk-1234****5678"、
// "sk-••••" 及未解析的本地引用令牌 "tl_secret_ref_1"，避免将掩码误写入配置。
func TestRedactedSecretPlaceholderRejected(t *testing.T) {
	for _, bad := range []string{
		"***", "******", "sk-***", "sk-******", "sk-ant-******",
		"sk-1234****5678", "sk-****abcd", "sk-•••", "sk-••••",
		"[REDACTED]", "Bearer ******", "Basic ******", "Token ******",
		"tl_secret_ref_1", "TL_SECRET_REF_42",
	} {
		if !IsRedactedSecretPlaceholder(bad) {
			t.Fatalf("IsRedactedSecretPlaceholder(%q) = false, want true", bad)
		}
	}
	for _, good := range []string{
		"sk-1234567890abcdef", "sk-x", "sk-x1", "sk-real-key-with-*star",
		"AIzaSyD-1234567890abcdef1234567890", "gsk_1234567890abcdef1234567890", "xai-1234567890abcdef1234567890",
	} {
		if IsRedactedSecretPlaceholder(good) {
			t.Fatalf("IsRedactedSecretPlaceholder(%q) = true, want false", good)
		}
	}

	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	for _, bad := range []string{"***", "sk-***", "sk-******", "sk-1234****5678", "tl_secret_ref_1"} {
		if _, apiErr := env.Svc.KeyAdd("prov-test", KeyAddRequest{Key: bad}); apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("KeyAdd(%q) = %v, want VALIDATION_ERROR", bad, apiErr)
		}
		badCopy := bad
		if _, apiErr := env.Svc.KeyUpdate("prov-test", "key-a", KeyUpdateRequest{Key: &badCopy}); apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("KeyUpdate(%q) = %v, want VALIDATION_ERROR", bad, apiErr)
		}
		if _, apiErr := env.Svc.ProviderValidate(context.Background(), ProviderValidateRequest{
			BaseURL: "https://example.com/v1",
			APIKey:  bad,
		}); apiErr == nil || apiErr.Code != ErrCodeValidation {
			t.Fatalf("ProviderValidate(%q) = %v, want VALIDATION_ERROR", bad, apiErr)
		}
	}
}
