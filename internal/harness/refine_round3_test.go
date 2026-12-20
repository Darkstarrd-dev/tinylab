package harness

// 三轮黑盒精修回归测试：
//   P1  Qoder 桥接 200 外壳包 403/10605 归一化（SSE 信封流根因形态）
//   P2-1 所有错误路径的真实 lastError 同步回写内存 Trace 记录
//   P2-2 超时特征兜底（ctx 到期 / 耗时达期限 / 绝对下限）稳定输出 timeout
//   P3  buildCommit 构建标识暴露于自发现入口

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// qoderInnerErr 构造黑盒实测的 Qoder 排队错误内层对象
// （code 10605 / isQueued / queueType p4 / retryAfterSeconds 60）。
func qoderInnerErr(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"code":              "10605",
		"message":           "service busy, please retry later",
		"isQueued":          true,
		"queueType":         "p4",
		"retryAfterSeconds": 60,
		"serviceAvailable":  true,
	}
}

// TestQoderSSEErrorEnvelopeNormalization 三轮黑盒 P1 根因回归：
// Qoder 加密端点对非流式客户端原样透传 SSE 信封流（data: 帧，永不以
// { 开头），e1da390 的 JSON 嗅探整体绕过。按真实字节形态构造四类
// SSE 体 + Retry-After 头兜底，验证归一化命中/否决与 Trace 改判。
func TestQoderSSEErrorEnvelopeNormalization(t *testing.T) {
	inner := qoderInnerErr(t)
	innerMsg, err := json.Marshal(inner)
	if err != nil {
		t.Fatalf("marshal inner: %v", err)
	}

	// 形态 A：Qoder 信封帧（statusCodeValue 403 + body 内层错误 JSON 字符串，
	// message 再嵌一层转义 JSON——黑盒实测的双层转义形态）。
	frameA, _ := json.Marshal(map[string]any{"code": "403", "message": string(innerMsg)})
	envA, _ := json.Marshal(map[string]any{
		"headers":         map[string]any{"content-type": "application/json"},
		"body":            string(frameA),
		"statusCodeValue": 403,
		"statusCode":      "Forbidden",
	})
	bodyA := "event: error\n" + "data:" + string(envA) + "\n\ndata: [DONE]\n"

	// 形态 B：普通 SSE 错误帧（无信封包装）。
	frameB, _ := json.Marshal(map[string]any{"code": "403", "message": string(innerMsg)})
	bodyB := "data:" + string(frameB) + "\n\ndata: [DONE]\n"

	// 形态 C：非法 JSON（桥接层 Go map 渲染拼接，message 内层引号未转义）。
	bodyC := "data:{\"code\":403,\"message\":map[code:10605 isQueued:true queueType:p4 retryAfterSeconds:60]}\n"

	// 形态 D（否决对照）：成功 SSE 流——信封内层是标准 OpenAI chunk。
	envD, _ := json.Marshal(map[string]any{
		"headers":         map[string]any{},
		"body":            `{"choices":[{"delta":{"content":"hi"}}]}`,
		"statusCodeValue": 200,
		"statusCode":      "OK",
	})
	bodyD := "data:" + string(envD) + "\n\ndata: [DONE]\n"

	// 形态 E（头兜底）：错误帧体无 retry 字段，Retry-After 响应头携带 60。
	frameE, _ := json.Marshal(map[string]any{"code": "403", "message": "service busy"})
	bodyE := "data:" + string(frameE) + "\n"

	cases := []struct {
		name        string
		body        string
		headers     http.Header
		wantHit     bool
		wantRetry   int64
		wantQueued  bool
		wantRetrybl bool
	}{
		{name: "envelope-403-nested", body: bodyA, wantHit: true, wantRetry: 60, wantQueued: true, wantRetrybl: true},
		{name: "plain-error-frame", body: bodyB, wantHit: true, wantRetry: 60, wantQueued: true, wantRetrybl: true},
		{name: "malformed-go-map", body: bodyC, wantHit: true, wantRetry: 60, wantQueued: true, wantRetrybl: true},
		{name: "success-stream-veto", body: bodyD, wantHit: false},
		{name: "retry-after-header", body: bodyE, headers: http.Header{"Retry-After": []string{"60"}}, wantHit: true, wantRetry: 60, wantRetrybl: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, testEnvOpts{FakeProxy: true})
			env.Fake.respStatus = http.StatusOK
			env.Fake.contentType = "text/event-stream"
			env.Fake.respBody = c.body
			if c.headers != nil {
				env.Fake.respHeaders = c.headers
			}
			res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 5})
			if !c.wantHit {
				if apiErr != nil {
					t.Fatalf("want success, got error: %v (code=%s)", apiErr, apiErr.Code)
				}
				if res == nil || res.Status != http.StatusOK {
					t.Fatalf("want status 200, got %+v", res)
				}
				return
			}
			if apiErr == nil {
				t.Fatal("want error, got success")
			}
			if apiErr.Code != ErrCodeUpstreamError {
				t.Fatalf("code = %q, want UPSTREAM_ERROR", apiErr.Code)
			}
			if apiErr.Retryable != c.wantRetrybl {
				t.Fatalf("retryable = %v, want %v", apiErr.Retryable, c.wantRetrybl)
			}
			dm, _ := apiErr.Details.(map[string]any)
			if dm == nil {
				t.Fatal("details missing")
			}
			if got, _ := dm["retryAfterSec"].(int64); got != c.wantRetry {
				t.Fatalf("retryAfterSec = %v, want %d", dm["retryAfterSec"], c.wantRetry)
			}
			if tid, _ := dm["traceId"].(string); tid == "" {
				t.Fatal("details.traceId empty")
			}
			if b, _ := dm["body"].(string); !strings.Contains(b, "403") {
				t.Fatalf("details.body missing 403 marker: %q", b)
			}
			// Trace 改判：内存记录 status=error + 归一化错误文案。
			traceID, _ := dm["traceId"].(string)
			got, apiErr := env.Svc.TraceGet(traceID, "structured")
			if apiErr != nil {
				t.Fatalf("trace_get: %v", apiErr)
			}
			data, _ := got.Data.(map[string]any)
			if st, _ := data["status"].(string); st != "error" {
				t.Fatalf("trace status = %q, want error", st)
			}
			if e, _ := data["error"].(string); !strings.Contains(e, "bridge error envelope") {
				t.Fatalf("trace error = %q, want bridge-envelope text", e)
			}
			// 形态 A/B/C 的排队信息应可从 details 判定（isQueued 无独立
			// 字段，retryable 已覆盖语义；retryAfter 字符串形态保留）。
			if c.wantQueued {
				if ra, _ := dm["retryAfter"].(string); ra != "60s" {
					t.Fatalf("details.retryAfter = %v, want 60s", dm["retryAfter"])
				}
			}
		})
	}
}

// TestRealLastErrorSyncsToTrace 三轮黑盒 P2-1：Invoke 失败路径凡提取出
// 非泛化真实 lastError（此处为 OpenCodeGo 式订阅终止 → auth_invalid），
// 统一 MarkError 回写内存 Trace 记录——trace_get 不再停留泛化终态标记。
func TestRealLastErrorSyncsToTrace(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	// 预置 Key 运行时状态错误（proxy 按 key 记录的真实错误形态）。
	st := env.Reg.GetKeyState("prov-test", "key-a")
	st.Lock()
	st.ModelErrors["gpt-4o"] = "subscription has ended on 2026-12-01"
	st.Unlock()
	// 上游 502 耗尽形态 → looksLikeExhaustion → enrich。
	env.Fake.respStatus = http.StatusBadGateway
	env.Fake.respBody = `{"error":{"message":"all keys exhausted"}}`

	_, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 5})
	if apiErr == nil {
		t.Fatal("expected error")
	}
	if apiErr.Code != ErrCodeUpstreamError {
		t.Fatalf("code = %q, want UPSTREAM_ERROR", apiErr.Code)
	}
	dm, _ := apiErr.Details.(map[string]any)
	lastError, _ := dm["lastError"].(string)
	if !strings.Contains(lastError, "subscription has ended") {
		t.Fatalf("details.lastError = %q, want subscription-ended text", lastError)
	}
	if cat, _ := dm["lastErrorCategory"].(string); cat != "auth_invalid" {
		t.Fatalf("lastErrorCategory = %q, want auth_invalid", cat)
	}
	traceID, _ := dm["traceId"].(string)
	got, apiErr := env.Svc.TraceGet(traceID, "structured")
	if apiErr != nil {
		t.Fatalf("trace_get: %v", apiErr)
	}
	data, _ := got.Data.(map[string]any)
	if e, _ := data["error"].(string); e != lastError {
		t.Fatalf("trace error = %q, want synced %q", e, lastError)
	}
	if st2, _ := data["status"].(string); st2 != "error" {
		t.Fatalf("trace status = %q, want error", st2)
	}
}

// TestTimeoutFeatureFallback 三轮黑盒 P2-2：超时错误未落入 ModelErrors
// 或 trace 记录时（ZCode 30s 超时外层 502 形态），以请求自身特征稳定
// 输出 lastError + lastErrorCategory: "timeout"。
func TestTimeoutFeatureFallback(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	p, _ := env.Reg.GetProvider("prov-test")

	cases := []struct {
		name        string
		status      int
		recs        []TraceRecord
		ctxTimedOut bool
		latencyMs   int64
		timeoutSec  int
		wantCat     string // "" = 不期望 lastError
		wantSubstr  string
	}{
		{
			name: "ctx-deadline-502", status: http.StatusBadGateway,
			ctxTimedOut: true, latencyMs: 30001, timeoutSec: 30,
			wantCat: "timeout", wantSubstr: "deadline exceeded",
		},
		{
			name: "latency-reaches-deadline", status: http.StatusBadGateway,
			latencyMs: 30001, timeoutSec: 30,
			wantCat: "timeout", wantSubstr: "reached the 30s request deadline",
		},
		{
			name: "absolute-floor-5xx", status: http.StatusBadGateway,
			latencyMs: 25000,
			wantCat:   "timeout", wantSubstr: "latency 25000ms",
		},
		{
			name: "fast-502-no-false-positive", status: http.StatusBadGateway,
			latencyMs: 500,
			wantCat:   "",
		},
		{
			name: "429-slow-no-timeout-floor", status: http.StatusTooManyRequests,
			latencyMs: 25000,
			wantCat:   "",
		},
		{
			name: "trace-timeout-text-wins", status: http.StatusBadGateway,
			recs:      []TraceRecord{{Error: "Post http://upstream: context deadline exceeded"}},
			latencyMs: 30001, timeoutSec: 30,
			wantCat: "timeout", wantSubstr: "context deadline exceeded",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			details := map[string]any{"status": c.status}
			env.Svc.enrichExhaustionDetails(details, p, "gpt-4o", c.recs, c.ctxTimedOut, c.latencyMs, c.timeoutSec)
			le, _ := details["lastError"].(string)
			cat, _ := details["lastErrorCategory"].(string)
			if c.wantCat == "" {
				if le != "" {
					t.Fatalf("lastError = %q, want empty (no false positive)", le)
				}
				return
			}
			if !strings.Contains(le, c.wantSubstr) {
				t.Fatalf("lastError = %q, want substring %q", le, c.wantSubstr)
			}
			if cat != c.wantCat {
				t.Fatalf("lastErrorCategory = %q, want %q", cat, c.wantCat)
			}
		})
	}
}

// TestBuildCommitField 三轮黑盒 P3：自发现入口暴露 buildCommit
// （VCS 短哈希；无戳构建为 "dev"）。
func TestBuildCommitField(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true})
	re := regexp.MustCompile(`^([0-9a-f]{7,40}|dev)$`)
	for _, path := range []string{"/.well-known/ai.json", "/api/harness"} {
		_, out := doHarnessRequest(t, env, http.MethodGet, path, nil, "")
		if ok, _ := out["ok"].(bool); !ok {
			t.Fatalf("%s: ok != true: %v", path, out)
		}
		data, _ := out["data"].(map[string]any)
		bc, _ := data["buildCommit"].(string)
		if !re.MatchString(bc) {
			t.Fatalf("%s: buildCommit = %q, want 7-40 hex chars or dev", path, bc)
		}
	}
}
