// review_final_test.go — 最终审核返工（be3596b 复核）回归测试：
//   - P2-3a：TraceCache.MarkError 与 Get()/List() 并发（-race 下验证
//     copy-on-write 替换指针消除了与 List 解锁后读指针的 Data Race）；
//   - P2-3b：InvokeStreamHTTP 透传 max_tokens/top_p snake 别名
//     （最终审核 P1-2：先归一再值拷贝，流式上游 body 不再丢参数）。
package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/usage"
)

// ---------------------------------------------------------------------------
// P2-3a：MarkError 与 Get/List 并发 race 测试
// ---------------------------------------------------------------------------

// TestTraceCacheMarkErrorConcurrentGetList 在 -race 下并发执行
// MarkError（写侧，多轮反复改写）与 Get/List（读侧，List 在解锁后
// 解引用记录指针——这正是修复前原地改写 *rec 的 Data Race 窗口）。
// 修复（copy-on-write 替换指针）后应无任何 race 报告；收尾断言
// MarkError 的最终改写对 Get 可见。
func TestTraceCacheMarkErrorConcurrentGetList(t *testing.T) {
	c := NewTraceCache(512, nil)
	const n = 24
	ids := make([]string, n)
	for i := range n {
		ids[i] = fmt.Sprintf("race-%02d", i)
		c.OnRequestRecord(usage.Entry{
			ID:        ids[i],
			Timestamp: time.Now(),
			Provider:  "race-provider",
			Model:     "gpt-4o",
			Status:    "success",
		}, "")
	}

	var wgReaders, wgWriters sync.WaitGroup
	stop := make(chan struct{})

	// 读侧：Get（值拷贝）+ List（解锁后解引用指针）。
	for range 4 {
		wgReaders.Add(1)
		go func() {
			defer wgReaders.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, id := range ids {
					if rec, ok := c.Get(id); ok {
						_ = rec.Status
						_ = rec.Error
						_ = rec.Model
					}
				}
				_ = c.List(TraceListFilter{Limit: 100, Provider: "race-provider"})
				_ = c.List(TraceListFilter{Limit: 10, Status: "error"})
			}
		}()
	}

	// 写侧：多轮 MarkError 反复改写同一批记录。
	const rounds = 60
	for g := range 2 {
		wgWriters.Add(1)
		go func(g int) {
			defer wgWriters.Done()
			for round := range rounds {
				for _, id := range ids {
					c.MarkError(id, fmt.Sprintf("bridge-error-%d-%d", g, round))
				}
			}
		}(g)
	}

	// 写侧（有限轮次）收敛后停读侧；读写并发窗口覆盖全部写轮次。
	wgWriters.Wait()
	close(stop)
	wgReaders.Wait()

	// 收尾确定性断言：最终一轮 MarkError 的文案对 Get 可见。
	c.MarkError(ids[0], "final-error-text")
	rec, ok := c.Get(ids[0])
	if !ok {
		t.Fatal("record vanished")
	}
	if rec.Status != "error" || rec.Error != "final-error-text" {
		t.Fatalf("final MarkError not visible: status=%q error=%q", rec.Status, rec.Error)
	}
	// 空 errText 只改状态不改文案。
	c.MarkError(ids[1], "")
	rec, _ = c.Get(ids[1])
	if rec.Status != "error" {
		t.Fatalf("empty errText should still set status=error, got %q", rec.Status)
	}
}

// ---------------------------------------------------------------------------
// P2-3b：InvokeStreamHTTP 别名参数透传
// ---------------------------------------------------------------------------

// TestInvokeStreamHTTPAliasParams 验证流式调用（stream:true）下
// max_tokens/top_p snake 别名经 normalizeInvokeRequest 合并后写入
// 上游请求体（最终审核 P1-2：修复前先值拷贝后归一，副本仍带未合并
// 别名，流式上游 body 丢失这两个参数）。
func TestInvokeStreamHTTPAliasParams(t *testing.T) {
	var capturedBody []byte
	var mu sync.Mutex
	captureUpstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		mu.Lock()
		capturedBody = body
		mu.Unlock()
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	env := newTestEnv(t, testEnvOpts{
		WithRealProxy:   true,
		UpstreamHandler: captureUpstream,
		Providers:       []config.Provider{mmProvider()},
	})

	reqBody := `{
		"providerId":"mm","modelId":"gpt-4o","prompt":"hi","stream":true,
		"max_tokens":128,"top_p":0.9,"temperature":0.4,"seed":7
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/harness/invoke", strings.NewReader(reqBody))
	req.Host = "127.0.0.1:20128"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	env.Svc.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("stream invoke status = %d body = %s", w.Code, w.Body.String())
	}

	mu.Lock()
	body := append([]byte(nil), capturedBody...)
	mu.Unlock()
	if len(body) == 0 {
		t.Fatal("upstream captured no request body")
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("upstream body not JSON: %s", body)
	}
	if v, _ := parsed["max_tokens"].(float64); v != 128 {
		t.Fatalf("stream body max_tokens = %v (raw: %s)", parsed["max_tokens"], body)
	}
	if v, _ := parsed["top_p"].(float64); v != 0.9 {
		t.Fatalf("stream body top_p = %v (raw: %s)", parsed["top_p"], body)
	}
	if v, _ := parsed["temperature"].(float64); v != 0.4 {
		t.Fatalf("stream body temperature = %v", parsed["temperature"])
	}
	if v, _ := parsed["seed"].(float64); v != 7 {
		t.Fatalf("stream body seed = %v", parsed["seed"])
	}
	if s, _ := parsed["stream"].(bool); !s {
		t.Fatal("stream flag not set in upstream body")
	}
}
