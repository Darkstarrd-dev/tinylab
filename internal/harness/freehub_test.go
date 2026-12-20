// freehub_test.go — JetHub/WebHub 全部写操作 403 FREEHUB_READ_ONLY、
// 可用状态与模型展示、WebHub 未就绪 503 FREEHUB_NOT_READY 不弹窗、
// 就绪走真实 proxy 路径与 Trace（验收套件 2）。
package harness

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

// freeHubProviders 是 JetHub + WebHub 各一个的测试 provider 集。
func freeHubProviders() []config.Provider {
	return []config.Provider{
		{
			ID: "jethub-cline", Name: "Cline (Jet Hub)", Prefix: "jh",
			BaseURL: "", APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "acct-1", Key: "cred-blob", Name: "account-1", IsActive: true}},
			Models: []config.ModelDef{{ID: "cline-free/auto"}},
		},
		{
			ID: "webhub-example-com", Name: "example.com (Web Hub)", Prefix: "wh",
			BaseURL: "", // webhub 无端点：桥接拦截
			APIType: "webhub", IsActive: true,
			Keys:   []config.Key{{ID: "synthetic", Key: "synthetic", Name: "browser session", IsActive: true}},
			Models: []config.ModelDef{{ID: "site-model"}},
		},
	}
}

// TestFreeHubAllWritesRejected 验证 FreeHub provider 的一切写操作被
// 403 FREEHUB_READ_ONLY 拦截（provider 更新/删除、key 增删改、模型
// 增删、以及创建 FreeHub 类型的 provider）。
func TestFreeHubAllWritesRejected(t *testing.T) {
	fh := newFakeFreeHub()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	cases := []struct {
		name string
		call func() *APIError
	}{
		{"provider_update(jethub)", func() *APIError {
			_, e := env.Svc.ProviderUpdate("jethub-cline", ProviderPatch{Name: new("hacked")})
			return e
		}},
		{"provider_update(webhub)", func() *APIError {
			_, e := env.Svc.ProviderUpdate("webhub-example-com", ProviderPatch{Name: new("hacked")})
			return e
		}},
		{"provider_delete(jethub)", func() *APIError {
			_, e := env.Svc.ProviderDelete("jethub-cline")
			return e
		}},
		{"provider_delete(webhub)", func() *APIError {
			_, e := env.Svc.ProviderDelete("webhub-example-com")
			return e
		}},
		{"key_add(jethub)", func() *APIError {
			_, e := env.Svc.KeyAdd("jethub-cline", KeyAddRequest{Key: "sk-x"})
			return e
		}},
		{"key_delete(jethub)", func() *APIError {
			_, e := env.Svc.KeyDelete("jethub-cline", []string{"acct-1"})
			return e
		}},
		{"key_update(webhub)", func() *APIError {
			_, e := env.Svc.KeyUpdate("webhub-example-com", "synthetic", KeyUpdateRequest{IsActive: new(false)})
			return e
		}},
		{"model_upsert(jethub)", func() *APIError {
			_, e := env.Svc.ModelUpsert("jethub-cline", "new-model", ModelUpsertRequest{})
			return e
		}},
		{"model_delete(webhub)", func() *APIError {
			_, e := env.Svc.ModelDelete("webhub-example-com", "site-model")
			return e
		}},
		{"provider_create(apiType=jethub)", func() *APIError {
			_, e := env.Svc.ProviderCreate(config.Provider{Prefix: "jh2", BaseURL: "https://x", APIType: "jethub"})
			return e
		}},
		{"provider_create(apiType=webhub)", func() *APIError {
			_, e := env.Svc.ProviderCreate(config.Provider{Prefix: "wh2", BaseURL: "https://x", APIType: "webhub"})
			return e
		}},
		{"provider_create(id=jethub-*)", func() *APIError {
			_, e := env.Svc.ProviderCreate(config.Provider{ID: "jethub-sneaky", Prefix: "js", BaseURL: "https://x"})
			return e
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if e := tc.call(); e == nil || e.Code != ErrCodeFreeHubReadOnly {
				t.Fatalf("write op = %v, want FREEHUB_READ_ONLY", e)
			}
		})
	}
	// 写操作被拦截后注册表未被篡改。
	if p, ok := env.Reg.GetProvider("jethub-cline"); !ok || p.Name != "Cline (Jet Hub)" {
		t.Fatal("jethub provider was mutated despite 403")
	}
}

// TestFreeHubR13ProvidersReadOnly 验证 R13 新增渠道（deveco / qurwork）在
// Harness 端口同样严格只读：写操作一律 403 FREEHUB_READ_ONLY。守卫按
// APIType=="jethub" 判定，这里用真实前缀形态（jethub-deveco / jethub-qurwork）
// 端到端验证「新渠道接入不放宽只读守卫」的任务红线。
func TestFreeHubR13ProvidersReadOnly(t *testing.T) {
	providers := []config.Provider{
		{
			ID: "jethub-deveco", Name: "DevEco Code (Jet Hub)", Prefix: "dv",
			BaseURL: "", APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "acct-1", Key: "cred-blob", Name: "account-1", IsActive: true}},
			Models: []config.ModelDef{{ID: "DeepSeek-V4.1-Flash-1017"}},
		},
		{
			ID: "jethub-qurwork", Name: "QuWork (Jet Hub)", Prefix: "qw",
			BaseURL: "", APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "acct-1", Key: "cred-blob", Name: "account-1", IsActive: true}},
			Models: []config.ModelDef{{ID: "deepseek-flash"}},
		},
	}
	fh := newFakeFreeHub()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: providers})

	cases := []struct {
		name string
		call func() *APIError
	}{
		{"provider_update(jethub-deveco)", func() *APIError {
			_, e := env.Svc.ProviderUpdate("jethub-deveco", ProviderPatch{Name: new("hacked")})
			return e
		}},
		{"provider_delete(jethub-qurwork)", func() *APIError {
			_, e := env.Svc.ProviderDelete("jethub-qurwork")
			return e
		}},
		{"key_add(jethub-deveco)", func() *APIError {
			_, e := env.Svc.KeyAdd("jethub-deveco", KeyAddRequest{Key: "sk-x"})
			return e
		}},
		{"key_delete(jethub-qurwork)", func() *APIError {
			_, e := env.Svc.KeyDelete("jethub-qurwork", []string{"acct-1"})
			return e
		}},
		{"model_upsert(jethub-deveco)", func() *APIError {
			_, e := env.Svc.ModelUpsert("jethub-deveco", "new-model", ModelUpsertRequest{})
			return e
		}},
		{"model_delete(jethub-qurwork)", func() *APIError {
			_, e := env.Svc.ModelDelete("jethub-qurwork", "deepseek-flash")
			return e
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if e := tc.call(); e == nil || e.Code != ErrCodeFreeHubReadOnly {
				t.Fatalf("write op = %v, want FREEHUB_READ_ONLY", e)
			}
		})
	}
}

// TestFreeHubReadOnlyViews 验证状态与可用模型展示（只读开放）：
// availability 含 FreeHub 就绪标记，freehub_list 列出模型且不含凭据。
func TestFreeHubReadOnlyViews(t *testing.T) {
	fh := newFakeFreeHub()
	fh.SetJethubReady("jethub-cline", true)
	fh.SetWebhubReady("webhub-example-com", false)
	fh.SetSnapshot([]FreeHubInfo{{
		ProviderID: "webhub-example-com", Kind: "webhub", Name: "example.com (Web Hub)",
		Prefix: "wh", Models: []string{"site-model"},
	}})
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	ov, apiErr := env.Svc.AvailabilityOverview()
	if apiErr != nil {
		t.Fatalf("availability: %v", apiErr)
	}
	byID := map[string]ProviderAvailability{}
	for _, p := range ov.Providers {
		byID[p.ID] = p
	}
	jh := byID["jethub-cline"]
	if !jh.FreeHub || jh.FreeHubKind != "jethub" || jh.FreeHubReady == nil || !*jh.FreeHubReady {
		t.Fatalf("jethub availability wrong: %+v", jh)
	}
	wh := byID["webhub-example-com"]
	if !wh.FreeHub || wh.FreeHubKind != "webhub" || wh.FreeHubReady == nil || *wh.FreeHubReady {
		t.Fatalf("webhub availability wrong: %+v", wh)
	}

	fl, apiErr := env.Svc.FreeHubList()
	if apiErr != nil {
		t.Fatalf("freehub_list: %v", apiErr)
	}
	if len(fl.Providers) != 2 {
		t.Fatalf("expected 2 freehub providers, got %d", len(fl.Providers))
	}
	raw, _ := json.Marshal(fl)
	if strings.Contains(string(raw), "cred-blob") {
		t.Fatal("freehub_list leaked jethub credential material")
	}
	for _, p := range fl.Providers {
		if p.ProviderID == "jethub-cline" && len(p.Models) == 0 {
			t.Fatal("jethub models not listed")
		}
	}
}

// TestWebHubNotReady503NoBrowserLaunch 验证 WebHub 未就绪时调用/探测
// 返回 503 FREEHUB_NOT_READY，且全程只走只读查询（绝不启动浏览器）。
func TestWebHubNotReady503NoBrowserLaunch(t *testing.T) {
	fh := newFakeFreeHub() // webhub 默认未就绪
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	// invoke → 503。
	_, apiErr := env.Svc.Invoke(&InvokeRequest{ProviderID: "webhub-example-com", ModelID: "site-model"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("webhub invoke (not ready) = %v, want FREEHUB_NOT_READY", apiErr)
	}
	// probe → 503。
	_, apiErr = env.Svc.ModelProbe(ProbeRequest{Mode: "key-test", ProviderID: "webhub-example-com", ModelID: "site-model"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("webhub probe (not ready) = %v, want FREEHUB_NOT_READY", apiErr)
	}
	// 绝不启动浏览器：fake 的浏览器启动计数恒 0，且只发生只读就绪查询。
	if env.FH.BrowserLaunches() != 0 {
		t.Fatal("browser was launched for a not-ready webhub provider")
	}
	if env.FH.WebhubQueries() == 0 {
		t.Fatal("readiness was never queried (fail-open path?)")
	}
	// proxy 表面从未被调用（503 在转发之前）。
	if len(env.Fake.Calls()) != 0 {
		t.Fatalf("proxy invoked despite 503: %+v", env.Fake.Calls())
	}
}

// TestWebHubReadyGoesThroughProxyAndTrace 验证 WebHub 就绪后调用走真实
// proxy 表面（替身记录调用），且 trace 经 callID 关联可查。
func TestWebHubReadyGoesThroughProxyAndTrace(t *testing.T) {
	fh := newFakeFreeHub()
	fh.SetWebhubReady("webhub-example-com", true)
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "webhub-example-com", ModelID: "site-model",
		Prompt: "hello", IncludeTrace: true,
	})
	if apiErr != nil {
		t.Fatalf("webhub invoke (ready): %v", apiErr)
	}
	// 真实 proxy 表面被调用（chat 路径，模型 = prefix/model）。
	calls := env.Fake.Calls()
	if len(calls) != 1 || calls[0].Kind != "chat" {
		t.Fatalf("expected 1 chat call through proxy surface, got %+v", calls)
	}
	if calls[0].Model != "wh/site-model" {
		t.Fatalf("call model = %q, want wh/site-model", calls[0].Model)
	}
	if calls[0].CallID == "" {
		t.Fatal("call missing trace callID header")
	}
	// trace 关联：includeTrace 返回记录，trace_get 命中内存缓存。
	if len(res.Traces) == 0 {
		t.Fatal("includeTrace returned no records")
	}
	rec, ok := env.Svc.Traces().Get(res.TraceID)
	if !ok {
		t.Fatalf("trace %s not in cache", res.TraceID)
	}
	if rec.Model != "wh/site-model" {
		t.Fatalf("trace model = %q", rec.Model)
	}
}

// TestJethubNotReady503 验证 JetHub 无账号时调用返回 503（就绪后放行）。
func TestJethubNotReady503(t *testing.T) {
	fh := newFakeFreeHub() // jethub 默认未就绪
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	_, apiErr := env.Svc.Invoke(&InvokeRequest{ProviderID: "jethub-cline", ModelID: "cline-free/auto"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("jethub invoke (no accounts) = %v, want FREEHUB_NOT_READY", apiErr)
	}
	fh.SetJethubReady("jethub-cline", true)
	res, apiErr := env.Svc.Invoke(&InvokeRequest{ProviderID: "jethub-cline", ModelID: "cline-free/auto"})
	if apiErr != nil {
		t.Fatalf("jethub invoke (ready): %v", apiErr)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d", res.Status)
	}
}

// TestFreeHubNotWired503 验证 FreeHub 视图未接线时（manager 构造失败），
// FreeHub provider 的调用降级为 503 而不是 panic 或放行。
func TestFreeHubNotWired503(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, Providers: freeHubProviders()}) // 无 FreeHub 视图
	_, apiErr := env.Svc.Invoke(&InvokeRequest{ProviderID: "jethub-cline", ModelID: "cline-free/auto"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("invoke without freehub wiring = %v, want FREEHUB_NOT_READY", apiErr)
	}
	// 只读视图仍可用（展示为空就绪状态）。
	fl, apiErr := env.Svc.FreeHubList()
	if apiErr != nil {
		t.Fatalf("freehub_list without wiring: %v", apiErr)
	}
	for _, p := range fl.Providers {
		if p.Ready {
			t.Fatalf("provider %s reported ready without wiring", p.ProviderID)
		}
	}
}
