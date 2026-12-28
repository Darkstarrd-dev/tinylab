package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

type captureSink struct {
	mu      sync.Mutex
	entries []usage.Entry
}

func (s *captureSink) OnRequestRecord(e usage.Entry, _ string) {
	s.mu.Lock()
	s.entries = append(s.entries, e)
	s.mu.Unlock()
}

func (s *captureSink) last() (usage.Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) == 0 {
		return usage.Entry{}, false
	}
	return s.entries[len(s.entries)-1], true
}

func findEntryByID(rb *usage.RingBuffer, id string) (usage.Entry, bool) {
	for _, e := range rb.All() {
		if e.ID == id {
			return e, true
		}
	}
	return usage.Entry{}, false
}

func TestRedactSensitiveToggle_ProxyMemoryDiskAndHarnessRedline(t *testing.T) {
	const secretKey = "sk-super-secret-live-key-9999"
	const cookieVal = "session_id=topsecret-cookie-12345"
	const setCookieVal = "refresh_id=topsecret-setcookie-67890; HttpOnly"
	const csrfVal = "csrf-secret-token-xyz"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", setCookieVal)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"cmpl-1","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":12,"completion_tokens":4}}`))
	}))
	defer upstream.Close()

	runCase := func(redact bool) (usage.Entry, string, usage.Entry) {
		t.Helper()
		tracesDir := t.TempDir()
		cfg := config.DefaultConfig()
		cfg.Providers = []config.Provider{{
			ID:       "p1",
			Name:     "TestProv",
			Prefix:   "tp",
			BaseURL:  upstream.URL,
			APIType:  "openai-compatible",
			IsActive: true,
			Keys:     []config.Key{{ID: "k1", Name: "Key1", Key: secretKey, IsActive: true}},
			Models:   []config.ModelDef{{ID: "gpt-4"}},
		}}
		reg := registry.New(cfg)
		sel := rotation.New(reg, &cfg.Rotation)
		cr := combo.New(reg)
		rb := usage.New(50)
		qt := usage.NewQuotaTracker()
		logger := console.New(100)
		h := New(reg, sel, cr, rb, qt, logger, 10)
		h.SetDebugModeProvider(func() bool { return true })
		h.SetLogRequestsProvider(func() bool { return true })
		h.SetRedactSensitiveProvider(func() bool { return redact })
		h.SetRequestLogDir(tracesDir)
		sink := &captureSink{}
		h.SetTraceSink(sink)

		// Include a base64 data URI to verify media redaction ALWAYS runs even when redactSensitive=false.
		bigB64 := strings.Repeat("AAAA", 200)
		reqBody := `{"model":"tp/gpt-4","messages":[{"role":"user","content":[{"type":"text","text":"key=` + secretKey + `"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + bigB64 + `"}}]}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secretKey)
		req.Header.Set("Cookie", cookieVal)
		req.Header.Set("X-Csrf-Token", csrfVal)
		req.Header.Set("X-TinyLab-Provenance", "test:provenance-auto")

		rr := httptest.NewRecorder()
		h.ChatCompletions(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("proxy status = %d: %s", rr.Code, rr.Body.String())
		}
		h.FlushTraces()

		reqID := rr.Header().Get("X-TinyLab-Request-Id")
		if reqID == "" {
			t.Fatal("missing X-TinyLab-Request-Id")
		}
		ringEntry, ok := findEntryByID(rb, reqID)
		if !ok {
			t.Fatalf("ring entry missing for %s", reqID)
		}
		diskRaw, err := os.ReadFile(filepath.Join(tracesDir, "req", reqID+".jsonl"))
		if err != nil {
			t.Fatalf("read disk trace: %v", err)
		}
		sinkEntry, ok := sink.last()
		if !ok {
			t.Fatal("harness trace sink did not receive entry")
		}
		return ringEntry, string(diskRaw), sinkEntry
	}

	// Case A: redactSensitive = true (default)
	ringOn, diskOn, sinkOn := runCase(true)
	if ringOn.Provenance != "test:provenance-auto" {
		t.Fatalf("Provenance = %q, want test:provenance-auto", ringOn.Provenance)
	}
	if ringOn.ReqHeaders.Get("Cookie") != "******" || ringOn.ReqHeaders.Get("X-Csrf-Token") != "******" {
		t.Fatalf("redact=true ring reqHeaders leaked: %+v", ringOn.ReqHeaders)
	}
	if ringOn.RespHeaders.Get("Set-Cookie") != "******" {
		t.Fatalf("redact=true ring respHeaders Set-Cookie leaked: %+v", ringOn.RespHeaders)
	}
	if strings.Contains(diskOn, secretKey) || strings.Contains(diskOn, "topsecret-cookie") || strings.Contains(diskOn, "topsecret-setcookie") || strings.Contains(diskOn, csrfVal) {
		t.Fatalf("redact=true disk trace leaked secret: %s", diskOn)
	}
	if strings.Contains(string(ringOn.ReqPayload), strings.Repeat("AAAA", 100)) {
		t.Fatal("redact=true ring payload did not redact base64 image")
	}
	if sinkOn.ReqHeaders.Get("Cookie") != "******" {
		t.Fatalf("redact=true sink leaked Cookie: %+v", sinkOn.ReqHeaders)
	}

	// Case B: redactSensitive = false (local debugging)
	ringOff, diskOff, sinkOff := runCase(false)
	// Local ring & disk MUST keep raw Cookie/Set-Cookie/CSRF/API key for debugging:
	if ringOff.ReqHeaders.Get("Cookie") != cookieVal {
		t.Fatalf("redact=false ring Cookie = %q, want raw %q", ringOff.ReqHeaders.Get("Cookie"), cookieVal)
	}
	if ringOff.RespHeaders.Get("Set-Cookie") != setCookieVal {
		t.Fatalf("redact=false ring Set-Cookie = %q, want raw %q", ringOff.RespHeaders.Get("Set-Cookie"), setCookieVal)
	}
	if !strings.Contains(diskOff, secretKey) || !strings.Contains(diskOff, "topsecret-cookie") || !strings.Contains(diskOff, "topsecret-setcookie") || !strings.Contains(diskOff, csrfVal) {
		t.Fatalf("redact=false disk trace should keep raw debug secrets, got: %s", diskOff)
	}
	// Media base64 payload MUST STILL be redacted to prevent OOM/JSONL blowup:
	if strings.Contains(diskOff, strings.Repeat("AAAA", 100)) {
		t.Fatal("redact=false disk trace must still redact base64 media payloads")
	}
	// HARNESS REDLINE: TraceSink MUST STILL receive strictly redacted headers & body!
	if sinkOff.ReqHeaders.Get("Cookie") != "******" || sinkOff.ReqHeaders.Get("Authorization") != "Bearer ******" || sinkOff.ReqHeaders.Get("X-Csrf-Token") != "******" {
		t.Fatalf("HARNESS REDLINE VIOLATION: TraceSink leaked headers when redactSensitive=false: %+v", sinkOff.ReqHeaders)
	}
	if sinkOff.RespHeaders.Get("Set-Cookie") != "******" {
		t.Fatalf("HARNESS REDLINE VIOLATION: TraceSink leaked Set-Cookie when redactSensitive=false: %+v", sinkOff.RespHeaders)
	}
	if strings.Contains(string(sinkOff.ReqPayload), secretKey) {
		t.Fatalf("HARNESS REDLINE VIOLATION: TraceSink leaked API key in ReqPayload when redactSensitive=false: %s", string(sinkOff.ReqPayload))
	}
}

func TestSweepStaleEntries_IsolatesPlaygroundAndTraces(t *testing.T) {
	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	rb := usage.New(20)
	pgRB := usage.New(20)
	qt := usage.NewQuotaTracker()
	logger := console.New(50)
	h := New(reg, nil, nil, rb, qt, logger, 0)
	h.SetPgUsage(pgRB)

	staleTime := time.Now().Add(-15 * time.Minute)
	h.EntryTracker.Register(usage.Entry{ID: "stale-proxy", Timestamp: staleTime, Provider: "P1", Model: "m1", Status: "processing"})
	h.EntryTracker.Register(usage.Entry{ID: "stale-pg", Timestamp: staleTime, Provider: "P1", Model: "m1", Status: "processing", Source: "playground"})

	time.Sleep(5 * time.Millisecond)
	n := h.SweepStaleEntries(1 * time.Millisecond)
	if n != 2 {
		t.Fatalf("SweepStaleEntries = %d, want 2", n)
	}
	if _, ok := findEntryByID(rb, "stale-proxy"); !ok {
		t.Fatal("stale-proxy should land in main usageBuf")
	}
	if _, ok := findEntryByID(rb, "stale-pg"); ok {
		t.Fatal("stale-pg must NOT leak into main usageBuf")
	}
	if _, ok := findEntryByID(pgRB, "stale-pg"); !ok {
		t.Fatal("stale-pg should land in pgUsageBuf")
	}
}

func TestTraceMgmtCall_RealStatusAndMediaRedaction(t *testing.T) {
	tracesDir := t.TempDir()
	h := New(registry.New(config.DefaultConfig()), nil, nil, usage.New(10), usage.NewQuotaTracker(), console.New(50), 0)
	h.SetLogRequestsProvider(func() bool { return true })
	h.SetRequestLogDir(tracesDir)

	bigB64 := strings.Repeat("BBBB", 200)
	reqBody := []byte(`{"image":"data:image/png;base64,` + bigB64 + `"}`)
	h.TraceMgmtCall("probe", "Prov", "m1", http.MethodPost, "https://api.example.com/v1/models", "sk-mgmt-secret-1234", http.Header{"Content-Type": {"application/json"}}, reqBody, 500, http.Header{"Content-Type": {"application/json"}}, []byte(`{"error":"bad"}`), "upstream 500", 12)
	h.FlushTraces()

	date := time.Now().Format("20060102")
	idxRaw, err := os.ReadFile(filepath.Join(tracesDir, "index-"+date+".jsonl"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	var line map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(idxRaw), &line); err != nil {
		t.Fatalf("unmarshal index line: %v", err)
	}
	if line["status"] != "error" {
		t.Fatalf("TraceMgmtCall status = %v, want error", line["status"])
	}
	reqID, _ := line["reqID"].(string)
	reqRaw, err := os.ReadFile(filepath.Join(tracesDir, "req", reqID+".jsonl"))
	if err != nil {
		t.Fatalf("read req file: %v", err)
	}
	if strings.Contains(string(reqRaw), strings.Repeat("BBBB", 100)) {
		t.Fatal("TraceMgmtCall did not redact base64 media payload")
	}
}

func TestPinnedFinalize_LocalEngineStreamMetrics(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices":[{"delta":{"reasoning_content":"step one thinking"}}]}`,
			`data: {"choices":[{"delta":{"content":"final answer text"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":25,"completion_tokens":14}}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer upstream.Close()

	cfg := config.DefaultConfig()
	cfg.Providers = []config.Provider{{
		ID:       "localengine",
		Name:     "Local Engine",
		Prefix:   "localengine",
		BaseURL:  upstream.URL,
		APIType:  "openai-compatible",
		IsActive: true,
		Models:   []config.ModelDef{{ID: "llama-test"}},
	}}
	reg := registry.New(cfg)
	sel := rotation.New(reg, &cfg.Rotation)
	cr := combo.New(reg)
	rb := usage.New(20)
	qt := usage.NewQuotaTracker()
	h := New(reg, sel, cr, rb, qt, console.New(50), 10)
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{managed: map[string]bool{"localengine": true}})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"localengine/llama-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ChatCompletions(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("localengine stream status = %d: %s", rr.Code, rr.Body.String())
	}
	reqID := rr.Header().Get("X-TinyLab-Request-Id")
	e, ok := findEntryByID(rb, reqID)
	if !ok {
		t.Fatalf("usage entry missing for localengine stream %s", reqID)
	}
	if e.InputTokens != 25 || e.OutputTokens != 14 {
		t.Fatalf("localengine stream tokens = in:%d out:%d, want 25/14", e.InputTokens, e.OutputTokens)
	}
	if e.ReasoningTokens <= 0 || e.ContentTokens <= 0 {
		t.Fatalf("localengine stream RES/CT = %d/%d, want both > 0", e.ReasoningTokens, e.ContentTokens)
	}
	if !strings.HasPrefix(e.Decision, "local-engine") {
		t.Fatalf("Decision = %q, want local-engine prefix", e.Decision)
	}
}

func TestPinnedFinalize_LocalEngineSpacedJSONAndRemainingLine(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices": [{"delta": {"reasoning_content": "step one thinking with spaces"}}]}`,
			`data: {"choices": [{"delta": {"content": "final answer text with spaces"}}]}`,
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
		// Final usage line without trailing newline to verify sb.Remaining() handling.
		_, _ = w.Write([]byte(`data: {"choices": [{"delta": {}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 42, "completion_tokens": 20, "completion_tokens_details": {"reasoning_tokens": 12}}}`))
		if fl != nil {
			fl.Flush()
		}
	}))
	defer upstream.Close()

	cfg := config.DefaultConfig()
	cfg.Providers = []config.Provider{{
		ID:       "localengine",
		Name:     "Local Engine",
		Prefix:   "localengine",
		BaseURL:  upstream.URL,
		APIType:  "openai-compatible",
		IsActive: true,
		Models:   []config.ModelDef{{ID: "qwen-test"}},
	}}
	reg := registry.New(cfg)
	sel := rotation.New(reg, &cfg.Rotation)
	cr := combo.New(reg)
	rb := usage.New(20)
	qt := usage.NewQuotaTracker()
	h := New(reg, sel, cr, rb, qt, console.New(50), 10)
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{managed: map[string]bool{"localengine": true}})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"localengine/qwen-test","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ChatCompletions(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("localengine spaced stream status = %d: %s", rr.Code, rr.Body.String())
	}
	reqID := rr.Header().Get("X-TinyLab-Request-Id")
	e, ok := findEntryByID(rb, reqID)
	if !ok {
		t.Fatalf("usage entry missing for localengine spaced stream %s", reqID)
	}
	if e.InputTokens != 42 || e.OutputTokens != 20 {
		t.Fatalf("localengine spaced stream tokens = in:%d out:%d, want 42/20", e.InputTokens, e.OutputTokens)
	}
	if e.ReasoningTokens != 12 {
		t.Fatalf("localengine spaced stream RES = %d, want 12 (from upstream reasoning_tokens)", e.ReasoningTokens)
	}
	if e.ContentTokens != 8 {
		t.Fatalf("localengine spaced stream CT = %d, want 8 (output 20 - reasoning 12)", e.ContentTokens)
	}
}

func TestSweepStaleEntries_AssistantRoutesToPgUsage(t *testing.T) {
	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	rb := usage.New(20)
	pgRB := usage.New(20)
	qt := usage.NewQuotaTracker()
	h := New(reg, nil, nil, rb, qt, console.New(50), 10)
	h.SetPgUsage(pgRB)

	h.EntryTracker.Register(usage.Entry{
		ID:        "stale-assist-1",
		Timestamp: time.Now().Add(-15 * time.Minute),
		Provider:  "Prov",
		Model:     "m1",
		Status:    "processing",
		Source:    "assistant",
	})
	h.EntryTracker.mu.Lock()
	h.EntryTracker.lastActive["stale-assist-1"] = time.Now().Add(-15 * time.Minute)
	h.EntryTracker.mu.Unlock()

	h.SweepStaleEntries(10 * time.Minute)

	if _, ok := findEntryByID(rb, "stale-assist-1"); ok {
		t.Fatal("stale assistant entry leaked into main usage ring")
	}
	e, ok := findEntryByID(pgRB, "stale-assist-1")
	if !ok {
		t.Fatal("stale assistant entry missing from pgUsage ring")
	}
	if e.Status != "error" || e.Error != "timeout" {
		t.Fatalf("swept assistant entry status/error = %q/%q, want error/timeout", e.Status, e.Error)
	}
}
