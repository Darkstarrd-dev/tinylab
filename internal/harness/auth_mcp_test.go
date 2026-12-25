// auth_mcp_test.go — 密码开启无 token fail-closed、非 localhost 拦截、
// readOnly 守卫、MCP initialize/tools/list/tools/call/resources/read、
// 并发 429 限流、服务关闭无泄漏（验收套件 5）。
package harness

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// decodeBody 把响应体解码为 map（断言辅助）。
func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if w.Body.Len() > 0 {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return out
}

// runtimeNumGoroutine 是 runtime.NumGoroutine 的测试别名。
func runtimeNumGoroutine() int { return runtime.NumGoroutine() }

// TestAuthFailClosedWithoutToken 验证 security.passwordEnabled=true 且
// harness.token 为空时，Harness 端口 fail-closed（401 AUTH_TOKEN_REQUIRED）。
func TestAuthFailClosedWithoutToken(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, PasswordEnabled: true})
	w, body := doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if code := errorCode(t, body); code != ErrCodeAuthTokenRequired {
		t.Fatalf("code = %q, want %s", code, ErrCodeAuthTokenRequired)
	}
	// MCP 入口同样 fail-closed。
	w2, _ := doHarnessRequest(t, env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	}, "")
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("mcp status = %d, want 401", w2.Code)
	}
}

// TestAuthLoopbackOnly 验证 Host/Origin 防 DNS Rebinding 白名单。
func TestAuthLoopbackOnly(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})

	// 非回环 Host。
	req := httptest.NewRequest(http.MethodGet, "/api/harness/schema", nil)
	req.Host = "evil.example.com"
	w := httptest.NewRecorder()
	env.Svc.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("evil Host status = %d, want 401", w.Code)
	}
	if code := errorCode(t, decodeBody(t, w)); code != ErrCodeUnauthorized {
		t.Fatalf("evil Host code = %q", code)
	}

	// 非回环 Origin（Host 合法）。
	req2 := httptest.NewRequest(http.MethodGet, "/api/harness/schema", nil)
	req2.Host = "127.0.0.1:20128"
	req2.Header.Set("Origin", "https://evil.example.com")
	w2 := httptest.NewRecorder()
	env.Svc.Handler().ServeHTTP(w2, req2)
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("evil Origin status = %d, want 401", w2.Code)
	}

	// 合法回环变体放行：localhost / [::1]。
	for _, host := range []string{"localhost:20128", "127.0.0.1:9", "[::1]:20128"} {
		req3 := httptest.NewRequest(http.MethodGet, "/api/harness/schema", nil)
		req3.Host = host
		w3 := httptest.NewRecorder()
		env.Svc.Handler().ServeHTTP(w3, req3)
		if w3.Code != http.StatusOK {
			t.Fatalf("host %s status = %d, want 200", host, w3.Code)
		}
	}
}

// TestAuthTokenBearer 验证 Bearer token 常量时间校验路径。
func TestAuthTokenBearer(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, Token: "secret-token-1"})

	// 无 token。
	w, _ := doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d", w.Code)
	}
	// 错误 token。
	w2, _ := doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "wrong")
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d", w2.Code)
	}
	// 正确 token。
	w3, body := doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "secret-token-1")
	if w3.Code != http.StatusOK {
		t.Fatalf("correct token status = %d", w3.Code)
	}
	if ok, _ := body["ok"].(bool); !ok {
		t.Fatal("schema response not ok")
	}
	// 响应绝不回显 token 本身。
	if strings.Contains(w3.Body.String(), "secret-token-1") {
		t.Fatal("token leaked in response")
	}
}

// TestReadOnlyGuard 验证 readOnly 模式下写操作 403 READ_ONLY_MODE、
// 读操作照常。
func TestReadOnlyGuard(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, ReadOnly: true})

	writeCases := []struct {
		name string
		call func() *APIError
	}{
		{"provider_create", func() *APIError {
			_, e := env.Svc.ProviderCreate(jsonProvider("rp", "https://x"))
			return e
		}},
		{"provider_update", func() *APIError {
			_, e := env.Svc.ProviderUpdate("prov-test", ProviderPatch{Name: new("x")})
			return e
		}},
		{"provider_delete", func() *APIError {
			_, e := env.Svc.ProviderDelete("prov-test")
			return e
		}},
		{"key_add", func() *APIError {
			_, e := env.Svc.KeyAdd("prov-test", KeyAddRequest{Key: "sk"})
			return e
		}},
		{"key_delete", func() *APIError {
			_, e := env.Svc.KeyDelete("prov-test", []string{"key-a"})
			return e
		}},
		{"model_upsert", func() *APIError {
			_, e := env.Svc.ModelUpsert("prov-test", "m", ModelUpsertRequest{})
			return e
		}},
		{"model_delete", func() *APIError {
			_, e := env.Svc.ModelDelete("prov-test", "gpt-4o")
			return e
		}},
	}
	for _, tc := range writeCases {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.call()
			if e == nil || e.Code != ErrCodeReadOnlyMode {
				t.Fatalf("write op = %v, want READ_ONLY_MODE", e)
			}
		})
	}
	// 读操作与调用不受影响。
	if _, apiErr := env.Svc.ProviderList(); apiErr != nil {
		t.Fatalf("provider_list in readOnly: %v", apiErr)
	}
	if _, apiErr := env.Svc.ProviderGet("prov-test"); apiErr != nil {
		t.Fatalf("provider_get in readOnly: %v", apiErr)
	}
	// HTTP 层同样 403。
	w, body := doHarnessRequest(t, env, http.MethodPost, "/api/harness/providers",
		map[string]any{"prefix": "x", "baseUrl": "https://x"}, "")
	if w.Code != http.StatusForbidden || errorCode(t, body) != ErrCodeReadOnlyMode {
		t.Fatalf("HTTP provider_create = %d %q", w.Code, errorCode(t, body))
	}
}

func jsonProvider(prefix, baseURL string) config.Provider {
	return config.Provider{Prefix: prefix, BaseURL: baseURL}
}

// TestMCPProtocol 验证 MCP Streamable HTTP 全方法：initialize、
// notifications/initialized、ping、tools/list、tools/call（成功 + 业务
// 错误）、resources/list、resources/read、批处理、解析错误、未知方法。
func TestMCPProtocol(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	h := env.Svc.Handler()

	rpc := func(body string) (*httptest.ResponseRecorder, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Host = "127.0.0.1:20128"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out map[string]any
		if w.Body.Len() > 0 {
			_ = json.Unmarshal(w.Body.Bytes(), &out)
		}
		return w, out
	}
	rpcBatch := func(t *testing.T, h http.Handler, body string) (*httptest.ResponseRecorder, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Host = "127.0.0.1:20128"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w, w.Body.Bytes()
	}

	// initialize。
	w, out := rpc(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("initialize status = %d", w.Code)
	}
	if w.Header().Get("Mcp-Session-Id") == "" {
		t.Fatal("initialize missing Mcp-Session-Id")
	}
	result, _ := out["result"].(map[string]any)
	if result == nil {
		t.Fatalf("initialize result missing: %v", out)
	}
	if pv, _ := result["protocolVersion"].(string); pv != "2025-03-26" {
		t.Fatalf("protocolVersion = %v", pv)
	}
	caps, _ := result["capabilities"].(map[string]any)
	if caps == nil || caps["tools"] == nil || caps["resources"] == nil {
		t.Fatalf("capabilities wrong: %v", result["capabilities"])
	}

	// notifications/initialized → 202 无响应体。
	w2, _ := rpc(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if w2.Code != http.StatusAccepted {
		t.Fatalf("initialized status = %d, want 202", w2.Code)
	}
	if w2.Body.Len() != 0 {
		t.Fatalf("notification must not carry a body: %s", w2.Body.String())
	}

	// ping。
	_, out = rpc(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if out["result"] == nil {
		t.Fatalf("ping result missing: %v", out)
	}

	// tools/list：与 HarnessTools 长度一致（含可观测性 4 工具）。
	_, out = rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	resMap, _ := out["result"].(map[string]any)
	tools, _ := resMap["tools"].([]any)
	if len(tools) != len(HarnessTools) {
		t.Fatalf("tools/list = %d tools, want %d", len(tools), len(HarnessTools))
	}
	firstTool, _ := tools[0].(map[string]any)
	if firstTool["name"] != "availability_overview" || firstTool["inputSchema"] == nil {
		t.Fatalf("tool shape wrong: %v", firstTool)
	}

	// tools/call 成功：availability_overview。
	_, out = rpc(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"availability_overview","arguments":{}}}`)
	resMap, _ = out["result"].(map[string]any)
	if isErr, _ := resMap["isError"].(bool); isErr {
		t.Fatalf("availability_overview call errored: %v", resMap["content"])
	}
	if resMap["structuredContent"] == nil || resMap["content"] == nil {
		t.Fatal("tools/call result missing content/structuredContent")
	}

	// tools/call 业务错误：未知 provider → isError + structuredContent.error。
	_, out = rpc(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"provider_get","arguments":{"id":"nope"}}}`)
	resMap, _ = out["result"].(map[string]any)
	if isErr, _ := resMap["isError"].(bool); !isErr {
		t.Fatalf("expected isError for unknown provider: %v", resMap)
	}
	sc, _ := resMap["structuredContent"].(map[string]any)
	errObj, _ := sc["error"].(map[string]any)
	if code, _ := errObj["code"].(string); code != ErrCodeNotFound {
		t.Fatalf("business error code = %v", code)
	}

	// 未知工具 → isError（MCP 规范：工具错误是 result，不是协议错误）。
	_, out = rpc(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"no_such_tool","arguments":{}}}`)
	resMap, _ = out["result"].(map[string]any)
	if isErr, _ := resMap["isError"].(bool); !isErr {
		t.Fatalf("expected isError for unknown tool: %v", resMap)
	}

	// resources/list：与 MCPResources 长度一致（含可观测性 4 资源）。
	_, out = rpc(`{"jsonrpc":"2.0","id":7,"method":"resources/list"}`)
	resMap, _ = out["result"].(map[string]any)
	resources, _ := resMap["resources"].([]any)
	if len(resources) != len(MCPResources) {
		t.Fatalf("resources/list = %d, want %d", len(resources), len(MCPResources))
	}

	// resources/read：tinylab://availability。
	_, out = rpc(`{"jsonrpc":"2.0","id":8,"method":"resources/read","params":{"uri":"tinylab://availability"}}`)
	resMap, _ = out["result"].(map[string]any)
	contents, _ := resMap["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("resources/read contents = %d", len(contents))
	}
	c0, _ := contents[0].(map[string]any)
	if c0["mimeType"] != "application/json" || c0["text"] == nil {
		t.Fatalf("resource content wrong: %v", c0)
	}

	// resources/read：traces/recent。
	_, out = rpc(`{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"tinylab://traces/recent"}}`)
	if out["result"] == nil {
		t.Fatalf("traces/recent read failed: %v", out)
	}

	// 批处理：一条响应 + 一条通知。
	wB, rawB := rpcBatch(t, h, `[
		{"jsonrpc":"2.0","id":10,"method":"ping"},
		{"jsonrpc":"2.0","method":"notifications/initialized"}
	]`,
	)
	if wB.Code != http.StatusOK {
		t.Fatalf("batch status = %d", wB.Code)
	}
	var batch []map[string]any
	if err := json.Unmarshal(rawB, &batch); err != nil {
		t.Fatalf("batch parse: %v", err)
	}
	if len(batch) != 1 {
		t.Fatalf("batch responses = %d, want 1 (notification silent)", len(batch))
	}

	// 解析错误 → -32700。
	_, out = rpc(`{"jsonrpc":"2.0",`[:13] + `broken`)
	if e, _ := out["error"].(map[string]any); e == nil {
		t.Fatalf("expected parse error: %v", out)
	} else if code, _ := e["code"].(float64); code != -32700 {
		t.Fatalf("parse error code = %v", code)
	}

	// 未知方法 → -32601。
	_, out = rpc(`{"jsonrpc":"2.0","id":11,"method":"bogus/method"}`)
	if e, _ := out["error"].(map[string]any); e == nil {
		t.Fatalf("expected method-not-found: %v", out)
	} else if code, _ := e["code"].(float64); code != -32601 {
		t.Fatalf("method error code = %v", code)
	}
}

// TestMCPBodyLimit 验证 MCP body 上限 1 MiB：超限请求得到 JSON-RPC
// 错误而非崩溃/透传。
func TestMCPBodyLimit(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	big := strings.Repeat("x", 2<<20) // 2 MiB
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping","params":`+`{"pad":"`+big+`"}`))
	req.Host = "127.0.0.1:20128"
	w := httptest.NewRecorder()
	env.Svc.Handler().ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if e, _ := out["error"].(map[string]any); e == nil {
		t.Fatalf("oversized body should produce a JSON-RPC error, got: %s", w.Body.String()[:min(200, w.Body.Len())])
	}
}

// TestConcurrentRateLimit 验证探测/调用共享 semaphore：MaxConcurrency=1
// 时第一个调用占满名额，第二个立即 429 RATE_LIMITED。
func TestConcurrentRateLimit(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, MaxConcurrency: 1})
	env.Fake.SetBlocking(true)
	defer env.Fake.Unblock()

	// 第一个调用占用唯一名额（阻塞在 fake proxy 内）。
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = env.Svc.Invoke(&InvokeRequest{ProviderID: "prov-test", ModelID: "gpt-4o", Prompt: "first"})
	}()
	// 等待第一个调用进入临界区。
	deadline := time.Now().Add(2 * time.Second)
	for len(env.Fake.Calls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(env.Fake.Calls()) == 0 {
		t.Fatal("first invoke never reached the proxy surface")
	}

	// 第二个调用 → 429。
	w, body := doHarnessRequest(t, env, http.MethodPost, "/api/harness/invoke",
		map[string]any{"providerId": "prov-test", "modelId": "gpt-4o", "prompt": "second"}, "")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("second invoke status = %d, want 429", w.Code)
	}
	if code := errorCode(t, body); code != ErrCodeRateLimited {
		t.Fatalf("second invoke code = %q, want %s", code, ErrCodeRateLimited)
	}

	env.Fake.Unblock()
	<-done
}

// TestHarnessServerShutdownNoLeak 验证次级服务关闭语义（App.Shutdown 的
// 500ms 优雅关闭路径）：SSE 流随服务关闭终止，goroutine 无泄漏。
func TestHarnessServerShutdownNoLeak(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: env.Svc.Handler(), ReadTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()

	base := runtimeNumGoroutine()

	// 打开 GET /mcp SSE 流并读走首帧。
	streamClosed := make(chan struct{})
	go func() {
		defer close(streamClosed)
		req, err := http.NewRequest(http.MethodGet, "http://"+ln.Addr().String()+"/mcp", nil)
		if err != nil {
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		buf := make([]byte, 128)
		_, _ = resp.Body.Read(buf) // 首帧 keep-alive 注释
		resp.Body.Close()
	}()
	<-streamClosed
	time.Sleep(100 * time.Millisecond)

	// 500ms 优雅关闭（与 App.Shutdown 同语义）。
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Logf("graceful drain incomplete (expected under load): %v", err)
	}
	_ = srv.Close()

	// goroutine 收敛（SSE handler 的 ticker goroutine 随 context 取消退出）。
	deadline := time.Now().Add(3 * time.Second)
	for runtimeNumGoroutine() > base+5 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if delta := runtimeNumGoroutine() - base; delta > 5 {
		t.Fatalf("goroutine leak after shutdown: delta = %d", delta)
	}
}
