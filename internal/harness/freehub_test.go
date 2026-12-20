// freehub_test.go — JetHub 全部写操作 403 FREEHUB_READ_ONLY、可用状态与
// 模型展示、未就绪 503 FREEHUB_NOT_READY、就绪走真实 proxy 路径与 Trace
// （验收套件 2；WebHub 移除后为 jethub-only）。
package harness

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

// freeHubProviders 是 JetHub 的测试 provider 集。
func freeHubProviders() []config.Provider {
	return []config.Provider{
		{
			ID: "jethub-cline", Name: "Cline (Jet Hub)", Prefix: "jh",
			BaseURL: "", APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "acct-1", Key: "cred-blob", Name: "account-1", IsActive: true}},
			Models: []config.ModelDef{{ID: "cline-free/auto"}},
		},
	}
}

// TestFreeHubAllWritesRejected 验证 FreeHub provider 的一切写操作被
// 403 FREEHUB_READ_ONLY 拦截（provider 更新/删除、key 增删改、模型
// 增删、以及创建 FreeHub 类型的 provider）。只读红线原样保留。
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
		{"provider_delete(jethub)", func() *APIError {
			_, e := env.Svc.ProviderDelete("jethub-cline")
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
		{"model_upsert(jethub)", func() *APIError {
			_, e := env.Svc.ModelUpsert("jethub-cline", "new-model", ModelUpsertRequest{})
			return e
		}},
		{"model_delete(jethub)", func() *APIError {
			_, e := env.Svc.ModelDelete("jethub-cline", "cline-free/auto")
			return e
		}},
		{"provider_create(apiType=jethub)", func() *APIError {
			_, e := env.Svc.ProviderCreate(config.Provider{Prefix: "jh2", BaseURL: "https://x", APIType: "jethub"})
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

	fl, apiErr := env.Svc.FreeHubList()
	if apiErr != nil {
		t.Fatalf("freehub_list: %v", apiErr)
	}
	if len(fl.Providers) != 1 {
		t.Fatalf("expected 1 freehub provider, got %d", len(fl.Providers))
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

// TestJethubNotReady503 验证 JetHub 无账号时调用返回 503；就绪后调用走
// 真实 proxy 表面（替身记录调用，chat 路径，模型 = prefix/model），且
// trace 经 callID 关联可查。
func TestJethubNotReady503(t *testing.T) {
	fh := newFakeFreeHub() // jethub 默认未就绪
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	_, apiErr := env.Svc.Invoke(&InvokeRequest{ProviderID: "jethub-cline", ModelID: "cline-free/auto"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("jethub invoke (no accounts) = %v, want FREEHUB_NOT_READY", apiErr)
	}
	// 503 在转发之前：proxy 表面从未被调用。
	if len(env.Fake.Calls()) != 0 {
		t.Fatalf("proxy invoked despite 503: %+v", env.Fake.Calls())
	}

	fh.SetJethubReady("jethub-cline", true)
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "jethub-cline", ModelID: "cline-free/auto",
		Prompt: "hello", IncludeTrace: true,
	})
	if apiErr != nil {
		t.Fatalf("jethub invoke (ready): %v", apiErr)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d", res.Status)
	}
	// 真实 proxy 表面被调用（chat 路径，模型 = prefix/model）。
	calls := env.Fake.Calls()
	if len(calls) != 1 || calls[0].Kind != "chat" {
		t.Fatalf("expected 1 chat call through proxy surface, got %+v", calls)
	}
	if calls[0].Model != "jh/cline-free/auto" {
		t.Fatalf("call model = %q, want jh/cline-free/auto", calls[0].Model)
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
	if rec.Model != "jh/cline-free/auto" {
		t.Fatalf("trace model = %q", rec.Model)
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

// TestFreeHubDisabledProviderNotEnumerated — feat/freehub-adjust E：禁用的
// jethub provider 对全部枚举路径（model_list / availability_overview /
// freehub_list）不可见——即便它因 SyncKeys 异步 hook 的毫秒级窗口还短暂
// 残留在注册表里（防御复核以 manager 真相为准）。
func TestFreeHubDisabledProviderNotEnumerated(t *testing.T) {
	fh := newFakeFreeHub()
	fh.SetJethubEnabled("jethub-cline", false)
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	ml, apiErr := env.Svc.ModelList(ModelListFilter{ManagementMode: "freehub"})
	if apiErr != nil {
		t.Fatalf("ModelList: %v", apiErr)
	}
	if ml.Total != 0 {
		t.Fatalf("model_list must not enumerate a disabled provider, got %d models", ml.Total)
	}

	av, apiErr := env.Svc.AvailabilityOverview()
	if apiErr != nil {
		t.Fatalf("AvailabilityOverview: %v", apiErr)
	}
	for _, pa := range av.Providers {
		if pa.ID == "jethub-cline" {
			t.Fatal("availability_overview must not list a disabled provider")
		}
	}

	fl, apiErr := env.Svc.FreeHubList()
	if apiErr != nil {
		t.Fatalf("FreeHubList: %v", apiErr)
	}
	for _, info := range fl.Providers {
		if info.ProviderID == "jethub-cline" {
			t.Fatal("freehub_list must not list a disabled provider")
		}
	}
}

// TestFreeHubEnabledProviderEnumerated 反向守卫：开启态（fake 默认）下同一
// fixture 必须照常枚举——防止「复核启用态」把正常 provider 一并吞掉。
func TestFreeHubEnabledProviderEnumerated(t *testing.T) {
	fh := newFakeFreeHub()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: freeHubProviders()})

	ml, apiErr := env.Svc.ModelList(ModelListFilter{ManagementMode: "freehub"})
	if apiErr != nil {
		t.Fatalf("ModelList: %v", apiErr)
	}
	if ml.Total != 1 {
		t.Fatalf("enabled provider must enumerate its models, got %d", ml.Total)
	}
	fl, apiErr := env.Svc.FreeHubList()
	if apiErr != nil {
		t.Fatalf("FreeHubList: %v", apiErr)
	}
	if len(fl.Providers) != 1 || fl.Providers[0].ProviderID != "jethub-cline" {
		t.Fatalf("freehub_list = %+v", fl.Providers)
	}
}
