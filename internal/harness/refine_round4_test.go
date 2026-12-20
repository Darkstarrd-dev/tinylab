package harness

// 四轮黑盒微修回归测试：Qoder 多层嵌套信封的 retry 提示宽松提取。
//
// 真实形态（黑盒实测）：外层 SSE data 帧 → 信封 {headers, body:<内层
// JSON 字符串>, statusCodeValue:403} → 内层 {code:"403", message,
// data:{code:"10605", isQueued:true, subCode:"RESOURCE_LIMIT",
// retryAfterSeconds:60, waitTime:60}}——retry 提示嵌套在**非 message
// 对象**（data）里且带多层转义引号，结构化逐层提取（每层顶层键 +
// message/msg/error.message 字符串）触达不到，命中 UPSTREAM_ERROR 但
// retryable=false 且 details 缺 retryAfterSec。修复：命中后对原始体
// 全文做反斜杠剥离正则宽松补漏（applyLenientRetryHints）。

import (
	"encoding/json"
	"net/http"
	"testing"
)

// buildQoderNestedSSE 按三层嵌套转义真实形态构造 SSE 错误体：
// 信封(body=内层 JSON 字符串) → 内层(message + data 对象) → data 内
// 携带全部 retry 提示键。
func buildQoderNestedSSE(t *testing.T, retryAfterSec, waitTime int) string {
	t.Helper()
	// 第 3 层（最内层 data 对象）：retry 提示键全在这里。
	inner3 := map[string]any{
		"code":              "10605",
		"isQueued":          true,
		"subCode":           "RESOURCE_LIMIT",
		"retryAfterSeconds": retryAfterSec,
		"waitTime":          waitTime,
		"serviceAvailable":  true,
	}
	// 第 2 层：code 403 + message + data 对象（非 message 字符串——
	// 结构化提取的触达盲区）。
	inner2, err := json.Marshal(map[string]any{
		"code":    "403",
		"message": "service limited, please retry",
		"data":    inner3,
	})
	if err != nil {
		t.Fatalf("marshal inner2: %v", err)
	}
	// 第 1 层：SSE 信封帧（body 为第 2 层的 JSON 字符串——第二层转义）。
	env, err := json.Marshal(map[string]any{
		"headers":         map[string]any{"content-type": "application/json"},
		"body":            string(inner2),
		"statusCodeValue": 403,
		"statusCode":      "Forbidden",
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return "event: error\n" + "data:" + string(env) + "\n\ndata: [DONE]\n"
}

// TestQoderNestedEnvelopeRetryHints 四轮微修：三层嵌套转义信封的
// retryAfterSec/waitTime/subCode 宽松提取 + retryable 判定。
func TestQoderNestedEnvelopeRetryHints(t *testing.T) {
	cases := []struct {
		name           string
		body           string
		wantRetryAfter int64
	}{
		{
			// 真实形态：retryAfterSeconds=60 与 waitTime=60 并存，
			// 优先取 retryAfter 系。
			name:           "three-layer-nested-real-form",
			body:           buildQoderNestedSSE(t, 60, 60),
			wantRetryAfter: 60,
		},
		{
			// 优先级证明：retryAfterSeconds(75) > waitTime(30)。
			name:           "retry-after-beats-wait-time",
			body:           buildQoderNestedSSE(t, 75, 30),
			wantRetryAfter: 75,
		},
		{
			// 非引号键值 + Go map 渲染 + 仅 waitTime（兜底路径）：
			// waitTime=60 → retryAfterSec=60。
			name: "gomap-unquoted-waittime-fallback",
			body: "data:{\"code\":403,\"message\":map[code:10605 isQueued=true " +
				"subCode=RESOURCE_LIMIT waitTime=60]}\n",
			wantRetryAfter: 60,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t, testEnvOpts{FakeProxy: true})
			env.Fake.respStatus = http.StatusOK
			env.Fake.contentType = "text/event-stream"
			env.Fake.respBody = c.body

			res, apiErr := env.Svc.Invoke(&InvokeRequest{Model: "tp/gpt-4o", TimeoutSec: 5})
			if apiErr == nil {
				t.Fatal("want error, got success")
			}
			if res != nil && res.Status != http.StatusOK {
				t.Fatalf("outer status = %d, want 200（外壳归一不改外层状态）", res.Status)
			}
			if apiErr.Code != ErrCodeUpstreamError {
				t.Fatalf("code = %q, want UPSTREAM_ERROR", apiErr.Code)
			}
			// 核心断言：retryable=true + details.retryAfterSec 透出。
			if !apiErr.Retryable {
				t.Fatal("retryable = false, want true（嵌套 data 对象的 retry 提示未提取到）")
			}
			dm, _ := apiErr.Details.(map[string]any)
			if dm == nil {
				t.Fatal("details missing")
			}
			if got, _ := dm["retryAfterSec"].(int64); got != c.wantRetryAfter {
				t.Fatalf("retryAfterSec = %v, want %d", dm["retryAfterSec"], c.wantRetryAfter)
			}
			if ra, _ := dm["retryAfter"].(string); ra == "" {
				t.Fatalf("details.retryAfter missing: %v", dm)
			}
			if sc, _ := dm["subCode"].(string); sc != "RESOURCE_LIMIT" {
				t.Fatalf("details.subCode = %q, want RESOURCE_LIMIT", sc)
			}
			if tid, _ := dm["traceId"].(string); tid == "" {
				t.Fatal("details.traceId empty")
			}
			// Trace 同步改判 error（既有路径回归保障）。
			got, apiErr := env.Svc.TraceGet(dm["traceId"].(string), "structured")
			if apiErr != nil {
				t.Fatalf("trace_get: %v", apiErr)
			}
			data, _ := got.Data.(map[string]any)
			if st, _ := data["status"].(string); st != "error" {
				t.Fatalf("trace status = %q, want error", st)
			}
		})
	}
}
