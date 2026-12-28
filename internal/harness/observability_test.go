package harness

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/usage"
)

func TestHarnessObservability_ToolsResourcesAndRedlines(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	const secretKey = "sk-key-A-secret-value-0001" // matches testEnv Key A if present; we also check a custom disk secret
	tracesDir := t.TempDir()
	env.Real.SetRequestLogDir(tracesDir)
	env.Real.SetLogRequestsProvider(func() bool { return true })
	// Simulate local debugging mode with redactSensitive=false!
	env.Real.SetRedactSensitiveProvider(func() bool { return false })

	// Populate a multi-attempt memory trace + a disk-only unredacted trace.
	now := time.Now()
	env.Svc.Traces().OnRequestRecord(usage.Entry{
		ID:          "tr-multi-1",
		Timestamp:   now.Add(-2 * time.Minute),
		Provider:    "Test Provider",
		ProviderID:  "prov-test",
		Model:       "gpt-4o",
		KeyID:       "k-a",
		KeyName:     "Key A",
		Status:      "error",
		RespStatus:  429,
		LatencyMs:   120,
		Error:       "rate limit exceeded",
		Decision:    "429 backoff 1s",
		SessionKey:  "sess-alpha",
		Source:      "playground",
		Provenance:  "pg:chat",
		ReqPayload:  json.RawMessage(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
		RespPayload: json.RawMessage(`{"error":{"message":"rate limit"}}`),
	}, "")
	env.Svc.Traces().OnRequestRecord(usage.Entry{
		ID:              "tr-multi-1",
		Timestamp:       now.Add(-90 * time.Second),
		Provider:        "Test Provider",
		ProviderID:      "prov-test",
		Model:           "gpt-4o",
		KeyID:           "k-b",
		KeyName:         "Key B",
		Status:          "success",
		RespStatus:      200,
		LatencyMs:       450,
		TTFTMs:          80,
		InputTokens:     20,
		OutputTokens:    10,
		ReasoningTokens: 4,
		ContentTokens:   6,
		Decision:        "success",
		SessionKey:      "sess-alpha",
		Source:          "playground",
		Provenance:      "pg:chat",
		RespPayload:     json.RawMessage(`"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think \"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"hello world\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"`),
	}, "")

	// Write a disk trace that mimics local redactSensitive=false (plaintext Cookie/Set-Cookie/API key).
	const diskCookie = "sid=raw-disk-cookie-secret-999"
	const diskCSRF = "csrf-disk-secret-888"
	const diskSetCookie = "refresh=raw-disk-setcookie-777; HttpOnly"
	const diskKey = envTestKeyAPlaceholder
	_ = diskKey
	// Grab actual configured Key A plaintext from env.Reg to test key scrubbing.
	cfg := env.Reg.Config()
	realKeyA := ""
	if len(cfg.Providers) > 0 && len(cfg.Providers[0].Keys) > 0 {
		realKeyA = cfg.Providers[0].Keys[0].Key
	}
	if realKeyA == "" {
		realKeyA = secretKey
	}

	reqDir := filepath.Join(tracesDir, "req")
	if err := os.MkdirAll(reqDir, 0755); err != nil {
		t.Fatalf("mkdir req dir: %v", err)
	}
	dateStr := now.Format("20060102")
	idxLine, _ := json.Marshal(map[string]any{
		"type":       "index",
		"ts":         now.Add(-3 * time.Minute).Format(time.RFC3339Nano),
		"reqID":      "tr-disk-unredacted",
		"providerId": "prov-test",
		"provider":   "Test Provider",
		"model":      "gpt-4o",
		"status":     "error",
		"respStatus": 401,
		"latencyMs":  95,
		"session":    "sess-alpha",
		"error":      "invalid api key " + realKeyA,
	})
	if err := os.WriteFile(filepath.Join(tracesDir, "index-"+dateStr+".jsonl"), append(idxLine, '\n'), 0600); err != nil {
		t.Fatalf("write index: %v", err)
	}
	reqLine1, _ := json.Marshal(map[string]any{
		"type":  "request",
		"ts":    now.Add(-3 * time.Minute).Format(time.RFC3339Nano),
		"reqID": "tr-disk-unredacted",
		"reqHeaders": map[string][]string{
			"Authorization": {"Bearer " + realKeyA},
			"Cookie":        {diskCookie},
			"X-Csrf-Token":  {diskCSRF},
		},
		"reqBody": map[string]any{"prompt": "leaked " + realKeyA},
	})
	reqLine2, _ := json.Marshal(map[string]any{
		"type":        "attempt",
		"n":           1,
		"ts":          now.Add(-3 * time.Minute).Format(time.RFC3339Nano),
		"reqID":       "tr-disk-unredacted",
		"providerId":  "prov-test",
		"provider":    "Test Provider",
		"model":       "gpt-4o",
		"status":      "error",
		"respStatus":  401,
		"latencyMs":   95,
		"error":       "auth failed for " + realKeyA,
		"respHeaders": map[string][]string{"Set-Cookie": {diskSetCookie}},
		"respBody":    map[string]any{"error": "bad key " + realKeyA},
	})
	if err := os.WriteFile(filepath.Join(reqDir, "tr-disk-unredacted.jsonl"), append(append(reqLine1, '\n'), append(reqLine2, '\n')...), 0600); err != nil {
		t.Fatalf("write req file: %v", err)
	}

	// 1. monitor_snapshot: NEVER leaks redactSensitive or host tracesDir.
	w, snapEnv := doHarnessRequest(t, env, http.MethodGet, "/api/harness/monitor/snapshot?includePlayground=true", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("monitor/snapshot = %d: %s", w.Code, w.Body.String())
	}
	rawSnap := w.Body.String()
	if strings.Contains(rawSnap, "redactSensitive") || strings.Contains(rawSnap, tracesDir) {
		t.Fatalf("HARNESS REDLINE: monitor/snapshot leaked redactSensitive or host logDir: %s", rawSnap)
	}
	snapData := snapEnv["data"].(map[string]any)
	tc := snapData["traceConfig"].(map[string]any)
	if _, has := tc["redactSensitive"]; has {
		t.Fatal("monitor_snapshot.traceConfig must never include redactSensitive")
	}

	// 2. trace_dates: lists today's disk file, NEVER leaks redactSensitive or tracesDir.
	wDates, datesEnv := doHarnessRequest(t, env, http.MethodGet, "/api/harness/traces/dates", nil, "")
	if wDates.Code != http.StatusOK {
		t.Fatalf("traces/dates = %d: %s", wDates.Code, wDates.Body.String())
	}
	if strings.Contains(wDates.Body.String(), "redactSensitive") || strings.Contains(wDates.Body.String(), tracesDir) {
		t.Fatalf("HARNESS REDLINE: traces/dates leaked redactSensitive or logDir: %s", wDates.Body.String())
	}
	datesData := datesEnv["data"].(map[string]any)
	datesList := datesData["dates"].([]any)
	if len(datesList) != 1 {
		t.Fatalf("expected 1 trace date, got %v", datesList)
	}

	// 3. trace_get on multi-attempt memory trace: returns attempts[] AND folded SSE summary!
	wMulti, multiEnv := doHarnessRequest(t, env, http.MethodGet, "/api/harness/traces/tr-multi-1?bodyView=preview", nil, "")
	if wMulti.Code != http.StatusOK {
		t.Fatalf("traces/tr-multi-1 = %d: %s", wMulti.Code, wMulti.Body.String())
	}
	multiData := multiEnv["data"].(map[string]any)["data"].(map[string]any)
	if int(multiData["attemptCount"].(float64)) != 2 {
		t.Fatalf("attemptCount = %v, want 2", multiData["attemptCount"])
	}
	respSummary, _ := multiData["respPayload"].(map[string]any)
	if respSummary == nil || respSummary["kind"] != "sse_summary" || respSummary["assistantText"] != "hello world" {
		t.Fatalf("expected folded sse_summary, got %v", multiData["respPayload"])
	}

	// 4. HARNESS REDLINE on unredacted disk trace: structured + raw-jsonl MUST redact EVERY secret!
	for _, urlPath := range []string{
		"/api/harness/traces/tr-disk-unredacted?includeHeaders=true",
		"/api/harness/traces/tr-disk-unredacted?format=raw-jsonl",
		"/api/harness/traces/tr-disk-unredacted?format=otlp-lite",
	} {
		wDisk, _ := doHarnessRequest(t, env, http.MethodGet, urlPath, nil, "")
		if wDisk.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", urlPath, wDisk.Code, wDisk.Body.String())
		}
		body := wDisk.Body.String()
		for _, forbidden := range []string{realKeyA, diskCookie, diskCSRF, diskSetCookie} {
			if forbidden != "" && strings.Contains(body, forbidden) {
				t.Fatalf("HARNESS REDLINE VIOLATION on %s: leaked %q in body: %s", urlPath, forbidden, body)
			}
		}
	}

	// 5. trace_diagnose: clusters disk/memory errors and redacts secrets.
	wDiag, diagEnv := doHarnessRequest(t, env, http.MethodGet, "/api/harness/traces/diagnose?date="+dateStr, nil, "")
	if wDiag.Code != http.StatusOK {
		t.Fatalf("traces/diagnose = %d: %s", wDiag.Code, wDiag.Body.String())
	}
	if strings.Contains(wDiag.Body.String(), realKeyA) {
		t.Fatal("HARNESS REDLINE VIOLATION: trace_diagnose leaked API key")
	}
	diagData := diagEnv["data"].(map[string]any)
	clusters := diagData["errorClusters"].([]any)
	if len(clusters) == 0 {
		t.Fatalf("expected error clusters in trace_diagnose, got %v", diagData)
	}

	// 6. trace_session: reconstructs chronological timeline across memory + disk for sess-alpha.
	wSess, sessEnv := doHarnessRequest(t, env, http.MethodGet, "/api/harness/traces/sessions/sess-alpha?date="+dateStr, nil, "")
	if wSess.Code != http.StatusOK {
		t.Fatalf("traces/sessions/sess-alpha = %d: %s", wSess.Code, wSess.Body.String())
	}
	if strings.Contains(wSess.Body.String(), realKeyA) {
		t.Fatal("HARNESS REDLINE VIOLATION: trace_session leaked API key")
	}
	sessData := sessEnv["data"].(map[string]any)
	if int(sessData["requestCount"].(float64)) != 2 {
		t.Fatalf("session requestCount = %v, want 2 (1 disk + 1 memory)", sessData["requestCount"])
	}

	// 7. New MCP resources are all readable via ReadResource.
	for _, uri := range []string{
		"tinylab://monitor/snapshot",
		"tinylab://monitor/inflight",
		"tinylab://traces/dates",
		"tinylab://traces/errors",
		"tinylab://traces/recent",
		"tinylab://traces/tr-disk-unredacted",
	} {
		text, apiErr := env.Svc.ReadResource(uri)
		if apiErr != nil {
			t.Fatalf("ReadResource(%s) error: %v", uri, apiErr)
		}
		if strings.Contains(text, "redactSensitive") || strings.Contains(text, realKeyA) || strings.Contains(text, diskCookie) {
			t.Fatalf("HARNESS REDLINE VIOLATION on resource %s: %s", uri, text)
		}
	}

	// 8. Schema does not mention redactSensitive.
	wSchema, _ := doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "")
	if strings.Contains(wSchema.Body.String(), "redactSensitive") {
		t.Fatal("schema must never expose redactSensitive")
	}
}

func TestTraceCache_GetFromDisk_RestoresKeyAndUpstreamURL(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	tracesDir := t.TempDir()
	env.Real.SetRequestLogDir(tracesDir)
	env.Real.SetLogRequestsProvider(func() bool { return true })

	// 模拟真实 request_log.go 落盘格式（request 行含 upstreamURLBase，attempt 行含 key 与 upstreamURL）
	reqDir := filepath.Join(tracesDir, "req")
	if err := os.MkdirAll(reqDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reqLines := strings.Join([]string{
		`{"type":"request","ts":"2026-12-28T10:00:00Z","reqID":"tr-disk-fields","providerId":"prov-a","provider":"Alpha","model":"gpt-4o","upstreamURLBase":"https://api.example.com/v1/chat/completions","reqBody":{"hello":"world"}}`,
		`{"type":"attempt","ts":"2026-12-28T10:00:01Z","reqID":"tr-disk-fields","n":1,"providerId":"prov-a","provider":"Alpha","model":"gpt-4o","key":"key-a1","keyName":"KeyA1","upstreamURL":"https://api.example.com/v1/chat/completions","status":"success","respStatus":200,"latencyMs":88}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(reqDir, "tr-disk-fields.jsonl"), []byte(reqLines), 0o644); err != nil {
		t.Fatal(err)
	}

	rec, rawLines, ok := env.Svc.Traces().GetFromDisk("tr-disk-fields")
	if !ok {
		t.Fatal("GetFromDisk returned ok=false")
	}
	if len(rawLines) != 2 {
		t.Fatalf("rawLines len = %d, want 2", len(rawLines))
	}
	if rec.KeyID != "key-a1" {
		t.Fatalf("rec.KeyID = %q, want key-a1", rec.KeyID)
	}
	if rec.UpstreamURL != "https://api.example.com/v1/chat/completions" {
		t.Fatalf("rec.UpstreamURL = %q, want upstream URL", rec.UpstreamURL)
	}
	if len(rec.Attempts) != 1 || rec.Attempts[0].KeyID != "key-a1" || rec.Attempts[0].UpstreamURL == "" {
		t.Fatalf("attempt fields not restored: %+v", rec.Attempts)
	}

	// 同时核对 uiPageSpecs 中 logReader 已从 utility 迁至 endpoint
	var foundEndpointLR, foundUtilityLR bool
	for _, p := range uiPageSpecs {
		for _, sp := range p.SubPages {
			if p.ID == "endpoint" && sp == "logReader" {
				foundEndpointLR = true
			}
			if p.ID == "utility" && sp == "logReader" {
				foundUtilityLR = true
			}
		}
	}
	if !foundEndpointLR || foundUtilityLR {
		t.Fatalf("uiPageSpecs mismatch: endpoint.logReader=%v utility.logReader=%v", foundEndpointLR, foundUtilityLR)
	}
}

const envTestKeyAPlaceholder = "placeholder"
