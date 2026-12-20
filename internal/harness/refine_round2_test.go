// refine_round2_test.go — 二轮黑盒精修回归测试。
//
// 覆盖（管理员补强清单）：
//   - P1-1：Qoder 桥接 200 外壳包 403/10605 归一化——非 JSON Content-Type、
//     嵌套转义 JSON message、非法 JSON（内层引号未转义）、Go map 渲染形态、
//     BOM 前缀；命中后 retryable/retryAfterSec 透出 + Trace 记录改判 error。
//   - P1-2：Key 级冷却在 availability_overview 与 Invoke 错误 details 双处
//     数值一致（cooldownKeyCount/nextCooldownResetSec vs cooldownCount/
//     nextRetryAfterSec），含 FreeHub（jethub 家族）Provider 不再恒 ready。
//   - P2-1：structured trace 补 totalTokens；UPSTREAM_UNREACHABLE 归一时
//     内存 Trace 记录 error 字段同步（不再保留泛化终态标记）。
//   - P2-2：classifyErrorCategory 新类别（permission_error/订阅终止/账户
//     停用 → auth_invalid，insufficient_quota → quota_exceeded）；超时路径
//     lastError/lastErrorCategory 兜底。
//   - P3：top_p snake 别名（topP 优先）+ maxTokens 描述含 reasoning 说明。
package harness

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// ---------------------------------------------------------------------------
// P1-1：桥接 200 外壳包错误体——原始字节嗅探 + 嵌套解析 + Trace 改判
// ---------------------------------------------------------------------------

func TestBridgeEnvelopeQoderRawByteSniffing(t *testing.T) {
	// Qoder 国际版实战形态：外层 HTTP 200，体内 code:"403"，message 为
	// 序列化的内层错误对象（含 isQueued/retryAfterSeconds）。
	qoderNested := `{"code":"403","message":"{\"code\":\"10605\",\"message\":\"queue busy\",\"isQueued\":true,\"queueType\":\"p4\",\"retryAfterSeconds\":60,\"serviceAvailable\":true}"}`
	// 非法 JSON：桥接层字符串拼接，message 内层引号未转义。
	qoderMalformed := `{"code":"403","message":"{"code":"10605","isQueued":true,"retryAfterSeconds":60}"}`
	// Go map 渲染形态的 message（键值无引号）。
	qoderGoMap := `{"code":"403","message":"map[code:10605 message:queue isQueued:true queueType:p4 retryAfterSeconds:60]"}`
	// BOM 前缀 + 合法信封。
	qoderBOM := "\xef\xbb\xbf" + `{"code":"403","message":"denied","retryAfterSeconds":30}`

	cases := []struct {
		name        string
		contentType string
		body        string
		wantHit     bool
		wantSec     int64
		wantQueued  bool
	}{
		{"nested-escaped-json+text-plain", "text/plain; charset=utf-8", qoderNested, true, 60, true},
		{"malformed-json-lenient", "application/json", qoderMalformed, true, 60, true},
		{"go-map-render-message", "application/json", qoderGoMap, true, 60, true},
		{"bom-prefixed", "application/json", qoderBOM, true, 30, false},
		{"normal-completion-text-plain", "text/plain", `{"id":"x","choices":[{"message":{"content":"hi"}}]}`, false, 0, false},
		{"normal-embedding", "application/json", `{"data":[{"embedding":[0.1]}],"usage":{"total_tokens":3}}`, false, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, testEnvOpts{FakeProxy: true})
			env.Fake.respStatus = http.StatusOK
			env.Fake.contentType = c.contentType
			env.Fake.respBody = c.body
			res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 10})
			if !c.wantHit {
				if apiErr != nil {
					t.Fatalf("normal response must not be flagged: %v (details=%+v)", apiErr, apiErr.Details)
				}
				return
			}
			if apiErr == nil {
				t.Fatalf("expected normalization error, got success (res=%+v)", res)
			}
			if apiErr.Code != ErrCodeUpstreamError {
				t.Fatalf("code = %q, want UPSTREAM_ERROR", apiErr.Code)
			}
			if !apiErr.Retryable {
				t.Fatal("retryable = false, want true（retryAfterSeconds>0 或 isQueued）")
			}
			dm, _ := apiErr.Details.(map[string]any)
			if dm == nil {
				t.Fatal("details missing")
			}
			if sec, _ := dm["retryAfterSec"].(int64); sec != c.wantSec {
				t.Fatalf("details.retryAfterSec = %v, want %d", dm["retryAfterSec"], c.wantSec)
			}
			if b, _ := dm["body"].(string); b == "" {
				t.Fatal("details.body empty（应携带原响应体）")
			}
			traceID, _ := dm["traceId"].(string)
			if traceID == "" {
				t.Fatal("details.traceId empty")
			}
			// Trace 记录改判 error + 归一化文案。
			got, apiErr := env.Svc.TraceGet(traceID, "structured")
			if apiErr != nil {
				t.Fatalf("trace_get: %v", apiErr)
			}
			data, _ := got.Data.(map[string]any)
			if data == nil {
				t.Fatalf("structured data missing: %+v", got)
			}
			if st, _ := data["status"].(string); st != "error" {
				t.Fatalf("trace status = %q, want error（归一化后改判）", st)
			}
			if e, _ := data["error"].(string); !strings.Contains(e, "bridge error envelope") {
				t.Fatalf("trace error = %q, want 归一化文案", e)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// P1-2：冷却口径统一（overview ↔ Invoke details）+ FreeHub 健康态
// ---------------------------------------------------------------------------

func TestAvailabilityCooldownConsistency(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	// key-a 对 gpt-4o 进入 1 小时冷却（429 日配额锁形态）。
	env.Sel.MarkRateLimited("prov-test", "key-a", "gpt-4o", time.Hour)

	overviewOf := func(providerID string) ProviderAvailability {
		ov, apiErr := env.Svc.AvailabilityOverview()
		if apiErr != nil {
			t.Fatalf("availability_overview: %v", apiErr)
		}
		for _, pa := range ov.Providers {
			if pa.ID == providerID {
				return pa
			}
		}
		t.Fatalf("provider %s missing from overview", providerID)
		return ProviderAvailability{}
	}

	pa := overviewOf("prov-test")
	if pa.CooldownKeyCount != 1 {
		t.Errorf("cooldownKeyCount = %d, want 1", pa.CooldownKeyCount)
	}
	if pa.HealthStatus != "degraded" {
		t.Errorf("healthStatus = %q, want degraded（部分 Key 冷却）", pa.HealthStatus)
	}
	if pa.NextCooldownResetSec == nil || *pa.NextCooldownResetSec < 3500 || *pa.NextCooldownResetSec > 3600 {
		t.Errorf("nextCooldownResetSec = %v, want ~3600（冷却锁存在时必须稳定输出）", pa.NextCooldownResetSec)
	}

	// Invoke 失败路径的 details 与 overview 数值一致（同一套冷却统计）。
	env.Fake.respStatus = http.StatusTooManyRequests
	env.Fake.respBody = `{"error":"quota exhausted"}`
	_, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 10})
	if apiErr == nil {
		t.Fatal("expected 429 error")
	}
	dm, _ := apiErr.Details.(map[string]any)
	if dm == nil {
		t.Fatalf("details missing: %+v", apiErr)
	}
	if cc, _ := dm["cooldownCount"].(int); cc != 1 {
		t.Errorf("details.cooldownCount = %v, want 1（与 overview 一致）", dm["cooldownCount"])
	}
	nra, _ := dm["nextRetryAfterSec"].(int64)
	if nra < 3500 || nra > 3600 {
		t.Errorf("details.nextRetryAfterSec = %v, want ~3600", nra)
	}
	if pa.NextCooldownResetSec != nil {
		diff := nra - *pa.NextCooldownResetSec
		if diff < -5 || diff > 5 {
			t.Errorf("overview(%d) vs details(%d) 冷却剩余秒差 %ds > 5s（口径分裂）",
				*pa.NextCooldownResetSec, nra, diff)
		}
	}

	// 全部 Key 冷却 → exhausted。
	env.Sel.MarkRateLimited("prov-test", "key-b", "gpt-4o", time.Hour)
	pa = overviewOf("prov-test")
	if pa.HealthStatus != "exhausted" || pa.CooldownKeyCount != 2 {
		t.Errorf("all-keys-cooled health = %q/%d, want exhausted/2", pa.HealthStatus, pa.CooldownKeyCount)
	}
}

func TestFreeHubProviderHealthReflectsKeyCooldown(t *testing.T) {
	// 二轮黑盒实测形态：ZCode（jethub 家族）Key 429 日配额锁后，
	// availability_overview 不再恒报 ready/0。
	fh := newFakeFreeHub()
	fh.SetJethubReady("jethub-z", true)
	env := newTestEnv(t, testEnvOpts{
		FakeProxy: true,
		FreeHub:   fh,
		Providers: []config.Provider{
			{
				ID: "jethub-z", Name: "JHZ", Prefix: "jhz", APIType: "jethub", IsActive: true,
				Keys: []config.Key{
					{ID: "jk1", Key: "sk-jh-1", Name: "J1", IsActive: true},
					{ID: "jk2", Key: "sk-jh-2", Name: "J2", IsActive: true},
				},
				Models: []config.ModelDef{{ID: "jm1"}},
			},
		},
	})
	env.Sel.MarkRateLimited("jethub-z", "jk1", "jm1", 2*time.Hour)

	ov, apiErr := env.Svc.AvailabilityOverview()
	if apiErr != nil {
		t.Fatalf("availability_overview: %v", apiErr)
	}
	var pa *ProviderAvailability
	for i := range ov.Providers {
		if ov.Providers[i].ID == "jethub-z" {
			pa = &ov.Providers[i]
			break
		}
	}
	if pa == nil {
		t.Fatal("jethub-z missing from overview")
	}
	if pa.HealthStatus != "degraded" {
		t.Errorf("healthStatus = %q, want degraded（FreeHub 就绪但部分 Key 冷却，不再恒 ready）", pa.HealthStatus)
	}
	if pa.CooldownKeyCount != 1 {
		t.Errorf("cooldownKeyCount = %d, want 1", pa.CooldownKeyCount)
	}
	if pa.NextCooldownResetSec == nil || *pa.NextCooldownResetSec < 7100 {
		t.Errorf("nextCooldownResetSec = %v, want ~7200", pa.NextCooldownResetSec)
	}
}

// ---------------------------------------------------------------------------
// P2-1：structured trace totalTokens + 不可达归一的 Trace error 同步
// ---------------------------------------------------------------------------

func TestStructuredTraceTotalTokens(t *testing.T) {
	cases := []struct {
		name      string
		rec       TraceRecord
		wantTotal int
	}{
		{
			"usage-total-tokens-preferred",
			TraceRecord{
				InputTokens: 10, OutputTokens: 32,
				RespPayload: json.RawMessage(`{"usage":{"total_tokens":42,"prompt_tokens":10,"completion_tokens":32}}`),
			},
			42,
		},
		{
			"fallback-input-plus-output",
			TraceRecord{InputTokens: 5, OutputTokens: 7},
			12,
		},
		{
			"fallback-after-enrichment",
			TraceRecord{
				InputTokens: 10, OutputTokens: 32,
				RespPayload: json.RawMessage(`{"usage":{"prompt_tokens":10,"completion_tokens":32}}`),
			},
			42,
		},
		{
			"nested-response-usage",
			TraceRecord{
				RespPayload: json.RawMessage(`{"response":{"usage":{"total_tokens":99}}}`),
			},
			99,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RenderStructured(c.rec)
			if v, ok := got["totalTokens"].(int); !ok || v != c.wantTotal {
				t.Fatalf("totalTokens = %v, want %d", got["totalTokens"], c.wantTotal)
			}
		})
	}
}

func TestUnreachableSyncsTraceError(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	// 必然拒绝连接的端口：监听→取端口→关闭。
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	deadURL := "http://" + l.Addr().String()
	l.Close()
	if _, apiErr := env.Svc.ProviderUpdate("prov-test", ProviderPatch{BaseURL: &deadURL}); apiErr != nil {
		t.Fatalf("provider_update: %v", apiErr)
	}
	res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 15})
	if apiErr == nil || res == nil {
		t.Fatalf("expected error+result, got res=%v err=%v", res, apiErr)
	}
	if apiErr.Code != ErrCodeUpstreamUnreachable {
		t.Fatalf("code = %q, want UPSTREAM_UNREACHABLE", apiErr.Code)
	}
	dm, _ := apiErr.Details.(map[string]any)
	traceID, _ := dm["traceId"].(string)
	if traceID == "" {
		t.Fatal("details.traceId empty")
	}
	// 内存 Trace 记录的 error 字段已同步为现场错误（非泛化终态标记）。
	got, apiErr := env.Svc.TraceGet(traceID, "structured")
	if apiErr != nil {
		t.Fatalf("trace_get: %v", apiErr)
	}
	data, _ := got.Data.(map[string]any)
	errText, _ := data["error"].(string)
	if errText == "" {
		t.Fatal("trace error empty")
	}
	if strings.Contains(errText, "no available keys") || strings.Contains(errText, "all keys exhausted") {
		t.Fatalf("trace error still generic: %q（应同步为现场 dial 错误）", errText)
	}
	if st, _ := data["status"].(string); st != "error" {
		t.Fatalf("trace status = %q, want error", st)
	}
}

// ---------------------------------------------------------------------------
// P2-2：错误分类细化 + 超时兜底
// ---------------------------------------------------------------------------

func TestClassifyErrorCategoryAdditions(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"permission_error: access denied", "auth_invalid"},
		{"Your subscription has ended, please renew", "auth_invalid"},
		{"account suspended due to policy", "auth_invalid"},
		{"insufficient_quota: you have exceeded your quota", "quota_exceeded"},
		{"429 insufficient_quota", "quota_exceeded"},
		{"Post \"http://x\": context deadline exceeded", "timeout"},
		{"upstream timeout (HTTP 504)", "timeout"},
		{"429 rate limit exceeded", "rate_limit"},
		{"dial tcp 127.0.0.1:1234: connectex: actively refused", "connection_refused"},
	}
	for _, c := range cases {
		if got := classifyErrorCategory(c.text); got != c.want {
			t.Errorf("classify(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func TestEnrichTimeoutFallback(t *testing.T) {
	// a) Key 运行时状态携带超时类 ModelErrors → 兜底分类 timeout。
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	p, _ := env.Reg.GetProvider("prov-test") // *config.Provider
	st := env.Reg.GetKeyState("prov-test", "key-a")
	st.Lock()
	st.ModelErrors["gpt-4o"] = "0: context deadline exceeded"
	st.Unlock()
	details := map[string]any{"status": http.StatusBadGateway}
	env.Svc.enrichExhaustionDetails(details, p, "gpt-4o", nil, false, 0, 0)
	if cat, _ := details["lastErrorCategory"].(string); cat != "timeout" {
		t.Errorf("lastErrorCategory = %q, want timeout（ModelErrors 兜底）", cat)
	}
	if le, _ := details["lastError"].(string); !strings.Contains(le, "deadline") {
		t.Errorf("lastError = %q, want 含现场超时文本", le)
	}

	// b) trace 与 Key 状态均无错误 → HTTP 504 状态本身兜底。
	env2 := newTestEnv(t, testEnvOpts{FakeProxy: true})
	p2, _ := env2.Reg.GetProvider("prov-test")
	details2 := map[string]any{"status": http.StatusGatewayTimeout}
	env2.Svc.enrichExhaustionDetails(details2, p2, "gpt-4o", nil, false, 0, 0)
	if le, _ := details2["lastError"].(string); le == "" {
		t.Error("lastError empty（504 应以 HTTP 状态兜底）")
	}
	if cat, _ := details2["lastErrorCategory"].(string); cat != "timeout" {
		t.Errorf("lastErrorCategory = %q, want timeout（状态兜底）", cat)
	}

	// c) 非超时状态且无任何错误源 → 不虚构 lastError。
	details3 := map[string]any{"status": http.StatusInternalServerError}
	env2.Svc.enrichExhaustionDetails(details3, p2, "gpt-4o", nil, false, 0, 0)
	if _, ok := details3["lastError"]; ok {
		t.Errorf("lastError 不应虚构: %v", details3["lastError"])
	}
}

// ---------------------------------------------------------------------------
// P3：top_p 别名 + maxTokens 描述
// ---------------------------------------------------------------------------

func TestTopPAliasAndSchema(t *testing.T) {
	// 单元：normalizeInvokeRequest 别名归一（topP 优先）。
	snake := 0.3
	camel := 0.9
	r1 := &InvokeRequest{TopPSnake: &snake}
	normalizeInvokeRequest(r1)
	if r1.TopP == nil || *r1.TopP != snake || r1.TopPSnake != nil {
		t.Fatalf("snake-only normalize: topP=%v topPSnake=%v", r1.TopP, r1.TopPSnake)
	}
	r2 := &InvokeRequest{TopP: &camel, TopPSnake: &snake}
	normalizeInvokeRequest(r2)
	if r2.TopP == nil || *r2.TopP != camel {
		t.Fatalf("both-set normalize: topP=%v, want camel 优先", r2.TopP)
	}

	// 集成：REST top_p 注入上游请求体。
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	_, out := doHarnessRequest(t, env, http.MethodPost, "/api/harness/invoke", map[string]any{
		"model": "tp/gpt-4o", "top_p": 0.42,
	}, "")
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("invoke failed: %v", out)
	}
	calls := env.Fake.Calls()
	if len(calls) == 0 {
		t.Fatal("no upstream call recorded")
	}
	var sent map[string]any
	if err := json.Unmarshal(calls[len(calls)-1].Body, &sent); err != nil {
		t.Fatalf("unmarshal sent body: %v", err)
	}
	if v, _ := sent["top_p"].(float64); v != 0.42 {
		t.Fatalf("upstream body top_p = %v, want 0.42", sent["top_p"])
	}

	// Schema：model_invoke 声明 top_p；maxTokens 描述含 reasoning 说明。
	schema := env.Svc.Schema()
	for _, tool := range schema.Tools {
		if tool.Name != "model_invoke" {
			continue
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if props == nil {
			t.Fatal("model_invoke inputSchema.properties missing")
		}
		tp, _ := props["top_p"].(map[string]any)
		if tp == nil {
			t.Fatal("schema 缺 top_p 属性声明")
		}
		mt, _ := props["maxTokens"].(map[string]any)
		if mt == nil || !strings.Contains(toStr(mt["description"]), "reasoning") {
			t.Fatalf("maxTokens 描述缺 reasoning tokens 预算说明: %+v", mt)
		}
		return
	}
	t.Fatal("model_invoke tool missing from schema")
}

func toStr(v any) string {
	s, _ := v.(string)
	return s
}
