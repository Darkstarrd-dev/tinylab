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
