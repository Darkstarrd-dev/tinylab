package trace

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/usage"
)

func TestTraceIndex_DedupDefaultAndDatesUniqueCount(t *testing.T) {
	tracesDir, r := setupTraceTest(t)
	writeIndexFile(t, tracesDir, "20261225", []string{
		mustJSON(map[string]any{"type": "index", "ts": "2026-12-25T10:00:01Z", "reqID": "req-multi", "model": "gpt-4", "status": "error", "attempts": 1, "error": "429"}),
		mustJSON(map[string]any{"type": "index", "ts": "2026-12-25T10:00:02Z", "reqID": "req-multi", "model": "gpt-4", "status": "success", "attempts": 2}),
		mustJSON(map[string]any{"type": "index", "ts": "2026-12-25T10:00:03Z", "reqID": "req-single", "model": "gpt-4", "status": "success", "attempts": 1}),
	})

	// 1. Default getIndex deduplicates by reqID (keeps latest attempt).
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/traces/index?date=20261225", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /index = %d: %s", rr.Code, rr.Body.String())
	}
	var idxResp struct {
		Lines []map[string]any `json:"lines"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &idxResp); err != nil {
		t.Fatalf("decode index: %v", err)
	}
	if idxResp.Total != 2 || len(idxResp.Lines) != 2 {
		t.Fatalf("dedup=true expected 2 unique requests, got total=%d len=%d", idxResp.Total, len(idxResp.Lines))
	}
	// Newest-first: req-single then req-multi (with final status=success, attempts=2).
	if idxResp.Lines[0]["reqID"] != "req-single" || idxResp.Lines[1]["reqID"] != "req-multi" {
		t.Fatalf("unexpected order: %v", idxResp.Lines)
	}
	if idxResp.Lines[1]["status"] != "success" {
		t.Fatalf("expected req-multi final status=success, got %v", idxResp.Lines[1]["status"])
	}

	// 2. dedup=false returns all 3 attempt lines.
	rrAll := httptest.NewRecorder()
	r.ServeHTTP(rrAll, httptest.NewRequest(http.MethodGet, "/api/traces/index?date=20261225&dedup=false", nil))
	var idxAll struct {
		Lines []map[string]any `json:"lines"`
		Total int              `json:"total"`
	}
	_ = json.Unmarshal(rrAll.Body.Bytes(), &idxAll)
	if idxAll.Total != 3 || len(idxAll.Lines) != 3 {
		t.Fatalf("dedup=false expected 3 lines, got total=%d len=%d", idxAll.Total, len(idxAll.Lines))
	}

	// 3. getDates reports unique count=2 AND lineCount=3.
	rrDates := httptest.NewRecorder()
	r.ServeHTTP(rrDates, httptest.NewRequest(http.MethodGet, "/api/traces/dates", nil))
	var datesResp struct {
		Dates []struct {
			Date      string `json:"date"`
			Count     int    `json:"count"`
			LineCount int    `json:"lineCount"`
		} `json:"dates"`
	}
	_ = json.Unmarshal(rrDates.Body.Bytes(), &datesResp)
	if len(datesResp.Dates) != 1 || datesResp.Dates[0].Count != 2 || datesResp.Dates[0].LineCount != 3 {
		t.Fatalf("unexpected dates info: %+v", datesResp.Dates)
	}
}

func TestTraceReq_RedactSensitiveToggle(t *testing.T) {
	tracesDir := t.TempDir()
	ph := proxy.New(nil, nil, nil, usage.New(100), usage.NewQuotaTracker(), console.New(100), 0)
	ph.SetRequestLogDir(tracesDir)
	const secretKey = "sk-plaintext-debug-key-9876"
	cfg := &config.Config{Providers: []config.Provider{{
		ID: "p1", Name: "Prov1", IsActive: true,
		Keys: []config.Key{{ID: "k1", Name: "K1", Key: secretKey, IsActive: true}},
	}}}
	var redact atomic.Bool
	redact.Store(true)
	deps := &apibase.Deps{
		ProxyHandler:    ph,
		Logger:          console.New(100),
		Reg:             registry.New(cfg),
		RedactSensitive: &redact,
	}
	h := NewHandler(deps)
	r := chi.NewRouter()
	r.Route("/api/traces", h.Register)

	writeReqFile(t, tracesDir, "req-redact", []string{
		mustJSON(map[string]any{
			"type":  "request",
			"ts":    "2026-12-25T10:00:00Z",
			"reqID": "req-redact",
			"reqHeaders": map[string][]string{
				"Authorization": {"Bearer " + secretKey},
				"Cookie":        {"sid=raw-cookie-val; theme=dark"},
				"X-Csrf-Token":  {"csrf-raw-123"},
			},
			"reqBody": map[string]any{"note": "contains " + secretKey},
		}),
	})

	// When RedactSensitive=true: all secrets masked.
	rrOn := httptest.NewRecorder()
	r.ServeHTTP(rrOn, httptest.NewRequest(http.MethodGet, "/api/traces/req/req-redact", nil))
	bodyOn := rrOn.Body.String()
	if strings.Contains(bodyOn, secretKey) || strings.Contains(bodyOn, "raw-cookie-val") || strings.Contains(bodyOn, "csrf-raw-123") {
		t.Fatalf("redactSensitive=true leaked secret: %s", bodyOn)
	}

	// When RedactSensitive=false (local debugging): plaintext preserved for Log Reader.
	redact.Store(false)
	rrOff := httptest.NewRecorder()
	r.ServeHTTP(rrOff, httptest.NewRequest(http.MethodGet, "/api/traces/req/req-redact", nil))
	bodyOff := rrOff.Body.String()
	if !strings.Contains(bodyOff, secretKey) || !strings.Contains(bodyOff, "raw-cookie-val") || !strings.Contains(bodyOff, "csrf-raw-123") {
		t.Fatalf("redactSensitive=false should preserve raw debug secrets, got: %s", bodyOff)
	}
}

func TestTraceReq_Over1MiBLineSucceeds(t *testing.T) {
	tracesDir, r := setupTraceTest(t)
	// 单行 > 1 MiB（例如 1.5 MiB）在放宽 maxTraceLineBytes 至 8 MiB 后必须 200 读取，不再报 ErrTooLong/500
	bigText := strings.Repeat("a", (3<<20)/2)
	writeReqFile(t, tracesDir, "req-big-line", []string{
		mustJSON(map[string]any{
			"type":    "request",
			"ts":      "2026-12-28T10:00:00Z",
			"reqID":   "req-big-line",
			"reqBody": map[string]any{"content": bigText},
		}),
	})

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/traces/req/req-big-line", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for 1.5 MiB line, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ReqID string           `json:"reqID"`
		Lines []map[string]any `json:"lines"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.ReqID != "req-big-line" || len(resp.Lines) != 1 {
		t.Fatalf("unexpected response: reqID=%q lines=%d", resp.ReqID, len(resp.Lines))
	}
}

func TestTraceDates_EmptyArrayAndCacheInvalidation(t *testing.T) {
	tracesDir, r := setupTraceTest(t)

	// 1. 空目录必须序列化为 {"dates":[]} 而非 {"dates":null}
	rrEmpty := httptest.NewRecorder()
	r.ServeHTTP(rrEmpty, httptest.NewRequest(http.MethodGet, "/api/traces/dates", nil))
	if rrEmpty.Code != http.StatusOK {
		t.Fatalf("GET /dates empty = %d", rrEmpty.Code)
	}
	if strings.Contains(rrEmpty.Body.String(), `"dates":null`) {
		t.Fatalf("empty traces dir returned dates:null: %s", rrEmpty.Body.String())
	}

	// 2. 写入 1 条记录 -> 命中统计；追加第 2 条记录 -> 文件元信息变化后缓存失效返回新计数
	writeIndexFile(t, tracesDir, "20261228", []string{
		mustJSON(map[string]any{"type": "index", "ts": "2026-12-28T10:00:00Z", "reqID": "r1", "status": "success"}),
	})
	rr1 := httptest.NewRecorder()
	r.ServeHTTP(rr1, httptest.NewRequest(http.MethodGet, "/api/traces/dates", nil))
	var d1 struct {
		Dates []struct {
			Date  string `json:"date"`
			Count int    `json:"count"`
		} `json:"dates"`
	}
	_ = json.Unmarshal(rr1.Body.Bytes(), &d1)
	if len(d1.Dates) != 1 || d1.Dates[0].Count != 1 {
		t.Fatalf("first read got %+v, want count=1", d1.Dates)
	}

	writeIndexFile(t, tracesDir, "20261228", []string{
		mustJSON(map[string]any{"type": "index", "ts": "2026-12-28T10:00:00Z", "reqID": "r1", "status": "success"}),
		mustJSON(map[string]any{"type": "index", "ts": "2026-12-28T10:01:00Z", "reqID": "r2", "status": "success"}),
	})
	rr2 := httptest.NewRecorder()
	r.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/traces/dates", nil))
	var d2 struct {
		Dates []struct {
			Date  string `json:"date"`
			Count int    `json:"count"`
		} `json:"dates"`
	}
	_ = json.Unmarshal(rr2.Body.Bytes(), &d2)
	if len(d2.Dates) != 1 || d2.Dates[0].Count != 2 {
		t.Fatalf("second read after file update got %+v, want count=2", d2.Dates)
	}
}

func TestTraceIndex_RedactSearchSideChannelBlocked(t *testing.T) {
	tracesDir := t.TempDir()
	ph := proxy.New(nil, nil, nil, usage.New(100), usage.NewQuotaTracker(), console.New(100), 0)
	ph.SetRequestLogDir(tracesDir)
	const secretKey = "sk-sidechannel-secret-token-7777"
	cfg := &config.Config{Providers: []config.Provider{{
		ID: "p1", Name: "Prov1", IsActive: true,
		Keys: []config.Key{{ID: "k1", Name: "K1", Key: secretKey, IsActive: true}},
	}}}
	var redact atomic.Bool
	redact.Store(true)
	deps := &apibase.Deps{
		ProxyHandler:    ph,
		Logger:          console.New(100),
		Reg:             registry.New(cfg),
		RedactSensitive: &redact,
	}
	h := NewHandler(deps)
	r := chi.NewRouter()
	r.Route("/api/traces", h.Register)

	// 历史未脱敏索引行：error 字段含明文凭据
	writeIndexFile(t, tracesDir, "20261228", []string{
		mustJSON(map[string]any{
			"type":   "index",
			"ts":     "2026-12-28T10:00:00Z",
			"reqID":  "req-leak",
			"model":  "gpt-4",
			"status": "error",
			"error":  "upstream rejected " + secretKey,
		}),
	})

	// 1. redactSensitive=true 时，用敏感凭据子串搜索 q 必须无法命中（dedup=true 与 dedup=false 均阻止）
	for _, url := range []string{
		"/api/traces/index?date=20261228&q=sidechannel-secret",
		"/api/traces/index?date=20261228&dedup=false&q=sidechannel-secret",
	} {
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, url, nil))
		var resp struct {
			Total int `json:"total"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &resp)
		if resp.Total != 0 {
			t.Fatalf("side-channel leak on %s: got total=%d, want 0", url, resp.Total)
		}
	}

	// 2. 关闭本地脱敏后，本地调试允许搜索命中
	redact.Store(false)
	rrOff := httptest.NewRecorder()
	r.ServeHTTP(rrOff, httptest.NewRequest(http.MethodGet, "/api/traces/index?date=20261228&q=sidechannel-secret", nil))
	var respOff struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(rrOff.Body.Bytes(), &respOff)
	if respOff.Total != 1 {
		t.Fatalf("redactSensitive=false expected total=1, got %d", respOff.Total)
	}
}
