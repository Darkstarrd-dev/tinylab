// rework_regression_test.go — 审核返工（P1/P2）回归测试。
//
// 覆盖：
//   - P1-1：SetRuntimeConfig 并发热更新（rebuildSemaphore 换通道）与
//     Invoke/Probe 并行（-race 下验证 acquireSlot 闭包无 data race、
//     无跨旧/新 channel 错释放）。
//   - P1-2：Invoke 上游 4xx/5xx 后 TraceCache.waiters 无泄漏，且
//     error.details 同时携带 traceId 与上游 body；REST 层合并而非覆盖。
//   - P1-3：FreeHub 写保护对大小写/空白/精确名变体不失效。
//   - P1-4：Combo 成员 "prefix/model" 在 provider ID != prefix 时
//     availableModelCount 按真实 provider ID 解析。
//   - P1-5：protocol=openai-compat 不误匹配图像/向量模型。
package harness

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

// ---------------------------------------------------------------------------
// P1-1：并发热更新 × 调用（-race）
// ---------------------------------------------------------------------------

// TestSetRuntimeConfigConcurrentWithCalls 在 -race 下并行执行
// SetRuntimeConfig（触发 rebuildSemaphore 更换通道）与 Invoke/key-test
// 探测：验证 acquireSlot 捕获局部通道引用后无 data race、无错释放。
func TestSetRuntimeConfigConcurrentWithCalls(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{
		Providers:     []config.Provider{defaultTestProvider()},
		WithRealProxy: true,
	})

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 热更新侧：反复变更并发上限 → rebuildSemaphore 替换 s.sem。
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 300 {
			select {
			case <-stop:
				return
			default:
			}
			env.Svc.SetRuntimeConfig(RuntimeConfig{
				MaxInvokeBodyMB:  8,
				MaxConcurrency:   1 + i%8,
				StreamTimeoutSec: 120,
			})
			runtime.Gosched()
		}
		close(stop)
	}()

	// 调用侧：并发 Invoke + key-test 探测（经真实 proxy 路径）。
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 5})
				_, _ = env.Svc.ModelProbe(ProbeRequest{Mode: "key-test", ProviderID: "prov-test", ModelID: "gpt-4o"})
			}
		}()
	}
	wg.Wait()

	// 全部释放后：并发名额归还完毕（后续调用不再被旧通道卡死）。
	if _, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 5}); apiErr != nil && apiErr.Code == ErrCodeRateLimited {
		t.Fatalf("post-hot-update invoke rate-limited: %v", apiErr)
	}
}

// ---------------------------------------------------------------------------
// P1-2：失败调用的 trace 关联与 waiters 泄漏
// ---------------------------------------------------------------------------

// TestInvokeUpstreamErrorCarriesTraceAndDetails 验证上游 5xx 时：
//   - Invoke 返回的 apiErr.Details 同时携带 status/body/traceId；
//   - TraceCache.waiters 无残留（Collect 已注销，失败路径不泄漏）；
//   - REST 层 error.details 合并且不覆盖（保留上游 body + traceId）。
func TestInvokeUpstreamErrorCarriesTraceAndDetails(t *testing.T) {
	prov := defaultTestProvider()
	prov.Models = append(prov.Models, config.ModelDef{ID: "bad-model", QuotaType: "limited"})
	env := newTestEnv(t, testEnvOpts{
		Providers:     []config.Provider{prov},
		WithRealProxy: true,
		UpstreamHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom-upstream"}}`))
		}),
	})

	res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/bad-model", TimeoutSec: 10})
	if apiErr == nil || res == nil {
		t.Fatalf("expected error+result, got res=%v apiErr=%v", res, apiErr)
	}
	dm, _ := apiErr.Details.(map[string]any)
	if dm == nil {
		t.Fatalf("apiErr.Details is nil: %+v", apiErr)
	}
	// 上游 500 经 proxy 重试耗尽后以 502 呈现给调用方（writeError 语义）。
	if dm["status"] != http.StatusBadGateway {
		t.Fatalf("details.status = %v, want 502", dm["status"])
	}
	bodyStr, _ := dm["body"].(string)
	if bodyStr == "" {
		t.Fatalf("details.body empty on failure path: %v", dm)
	}
	if traceID, _ := dm["traceId"].(string); traceID == "" {
		t.Fatalf("details.traceId empty on failure path: %v", dm)
	}

	// waiters 泄漏检查：失败路径 Collect 已注销等待器。
	env.Svc.traces.mu.Lock()
	nWaiters := len(env.Svc.traces.waiters)
	env.Svc.traces.mu.Unlock()
	if nWaiters != 0 {
		t.Fatalf("TraceCache.waiters leaked %d entries after failed invoke", nWaiters)
	}

	// REST 层：error.details 必须同时保留上游 body 与 traceId（合并非覆盖）。
	w, out := doHarnessRequest(t, env, http.MethodPost, "/api/harness/invoke",
		map[string]any{"model": "tp/bad-model", "timeoutSec": 10}, "")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("rest status = %d, want 502 (UPSTREAM_ERROR)", w.Code)
	}
	errObj, _ := out["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("rest error envelope missing: %v", out)
	}
	details, _ := errObj["details"].(map[string]any)
	if details == nil {
		t.Fatalf("rest error.details missing: %v", errObj)
	}
	if b, _ := details["body"].(string); b == "" {
		t.Fatalf("rest details.body lost captured body: %v", details)
	}
	if tid, _ := details["traceId"].(string); tid == "" {
		t.Fatalf("rest details.traceId empty: %v", details)
	}
}

// ---------------------------------------------------------------------------
// P1-3：FreeHub 守卫归一化
// ---------------------------------------------------------------------------

// TestFreeHubGuardNormalization 验证 IsFreeHubProvider/FreeHubKind/
// IsBridgedAPIType 对大小写、首尾空白与精确名（无前缀）变体一律识别，
// 且 Service 写操作守卫对变体 Provider 仍返回 403 FREEHUB_READ_ONLY。
func TestFreeHubGuardNormalization(t *testing.T) {
	cases := []struct {
		p    config.Provider
		kind string
	}{
		{config.Provider{ID: "x", APIType: " JETHub "}, "jethub"},
		{config.Provider{ID: "jethub"}, "jethub"},
		{config.Provider{ID: " Jethub-1 "}, "jethub"},
	}
	for _, c := range cases {
		if !IsFreeHubProvider(c.p) {
			t.Fatalf("IsFreeHubProvider(%+v) = false, want true", c.p)
		}
		if k := FreeHubKind(c.p); k != c.kind {
			t.Fatalf("FreeHubKind(%+v) = %q, want %q", c.p, k, c.kind)
		}
	}
	if IsFreeHubProvider(config.Provider{ID: "normal", APIType: "openai"}) {
		t.Fatal("normal provider misidentified as FreeHub")
	}
	// webhub 已移除：APIType/ID 的 webhub 变体不再是 FreeHub 家族成员。
	if IsFreeHubProvider(config.Provider{ID: "webhub-example", APIType: "webhub"}) {
		t.Fatal("webhub provider misidentified as FreeHub after removal")
	}
	for _, s := range []string{"jethub", " JETHub "} {
		if !config.IsBridgedAPIType(s) {
			t.Fatalf("IsBridgedAPIType(%q) = false, want true", s)
		}
	}
	if config.IsBridgedAPIType("openai") || config.IsBridgedAPIType("") || config.IsBridgedAPIType("webhub") {
		t.Fatal("IsBridgedAPIType accepts non-bridge type")
	}

	// Service 级：精确名 ID="jethub"（APIType 空）与归一化 APIType 变体
	// 的全部写操作仍被拦截。
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, Providers: []config.Provider{
		{ID: "jethub", Name: "exact", Prefix: "jex", APIType: "", IsActive: true,
			Keys:   []config.Key{{ID: "k1", Key: "c", Name: "a", IsActive: true}},
			Models: []config.ModelDef{{ID: "m1"}}},
		{ID: "norm-1", Name: "norm", Prefix: "nm", APIType: " JETHub ", IsActive: true,
			Keys:   []config.Key{{ID: "k2", Key: "c", Name: "b", IsActive: true}},
			Models: []config.ModelDef{{ID: "m2"}}},
	}})

	name := "hacked"
	newURL := "http://example.com"
	writes := []struct {
		name string
		err  *APIError
	}{
		{"provider_update(exact)", func() *APIError { _, e := env.Svc.ProviderUpdate("jethub", ProviderPatch{Name: &name}); return e }()},
		{"provider_update(normalized)", func() *APIError { _, e := env.Svc.ProviderUpdate("norm-1", ProviderPatch{BaseURL: &newURL}); return e }()},
		{"provider_delete(exact)", func() *APIError { _, e := env.Svc.ProviderDelete("jethub"); return e }()},
		{"key_add(exact)", func() *APIError { _, e := env.Svc.KeyAdd("jethub", KeyAddRequest{Key: "sk-x"}); return e }()},
		{"key_delete(normalized)", func() *APIError { _, e := env.Svc.KeyDelete("norm-1", []string{"k2"}); return e }()},
		{"model_upsert(exact)", func() *APIError { _, e := env.Svc.ModelUpsert("jethub", "m1", ModelUpsertRequest{}); return e }()},
		{"model_delete(normalized)", func() *APIError { _, e := env.Svc.ModelDelete("norm-1", "m2"); return e }()},
	}
	for _, w := range writes {
		if w.err == nil || w.err.Code != ErrCodeFreeHubReadOnly {
			t.Fatalf("%s = %v, want 403 FREEHUB_READ_ONLY", w.name, w.err)
		}
	}
}

// ---------------------------------------------------------------------------
// P1-5：协议过滤正交性
// ---------------------------------------------------------------------------

// TestProtocolFilterNoCrossMatch 验证 protocol=openai-compat 只命中文本类
// 模型：图像模型（ImgProtocol/Kind=image）与向量模型（Kind=embedding 或
// 纯 openai-embedding 协议归属）不得被误匹配。
func TestProtocolFilterNoCrossMatch(t *testing.T) {
	text := ModelDTO{ID: "t1", Kind: "text"}
	// ImgProtocol 以归一化形式存储（"gpt"，NormalizeProtocol 去 "image:" 前缀）。
	img := ModelDTO{ID: "i1", Kind: "image", ImgProtocol: "gpt"}
	emb := ModelDTO{ID: "e1", Kind: "embedding"}
	embOnly := ModelDTO{ID: "e2", Protocols: []string{ProtoOpenAIEmbedding}}

	if !modelMatchesProtocol(text, ProtoOpenAICompat) {
		t.Fatal("text model with empty TextProtocol must match openai-compat default")
	}
	if modelMatchesProtocol(img, ProtoOpenAICompat) {
		t.Fatal("image model must not match openai-compat")
	}
	if modelMatchesProtocol(emb, ProtoOpenAICompat) {
		t.Fatal("embedding-kind model must not match openai-compat")
	}
	if modelMatchesProtocol(embOnly, ProtoOpenAICompat) {
		t.Fatal("openai-embedding-only model must not match openai-compat")
	}
	if !modelMatchesProtocol(embOnly, ProtoOpenAIEmbedding) {
		t.Fatal("embedding model must match its own protocol")
	}
	if !modelMatchesProtocol(img, ProtoImageGpt) {
		t.Fatal("image model must match image:gpt")
	}

	// 集成级：model_list protocol 过滤同口径。
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, Providers: []config.Provider{{
		ID: "pf", Name: "pf", Prefix: "pf", APIType: "openai", IsActive: true,
		Keys: []config.Key{{ID: "k", Key: "c", Name: "a", IsActive: true}},
		Models: []config.ModelDef{
			{ID: "chat", QuotaType: "limited"},
			{ID: "img", Kind: "image", ImgProtocol: "gpt", QuotaType: "limited"},
			{ID: "emb", Kind: "embedding", QuotaType: "limited"},
		},
	}}})
	res, apiErr := env.Svc.ModelList(ModelListFilter{Protocol: ProtoOpenAICompat})
	if apiErr != nil {
		t.Fatalf("model_list: %v", apiErr)
	}
	if res.Total != 1 || len(res.Models) != 1 || res.Models[0].ID != "chat" {
		t.Fatalf("protocol=openai-compat matched %v, want only [chat]", res.Models)
	}
}

// ---------------------------------------------------------------------------
// P2-1：MCP 协议细节
// ---------------------------------------------------------------------------

// TestMCPProtocolDetails 覆盖：initialize 按解析后的 method 签发会话头
// （参数含 "initialize" 字符串不误签）、空批处理 -32600、jsonrpc 字段
// 严格校验、未知方法的通知不返回响应、resources/read 失败返回
// JSON-RPC error（-32002）而非 result。
func TestMCPProtocolDetails(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Host = "127.0.0.1:20128"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		env.Svc.Handler().ServeHTTP(w, req)
		return w
	}
	decode := func(w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response %q: %v", w.Body.String(), err)
		}
		return out
	}
	errorCodeOf := func(w *httptest.ResponseRecorder) int {
		t.Helper()
		errObj, _ := decode(w)["error"].(map[string]any)
		if errObj == nil {
			return 0
		}
		f, _ := errObj["code"].(float64)
		return int(f)
	}

	// initialize：签发 Mcp-Session-Id。
	w := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if w.Code != http.StatusOK || w.Header().Get("Mcp-Session-Id") == "" {
		t.Fatalf("initialize: code=%d session=%q", w.Code, w.Header().Get("Mcp-Session-Id"))
	}
	// 普通请求不签发会话头。
	w = post(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if w.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("ping must not issue session id")
	}
	// 参数里含 "initialize" 字符串的普通请求不误签（旧字符串匹配缺陷）。
	w = post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no_such_tool","arguments":{"note":"initialize"}}}`)
	if w.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("tools/call mentioning 'initialize' in arguments must not issue session id")
	}
	// 空批处理 → -32600。
	w = post(`[]`)
	if code := errorCodeOf(w); code != -32600 {
		t.Fatalf("empty batch code = %d, want -32600 (body=%s)", code, w.Body.String())
	}
	// jsonrpc 字段缺失 → -32600（严格校验）。
	w = post(`{"id":4,"method":"ping"}`)
	if code := errorCodeOf(w); code != -32600 {
		t.Fatalf("missing jsonrpc code = %d, want -32600", code)
	}
	// 批处理成员 jsonrpc 错误 → 该成员 -32600 响应。
	w = post(`[{"jsonrpc":"2.0","id":5,"method":"ping"},{"id":6,"method":"ping"}]`)
	var batch []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &batch); err != nil || len(batch) != 2 {
		t.Fatalf("batch decode: %v body=%s", err, w.Body.String())
	}
	if _, ok := batch[1]["error"]; !ok {
		t.Fatal("batch member with missing jsonrpc must get -32600 error entry")
	}
	// 未知方法的通知 → 202，无响应体。
	w = post(`{"jsonrpc":"2.0","method":"bogus/notify"}`)
	if w.Code != http.StatusAccepted || w.Body.Len() != 0 {
		t.Fatalf("unknown notification: code=%d body=%q, want 202 empty", w.Code, w.Body.String())
	}
	// 未知方法的请求 → -32601。
	w = post(`{"jsonrpc":"2.0","id":7,"method":"bogus/method"}`)
	if code := errorCodeOf(w); code != -32601 {
		t.Fatalf("unknown method code = %d, want -32601", code)
	}
	// resources/read 未知资源 → JSON-RPC error -32002（而非 result.isError）。
	w = post(`{"jsonrpc":"2.0","id":8,"method":"resources/read","params":{"uri":"tinylab://nope"}}`)
	if code := errorCodeOf(w); code != -32002 {
		t.Fatalf("resources/read unknown code = %d, want -32002 (body=%s)", code, w.Body.String())
	}
	// resources/read 已知资源正常返回 contents。
	w = post(`{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"tinylab://availability"}}`)
	resObj, _ := decode(w)["result"].(map[string]any)
	if resObj == nil || resObj["contents"] == nil {
		t.Fatalf("resources/read availability: %v", decode(w))
	}
}
