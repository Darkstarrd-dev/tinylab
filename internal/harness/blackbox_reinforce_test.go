// blackbox_reinforce_test.go — 黑盒盲测补强（6 项）回归测试。
//
// 覆盖：
//  1. GET /.well-known/ai.json 引导文档 + GET /api/harness 根摘要 +
//     GET /mcp Accept 协商（非 SSE → JSON 能力元信息；SSE → 立即首帧）。
//  2. Structured Trace providerId 回查 + token 从 respPayload usage 回填
//     （OpenAI/Anthropic/Google 形状）+ 真实 proxy 路径 ProviderID 落记录。
//  3. model_invoke 生成控制参数按协议注入（openai-compat/responses/
//     anthropic/google）+ max_tokens 别名。
//  4. "all keys exhausted" 诊断细化（keyCount/cooldownCount/
//     nextRetryAfterSec/lastErrorCategory）+ 上游不可达区分
//     （UPSTREAM_UNREACHABLE vs 配额耗尽）。
//  5. availability_overview 与 model_list?onlyAvailable 口径统一 +
//     Provider 运行时健康态（ready/degraded/exhausted/unready）。
//  6. 桥接层 200 外壳包错误体归一化（Qoder 式 code/message 信封）。
package harness

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/usage"
)

// ---------------------------------------------------------------------------
// 第 1 项：自发现入口与 GET /mcp 协商
// ---------------------------------------------------------------------------

func TestWellKnownAI(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, Token: "secret-token-xyz"})
	w, out := doHarnessRequest(t, env, http.MethodGet, "/.well-known/ai.json", nil, "secret-token-xyz")
	if w.Code != http.StatusOK {
		t.Fatalf("well-known status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	data, _ := out["data"].(map[string]any)
	if data == nil {
		t.Fatalf("well-known envelope missing data: %v", out)
	}
	if data["mcpEndpoint"] != "/mcp" {
		t.Fatalf("mcpEndpoint = %v, want /mcp", data["mcpEndpoint"])
	}
	if data["schemaEndpoint"] != "/api/harness/schema" {
		t.Fatalf("schemaEndpoint = %v", data["schemaEndpoint"])
	}
	if data["authRequired"] != true {
		t.Fatalf("authRequired = %v, want true（token 已配置）", data["authRequired"])
	}
	note, _ := data["directConnectionNote"].(string)
	if !strings.Contains(note, "proxy") {
		t.Fatalf("directConnectionNote = %q, want proxy-bypass guidance", note)
	}
	// 不泄露敏感信息：token 原文不得出现在引导文档中。
	if strings.Contains(w.Body.String(), "secret-token-xyz") {
		t.Fatal("well-known leaks the harness token")
	}
}

func TestHarnessRootSummary(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	for _, path := range []string{"/api/harness", "/api/harness/"} {
		w, out := doHarnessRequest(t, env, http.MethodGet, path, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, w.Code)
		}
		data, _ := out["data"].(map[string]any)
		if data == nil || data["endpoints"] == nil {
			t.Fatalf("GET %s missing endpoints summary: %v", path, out)
		}
	}
}

func TestMCPGetAcceptNegotiation(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})

	// 无 Accept: text/event-stream → 立即返回 JSON 能力元信息（不挂起）。
	w, out := doHarnessRequest(t, env, http.MethodGet, "/mcp", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /mcp (no SSE accept) status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("GET /mcp content-type = %q, want application/json", ct)
	}
	if out["mcpEndpoint"] != "/mcp" || out["protocolVersion"] != "2025-03-26" {
		t.Fatalf("GET /mcp capability meta incomplete: %v", out)
	}

	// Accept: text/event-stream → SSE 立即首帧 ": tinylab-mcp-ready"。
	srv := httptest.NewServer(env.Svc.Handler())
	t.Cleanup(srv.Close)
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/mcp", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("SSE content-type = %q", ct)
	}
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read first SSE frame: %v", err)
	}
	if !strings.Contains(line, "tinylab-mcp-ready") {
		t.Fatalf("first SSE frame = %q, want tinylab-mcp-ready comment", line)
	}
}

// ---------------------------------------------------------------------------
// 第 2 项：Structured Trace 字段映射补齐
// ---------------------------------------------------------------------------

func TestExtractUsageTokens(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		in, out int
		ok      bool
	}{
		{"openai", `{"id":"x","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`, 11, 7, true},
		{"anthropic", `{"role":"assistant","content":[],"usage":{"input_tokens":5,"output_tokens":3}}`, 5, 3, true},
		{"google", `{"candidates":[],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4,"totalTokenCount":13}}`, 9, 4, true},
		{"nested-response", `{"response":{"usage":{"prompt_tokens":2,"completion_tokens":1}}}`, 2, 1, true},
		{"no-usage", `{"id":"x","choices":[]}`, 0, 0, false},
		{"invalid", `not json`, 0, 0, false},
		{"empty", ``, 0, 0, false},
	}
	for _, c := range cases {
		in, out, ok := extractUsageTokens([]byte(c.payload))
		if ok != c.ok || in != c.in || out != c.out {
			t.Errorf("%s: extractUsageTokens = (%d,%d,%v), want (%d,%d,%v)", c.name, in, out, ok, c.in, c.out, c.ok)
		}
	}
}

func TestTraceStructuredEnrichment(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	// 注入一条 providerId 为空、token 为 0 但 respPayload 携带 usage 的记录
	// （Provider 名称 = "Test Provider" → 应回查为 prov-test）。
	env.Svc.traces.OnRequestRecord(usage.Entry{
		ID:          "tr-enrich-1",
		Provider:    "Test Provider",
		Model:       "gpt-4o",
		Status:      "success",
		RespPayload: json.RawMessage(`{"usage":{"prompt_tokens":11,"completion_tokens":7}}`),
	}, "")
	res, apiErr := env.Svc.TraceGet("tr-enrich-1", "structured")
	if apiErr != nil {
		t.Fatalf("trace_get: %v", apiErr)
	}
	data, _ := res.Data.(map[string]any)
	if data == nil {
		t.Fatalf("structured data missing: %+v", res)
	}
	if data["providerId"] != "prov-test" {
		t.Fatalf("providerId = %v, want prov-test（按 Provider 名称回查）", data["providerId"])
	}
	if jsonInt(data["inputTokens"]) != 11 || jsonInt(data["outputTokens"]) != 7 {
		t.Fatalf("tokens = %v/%v, want 11/7（respPayload usage 回填）", data["inputTokens"], data["outputTokens"])
	}
	// trace_list 摘要同样补齐 providerId。
	list, apiErr := env.Svc.TraceList(TraceListFilter{Limit: 10})
	if apiErr != nil {
		t.Fatalf("trace_list: %v", apiErr)
	}
	for _, item := range list.Traces {
		if item.ID == "tr-enrich-1" && item.ProviderID != "prov-test" {
			t.Fatalf("list item providerId = %q, want prov-test", item.ProviderID)
		}
	}
}

func TestRealProxyTraceCarriesProviderID(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 10})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	if res.TraceID == "" {
		t.Fatal("invoke result missing traceId")
	}
	got, ok := env.Svc.traces.Get(res.TraceID)
	if !ok {
		t.Fatalf("trace %s not in cache", res.TraceID)
	}
	if got.ProviderID != "prov-test" {
		t.Fatalf("trace providerId = %q, want prov-test（recorder 应直接落 ProviderID）", got.ProviderID)
	}
}

// ---------------------------------------------------------------------------
// 第 3 项：生成控制参数按协议注入
// ---------------------------------------------------------------------------

func TestInjectGenParamsPerProtocol(t *testing.T) {
	temp := 0.7
	topP := 0.9
	seed := int64(42)
	req := &InvokeRequest{
		MaxTokens:   128,
		Temperature: &temp,
		TopP:        &topP,
		Stop:        []string{"END", "STOP"},
		Seed:        &seed,
	}
	cases := []struct {
		proto string
		check func(t *testing.T, body map[string]any)
	}{
		{ProtoOpenAICompat, func(t *testing.T, b map[string]any) {
			if b["max_tokens"] != 128 || b["temperature"] != temp || b["top_p"] != topP ||
				b["seed"] != seed || len(b["stop"].([]string)) != 2 {
				t.Fatalf("openai-compat injection = %v", b)
			}
		}},
		{ProtoOpenAIResponses, func(t *testing.T, b map[string]any) {
			if b["max_output_tokens"] != 128 || b["temperature"] != temp || b["top_p"] != topP {
				t.Fatalf("openai-responses injection = %v", b)
			}
			if _, has := b["seed"]; has {
				t.Fatal("openai-responses must not receive seed")
			}
		}},
		{ProtoAnthropic, func(t *testing.T, b map[string]any) {
			if b["max_tokens"] != 128 || b["temperature"] != temp || b["top_p"] != topP {
				t.Fatalf("anthropic injection = %v", b)
			}
			if len(b["stop_sequences"].([]string)) != 2 {
				t.Fatalf("anthropic stop_sequences = %v", b["stop_sequences"])
			}
		}},
		{ProtoGoogle, func(t *testing.T, b map[string]any) {
			gc, ok := b["generationConfig"].(map[string]any)
			if !ok {
				t.Fatalf("google generationConfig missing: %v", b)
			}
			if gc["maxOutputTokens"] != 128 || gc["temperature"] != temp || gc["topP"] != topP {
				t.Fatalf("google generationConfig = %v", gc)
			}
			if len(gc["stopSequences"].([]string)) != 2 {
				t.Fatalf("google stopSequences = %v", gc["stopSequences"])
			}
		}},
	}
	for _, c := range cases {
		body := map[string]any{"model": "m", "messages": []any{}}
		injectGenParams(body, req, c.proto)
		c.check(t, body)
	}
	// 无任何参数 → 不注入任何键。
	body := map[string]any{"model": "m"}
	injectGenParams(body, &InvokeRequest{}, ProtoOpenAICompat)
	if len(body) != 1 {
		t.Fatalf("empty params injected keys: %v", body)
	}
}

func TestInvokeGenParamsIntegrationAndAlias(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	// 显式参数 + max_tokens 别名混用：REST body 用 snake_case 别名。
	_, out := doHarnessRequest(t, env, http.MethodPost, "/api/harness/invoke", map[string]any{
		"model":       "tp/gpt-4o",
		"max_tokens":  99,
		"temperature": 0.3,
		"topP":        0.8,
		"stop":        "END",
		"seed":        7,
	}, "")
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("invoke failed: %v", out)
	}
	calls := env.Fake.Calls()
	if len(calls) == 0 {
		t.Fatal("fake proxy received no call")
	}
	var sent map[string]any
	if err := json.Unmarshal(calls[0].Body, &sent); err != nil {
		t.Fatalf("decode captured body: %v", err)
	}
	if sent["max_tokens"] != float64(99) {
		t.Fatalf("max_tokens alias not honored: %v", sent["max_tokens"])
	}
	if sent["temperature"] != 0.3 || sent["top_p"] != 0.8 {
		t.Fatalf("temperature/top_p missing: %v", sent)
	}
	stop, _ := sent["stop"].([]any)
	if len(stop) != 1 || stop[0] != "END" {
		t.Fatalf("stop string not normalized to array: %v", sent["stop"])
	}
	if sent["seed"] != float64(7) {
		t.Fatalf("seed missing: %v", sent["seed"])
	}
}

// ---------------------------------------------------------------------------
// 第 4 项：耗尽诊断与不可达区分
// ---------------------------------------------------------------------------

func TestClassifyErrorCategory(t *testing.T) {
	cases := map[string]string{
		`dial tcp 127.0.0.1:1234: connectex: No connection could be made because the target machine actively refused it`: "connection_refused",
		`dial tcp: lookup api.example.com: no such host`:                                                                 "dns_failure",
		`context deadline exceeded (Client.Timeout)`:                                                                     "timeout",
		`HTTP 429: rate limit exceeded`:                                                                                  "rate_limit",
		`401 Unauthorized: invalid api key`:                                                                              "auth_invalid",
		`upstream returned 503 service unavailable`:                                                                      "upstream_5xx",
		`something else`: "unknown",
	}
	for text, want := range cases {
		if got := classifyErrorCategory(text); got != want {
			t.Errorf("classifyErrorCategory(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestExhaustionDiagnosticsOnKeyCooldown(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	env.Fake.respStatus = http.StatusBadGateway
	env.Fake.respBody = `{"error":{"message":"all keys exhausted"}}`
	// key-a 进入 60s 限速冷却。
	env.Sel.MarkRateLimited("prov-test", "key-a", "gpt-4o", 60*time.Second)

	res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 10})
	if apiErr == nil || res == nil {
		t.Fatalf("expected error+result, got res=%v err=%v", res, apiErr)
	}
	dm, _ := apiErr.Details.(map[string]any)
	if dm == nil {
		t.Fatalf("details missing: %+v", apiErr)
	}
	if dm["keyCount"] != float64(2) && dm["keyCount"] != 2 {
		t.Fatalf("keyCount = %v, want 2", dm["keyCount"])
	}
	if dm["activeKeyCount"] != 2 && dm["activeKeyCount"] != float64(2) {
		t.Fatalf("activeKeyCount = %v, want 2", dm["activeKeyCount"])
	}
	if cd := dm["cooldownCount"]; cd != 1 && cd != float64(1) {
		t.Fatalf("cooldownCount = %v, want 1（key-a 冷却中）", cd)
	}
	if ra := dm["nextRetryAfterSec"]; ra == nil {
		t.Fatal("nextRetryAfterSec missing（存在冷却锁）")
	}
	if tid, _ := dm["traceId"].(string); tid == "" {
		t.Fatal("details.traceId empty")
	}
}

func TestUpstreamUnreachableDistinguishedFromExhaustion(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	// 找一个必然拒绝连接的端口：监听→取端口→关闭。
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	deadURL := "http://" + l.Addr().String()
	l.Close()

	// 把 provider 的 BaseURL 指死端口（走 harness 自身更新路径）。
	_, apiErr := env.Svc.ProviderUpdate("prov-test", ProviderPatch{BaseURL: &deadURL})
	if apiErr != nil {
		t.Fatalf("provider_update: %v", apiErr)
	}
	res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 15})
	if apiErr == nil || res == nil {
		t.Fatalf("expected error+result, got res=%v err=%v", res, apiErr)
	}
	if apiErr.Code != ErrCodeUpstreamUnreachable {
		t.Fatalf("error code = %q, want UPSTREAM_UNREACHABLE（上游端口未监听，非 Key 耗尽）; details=%+v message=%q",
			apiErr.Code, apiErr.Details, apiErr.Message)
	}
	dm, _ := apiErr.Details.(map[string]any)
	if dm == nil {
		t.Fatalf("details missing: %+v", apiErr)
	}
	if cat, _ := dm["lastErrorCategory"].(string); cat != "connection_refused" && cat != "dns_failure" {
		t.Fatalf("lastErrorCategory = %q, want connection_refused/dns_failure（details=%+v）", cat, dm)
	}
	if le, _ := dm["lastError"].(string); le == "" {
		t.Fatal("lastError empty（应携带 dial 错误文本）")
	}
	if kc := dm["keyCount"]; kc != 2 && kc != float64(2) {
		t.Fatalf("keyCount = %v, want 2", kc)
	}
}

// ---------------------------------------------------------------------------
// 第 5 项：可用性口径统一 + 运行时健康态
// ---------------------------------------------------------------------------

func TestAvailabilityUnifiedAndHealthStatus(t *testing.T) {
	fh := newFakeFreeHub()
	fh.SetJethubReady("jethub-1", true)
	env := newTestEnv(t, testEnvOpts{
		FakeProxy: true,
		FreeHub:   fh,
		Providers: []config.Provider{
			{
				ID: "p-ok", Name: "OK", Prefix: "ok", APIType: "openai", IsActive: true,
				Keys:   []config.Key{{ID: "ka", Key: "sk-1", Name: "A", IsActive: true}},
				Models: []config.ModelDef{{ID: "m1", QuotaType: "limited"}},
			},
			{
				ID: "p-cool", Name: "Cool", Prefix: "cool", APIType: "openai", IsActive: true,
				Keys: []config.Key{
					{ID: "kc1", Key: "sk-2", Name: "C1", IsActive: true},
					{ID: "kc2", Key: "sk-3", Name: "C2", IsActive: true},
				},
				Models: []config.ModelDef{{ID: "m2", QuotaType: "limited"}},
			},
			{
				ID: "p-off", Name: "Off", Prefix: "off", APIType: "openai", IsActive: false,
				Keys:   []config.Key{{ID: "ko", Key: "sk-4", Name: "O", IsActive: true}},
				Models: []config.ModelDef{{ID: "m3", QuotaType: "limited"}},
			},
			{
				ID: "jethub-1", Name: "JH", Prefix: "jh", APIType: "jethub", IsActive: true,
				Models: []config.ModelDef{{ID: "jm1"}},
			},
		},
	})
	// p-cool 的 kc1 进入冷却 → degraded（kc2 仍可用）。
	env.Sel.MarkRateLimited("p-cool", "kc1", "m2", 60*time.Second)

	ov, apiErr := env.Svc.AvailabilityOverview()
	if apiErr != nil {
		t.Fatalf("availability_overview: %v", apiErr)
	}
	health := map[string]ProviderAvailability{}
	for _, pa := range ov.Providers {
		health[pa.ID] = pa
	}
	if health["p-ok"].HealthStatus != "ready" {
		t.Errorf("p-ok health = %q, want ready", health["p-ok"].HealthStatus)
	}
	if health["p-cool"].HealthStatus != "degraded" || health["p-cool"].CooldownKeyCount != 1 {
		t.Errorf("p-cool health = %q/%d, want degraded/1", health["p-cool"].HealthStatus, health["p-cool"].CooldownKeyCount)
	}
	if health["p-cool"].NextCooldownResetSec == nil {
		t.Error("p-cool nextCooldownResetSec missing")
	}
	if health["p-off"].HealthStatus != "unready" {
		t.Errorf("p-off health = %q, want unready", health["p-off"].HealthStatus)
	}
	if health["jethub-1"].HealthStatus != "ready" {
		t.Errorf("jethub-1 health = %q, want ready（FreeHub 就绪）", health["jethub-1"].HealthStatus)
	}

	// 口径统一：overview 的 availableModelCount 与 model_list?onlyAvailable
	// 的逐模型判定必须一致（同一 isModelAvailable 入口）。
	availTotal := 0
	for _, pa := range ov.Providers {
		availTotal += pa.AvailableModels
	}
	ml, apiErr := env.Svc.ModelList(ModelListFilter{OnlyAvailable: true})
	if apiErr != nil {
		t.Fatalf("model_list: %v", apiErr)
	}
	if ml.Total != availTotal {
		t.Fatalf("model_list onlyAvailable total = %d, availability_overview availableModels = %d（口径分歧）",
			ml.Total, availTotal)
	}
	// 未激活 provider 与未就绪 FreeHub 的模型不得计入。
	for _, md := range ml.Models {
		if md.ProviderID == "p-off" {
			t.Fatal("inactive provider model leaked into onlyAvailable")
		}
	}
	// FreeHub 就绪 → 模型计入可用。
	foundJH := false
	for _, md := range ml.Models {
		if md.ProviderID == "jethub-1" {
			foundJH = true
		}
	}
	if !foundJH {
		t.Fatal("ready FreeHub model missing from onlyAvailable")
	}
}

// ---------------------------------------------------------------------------
// 第 6 项：桥接层 200 外壳包错误体归一化
// ---------------------------------------------------------------------------

func TestBridge200ErrorEnvelopeNormalization(t *testing.T) {
	cases := []struct {
		name      string
		respBody  string
		wantErr   bool
		wantRetry string
	}{
		// 四轮黑盒微修：嵌套在 data 对象里的 retryAfter 也须提取
		// （Qoder 真实形态即嵌套 data；旧断言 "" 固化的是修复前的
		// 触达盲区，行为契约已变更）。
		{"qoder-style", `{"code":10605,"message":"forbidden","data":{"retryAfter":60}}`, true, "60s"},
		{"qoder-style-top-retry", `{"code":10605,"message":"forbidden","retryAfter":60}`, true, "60s"},
		{"openai-error-object", `{"error":{"message":"invalid key","type":"authentication_error"}}`, true, ""},
		{"nested-status", `{"status":403,"message":"denied"}`, true, ""},
		{"normal-chat", `{"id":"x","choices":[{"message":{"content":"hi"}}]}`, false, ""},
		{"normal-embedding", `{"data":[{"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":1}}`, false, ""},
		{"normal-anthropic", `{"role":"assistant","content":[{"type":"text","text":"hi"}]}`, false, ""},
		{"empty-object", `{}`, false, ""},
		{"zero-code", `{"code":0,"message":"ok"}`, false, ""},
		{"non-json", `gateway timeout page`, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, testEnvOpts{FakeProxy: true})
			env.Fake.respStatus = http.StatusOK
			env.Fake.respBody = c.respBody
			res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 10})
			if c.wantErr {
				if apiErr == nil {
					t.Fatalf("expected normalization error, got success (res=%+v)", res)
				}
				if apiErr.Code != ErrCodeUpstreamError {
					t.Fatalf("code = %q, want UPSTREAM_ERROR", apiErr.Code)
				}
				dm, _ := apiErr.Details.(map[string]any)
				if dm == nil {
					t.Fatalf("details missing")
				}
				if b, _ := dm["body"].(string); b == "" {
					t.Fatal("details.body empty（应携带原响应体）")
				}
				if ra, _ := dm["retryAfter"].(string); ra != c.wantRetry {
					t.Fatalf("retryAfter = %q, want %q", ra, c.wantRetry)
				}
				return
			}
			if apiErr != nil {
				t.Fatalf("normal response must not be flagged: %v (body=%s)", apiErr, c.respBody)
			}
		})
	}
}
