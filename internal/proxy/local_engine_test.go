package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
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

type fakeLocalEngineEnsurer struct {
	mu       sync.Mutex
	managed  map[string]bool
	err      error
	budget   time.Duration
	calls    []string
	ensureFn func(context.Context, string, string) error
}

func (f *fakeLocalEngineEnsurer) EnsureReady(ctx context.Context, providerID, modelID string) error {
	f.mu.Lock()
	f.calls = append(f.calls, providerID+"/"+modelID)
	ensureFn := f.ensureFn
	f.mu.Unlock()
	if ensureFn != nil {
		return ensureFn(ctx, providerID, modelID)
	}
	return f.err
}

func (f *fakeLocalEngineEnsurer) IsLocalEngineProvider(providerID string) bool {
	return f.managed[providerID]
}

func (f *fakeLocalEngineEnsurer) LocalEngineColdStartBudget(string, string) time.Duration {
	return f.budget
}

func (f *fakeLocalEngineEnsurer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newLocalEngineTestHandler(cfg *config.Config) (*Handler, *registry.Registry) {
	reg := registry.New(cfg)
	h := New(reg, rotation.New(reg, &cfg.Rotation), combo.New(reg), usage.New(100), usage.NewQuotaTracker(), console.New(100), 0)
	return h, reg
}

func localEngineTestConfig(upstreamURL string) *config.Config {
	return &config.Config{
		Providers: []config.Provider{
			{
				ID: "local", Name: "Local", Prefix: "local", BaseURL: upstreamURL, IsActive: true,
				Models: []config.ModelDef{{ID: "m1", Alias: "alias", QuotaType: "limited"}},
			},
			{
				ID: "ordinary", Name: "Ordinary", Prefix: "ordinary", BaseURL: upstreamURL, IsActive: true,
				Keys:   []config.Key{{ID: "k1", Key: "sk-ordinary", Name: "K1", IsActive: true, Priority: 1}},
				Models: []config.ModelDef{{ID: "m1", QuotaType: "limited"}},
			},
		},
		Combos:     []config.Combo{{ID: "cb", Name: "cb", Strategy: "fallback", Models: []string{"local/m1"}}},
		QuickSlots: []config.QuickSlot{{ID: "slot", Name: "slot", Models: []string{"local/m1"}, SelectedIndex: 0}},
		Rotation:   config.RotationConfig{Strategy: "fill-first", MaxRetries: 1, BackoffMaxSec: 300},
	}
}

func TestLocalEngineEnsurerCoversRoutesAndSkipsUnbound(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"content":"done"}}]}`))
	}))
	defer upstream.Close()

	ensurer := &fakeLocalEngineEnsurer{managed: map[string]bool{"local": true}}
	h, _ := newLocalEngineTestHandler(localEngineTestConfig(upstream.URL))
	h.SetLocalEngineEnsurer(ensurer)

	for _, model := range []string{"local/m1", "local/alias", "slot", "cb", "ordinary/m1"} {
		body := `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ChatCompletions(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("model %s: status = %d, body = %s", model, w.Code, w.Body.String())
		}
	}
	if got := ensurer.callCount(); got != 4 {
		t.Fatalf("EnsureReady calls = %d, want 4 (unbound ordinary route must skip it)", got)
	}
}

func TestLocalEngineNoKeyPlaceholderOmitsAuthorization(t *testing.T) {
	var authorization string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok"}`))
	}))
	defer upstream.Close()

	cfg := localEngineTestConfig(upstream.URL)
	cfg.Providers = cfg.Providers[:1]
	cfg.Providers[0].Keys = []config.Key{{ID: "disabled", Key: "sk-disabled", IsActive: false}}
	cfg.Combos = nil
	cfg.QuickSlots = nil
	ensurer := &fakeLocalEngineEnsurer{managed: map[string]bool{"local": true}}
	h, _ := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(ensurer)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"local/m1"}`))
	w := httptest.NewRecorder()
	h.ChatCompletions(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if authorization != "" {
		t.Fatalf("placeholder sent Authorization %q", authorization)
	}
}

func TestLocalEnginePlaceholderIDDoesNotSuppressRealCredentials(t *testing.T) {
	sel := &rotation.SelectedKey{
		Provider: config.Provider{BaseURL: "http://127.0.0.1:1"},
		Key:      config.Key{ID: localEnginePlaceholderKeyID, Key: "sk-real"},
	}
	_, req, err := buildUpstreamRequest(context.Background(), sel, nil, "/v1/chat/completions", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-real" {
		t.Fatalf("real key with placeholder ID lost auth: %q", got)
	}
}

func TestLocalEngineEnsureReadyFailureIs503WithoutKeyCooldown(t *testing.T) {
	upstreamHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
	}))
	defer upstream.Close()

	cfg := localEngineTestConfig(upstream.URL)
	cfg.Providers = cfg.Providers[1:]
	cfg.Combos = nil
	cfg.QuickSlots = nil
	ensurer := &fakeLocalEngineEnsurer{managed: map[string]bool{"ordinary": true}, err: errors.New("start failed")}
	h, reg := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(ensurer)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"ordinary/m1"}`))
	w := httptest.NewRecorder()
	h.ChatCompletions(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", w.Code, w.Body.String())
	}
	if upstreamHits != 0 {
		t.Fatal("upstream was called after EnsureReady failed")
	}
	ks := reg.GetKeyState("ordinary", "k1")
	ks.Lock()
	locks, backoff := len(ks.ModelLocks), ks.BackoffLevel
	ks.Unlock()
	if locks != 0 || backoff != 0 {
		t.Fatalf("EnsureReady failure polluted key state: locks=%d backoff=%d", locks, backoff)
	}
}

type deadlineRecordingWriter struct {
	*httptest.ResponseRecorder
	mu          sync.Mutex
	deadline    time.Time
	deadlines   []time.Time
	writeErrors int
}

func (w *deadlineRecordingWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	w.deadline = deadline
	w.deadlines = append(w.deadlines, deadline)
	w.mu.Unlock()
	return nil
}

func (w *deadlineRecordingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	deadline := w.deadline
	if !deadline.IsZero() && time.Now().After(deadline) {
		w.writeErrors++
		w.mu.Unlock()
		return 0, errors.New("write deadline exceeded")
	}
	w.mu.Unlock()
	return w.ResponseRecorder.Write(p)
}

func TestLocalEngineColdStartFailureDoesNotOverrideWriteDeadline(t *testing.T) {
	cfg := localEngineTestConfig("http://127.0.0.1:1")
	cfg.Providers = cfg.Providers[1:]
	cfg.Combos = nil
	cfg.QuickSlots = nil
	ensurer := &fakeLocalEngineEnsurer{managed: map[string]bool{"ordinary": true}, err: errors.New("stop"), budget: 50 * time.Millisecond}
	h, _ := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(ensurer)
	original := time.Now().Add(time.Hour)
	w := &deadlineRecordingWriter{ResponseRecorder: httptest.NewRecorder(), deadline: original}
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"ordinary/m1"}`))
	parsed := map[string]any{"model": "m1"}
	ok, _ := h.forwardWithRetry(w, req, "ordinary", "m1", "/v1/chat/completions", nil, parsed, false, 0, "", "Ordinary", combo.EntryFormatOpenAI, "", "")
	if !ok || w.Code != http.StatusServiceUnavailable {
		t.Fatalf("forward result ok=%v status=%d", ok, w.Code)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadlines) != 0 {
		t.Fatalf("non-streaming EnsureReady failure changed write deadlines: %+v", w.deadlines)
	}
	if !w.deadline.Equal(original) {
		t.Fatalf("original server deadline = %v, want %v", w.deadline, original)
	}
	if w.writeErrors != 0 || !strings.Contains(w.Body.String(), "local engine not ready") {
		t.Fatalf("503 write failed: writeErrors=%d body=%s", w.writeErrors, w.Body.String())
	}
}

func TestLocalEngineNoKeyNonStreamPassesLargeResponse(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 2<<20)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		for offset := 0; offset < len(payload); offset += 32 * 1024 {
			end := offset + 32*1024
			if end > len(payload) {
				end = len(payload)
			}
			_, _ = w.Write(payload[offset:end])
		}
	}))
	defer upstream.Close()

	cfg := localEngineTestConfig(upstream.URL)
	cfg.Providers = cfg.Providers[:1]
	cfg.Providers[0].Keys = []config.Key{{ID: "disabled", Key: "sk-disabled", IsActive: false}}
	cfg.Combos = nil
	cfg.QuickSlots = nil
	h, _ := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{managed: map[string]bool{"local": true}})
	body := []byte(`{"model":"local/m1"}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	w := httptest.NewRecorder()
	ok, _ := h.forwardWithRetry(w, req, "local", "m1", "/v1/chat/completions", body, map[string]any{"model": "m1"}, false, 0, "", "Local", combo.EntryFormatOpenAI, "", "")
	if !ok || w.Code != http.StatusOK {
		t.Fatalf("forward result ok=%v status=%d body=%s", ok, w.Code, w.Body.String())
	}
	if !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatalf("non-streaming body was truncated: got=%d want=%d", w.Body.Len(), len(payload))
	}
	if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(payload)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(payload))
	}
}

func TestLocalEngineColdStartBudgetBoundsEnsureReadyForStreamAndNonStream(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(strconv.FormatBool(stream), func(t *testing.T) {
			cfg := localEngineTestConfig("http://127.0.0.1:1")
			cfg.Providers = cfg.Providers[1:]
			cfg.Combos = nil
			cfg.QuickSlots = nil
			ensurer := &fakeLocalEngineEnsurer{
				managed: map[string]bool{"ordinary": true}, budget: 30 * time.Millisecond,
				ensureFn: func(ctx context.Context, _, _ string) error {
					<-ctx.Done()
					return ctx.Err()
				},
			}
			h, _ := newLocalEngineTestHandler(cfg)
			h.SetLocalEngineEnsurer(ensurer)
			body := []byte(`{"model":"m1"}`)
			parsed := map[string]any{"model": "m1"}
			if stream {
				body = []byte(`{"model":"m1","stream":true}`)
				parsed["stream"] = true
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
			original := time.Now().Add(time.Hour)
			w := &deadlineRecordingWriter{ResponseRecorder: httptest.NewRecorder(), deadline: original}
			started := time.Now()
			ok, _ := h.forwardWithRetry(w, req, "ordinary", "m1", "/v1/chat/completions", body, parsed, stream, 0, "", "Ordinary", combo.EntryFormatOpenAI, "", "")
			if !ok || w.Code != http.StatusServiceUnavailable {
				t.Fatalf("forward result ok=%v status=%d body=%s", ok, w.Code, w.Body.String())
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("EnsureReady ignored cold-start budget: %v", elapsed)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			if len(w.deadlines) != 0 {
				t.Fatalf("EnsureReady failure changed write deadlines (stream=%v): %+v", stream, w.deadlines)
			}
			if !w.deadline.Equal(original) {
				t.Fatalf("original server deadline = %v, want %v (stream=%v)", w.deadline, original, stream)
			}
			if w.writeErrors != 0 || !strings.Contains(w.Body.String(), "local engine not ready") {
				t.Fatalf("503 write failed: writeErrors=%d body=%s", w.writeErrors, w.Body.String())
			}
		})
	}
}

func TestLocalEngineModelRecorderOnlyOnSuccessfulManagedCalls(t *testing.T) {
	status := http.StatusOK
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"ok","choices":[]}`))
	}))
	defer upstream.Close()

	cfg := localEngineTestConfig(upstream.URL)
	cfg.Providers = cfg.Providers[:1]
	cfg.Providers[0].APIType = config.APITypeLocalEngine
	cfg.Providers[0].Name = "LocalEngine"
	cfg.Combos = nil
	cfg.QuickSlots = nil
	h, _ := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{managed: map[string]bool{"local": true}})
	var records []string
	h.SetLocalEngineModelRecorder(LocalEngineModelRecorderFunc(func(providerID, modelID string) {
		records = append(records, providerID+"/"+modelID)
	}))

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"local/discovered"}`))
	w := httptest.NewRecorder()
	h.ChatCompletions(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("success status = %d; body = %s", w.Code, w.Body.String())
	}
	if len(records) != 1 || records[0] != "local/discovered" {
		t.Fatalf("records after success = %v", records)
	}

	status = http.StatusInternalServerError
	req = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"local/failed"}`))
	w = httptest.NewRecorder()
	h.ChatCompletions(w, req)
	if len(records) != 1 {
		t.Fatalf("failed call created a record: %v", records)
	}
}

func TestLocalEngineModelRecorderSkipsOrdinaryProvider(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[]}`))
	}))
	defer upstream.Close()
	cfg := localEngineTestConfig(upstream.URL)
	cfg.Combos = nil
	cfg.QuickSlots = nil
	h, _ := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{managed: map[string]bool{"local": true}})
	var records []string
	h.SetLocalEngineModelRecorder(LocalEngineModelRecorderFunc(func(providerID, modelID string) {
		records = append(records, providerID+"/"+modelID)
	}))
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"ordinary/m1"}`))
	w := httptest.NewRecorder()
	h.ChatCompletions(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ordinary status = %d; body = %s", w.Code, w.Body.String())
	}
	if len(records) != 0 {
		t.Fatalf("ordinary provider was recorded: %v", records)
	}
}

type multiPortLocalEngineEnsurer struct {
	fakeLocalEngineEnsurer
	targets map[string]struct {
		baseURL       string
		upstreamModel string
	}
}

func (m *multiPortLocalEngineEnsurer) ResolveLocalEngineTarget(providerID, modelID string) (string, string, bool) {
	if providerID != config.LocalEngineProviderID {
		return "", "", false
	}
	t, ok := m.targets[modelID]
	return t.baseURL, t.upstreamModel, ok
}

func TestUnifiedLocalEngineMultiPortRoutingAndUpstreamModel(t *testing.T) {
	var hitA, hitB string
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		hitA, _ = payload["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"a","choices":[]}`))
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		hitB, _ = payload["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"b","choices":[]}`))
	}))
	defer srvB.Close()

	cfg := config.DefaultConfig()
	cfg.Providers = []config.Provider{
		{
			ID:       config.LocalEngineProviderID,
			Name:     "Local Engine",
			Prefix:   config.LocalEngineProviderID,
			APIType:  config.APITypeLocalEngine,
			IsActive: true,
			Models:   []config.ModelDef{{ID: "llama-qwen35-256"}, {ID: "strata-qwen4-384"}},
		},
	}
	h, _ := newLocalEngineTestHandler(cfg)
	ensurer := &multiPortLocalEngineEnsurer{
		fakeLocalEngineEnsurer: fakeLocalEngineEnsurer{
			managed: map[string]bool{config.LocalEngineProviderID: true},
		},
		targets: map[string]struct {
			baseURL       string
			upstreamModel string
		}{
			"llama-qwen35-256": {baseURL: srvA.URL, upstreamModel: "qwen3.5-35b"},
			"strata-qwen4-384": {baseURL: srvB.URL, upstreamModel: "strata-qwen4-384"},
		},
	}
	h.SetLocalEngineEnsurer(ensurer)

	reqA := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"localengine/llama-qwen35-256"}`))
	wA := httptest.NewRecorder()
	h.ChatCompletions(wA, reqA)
	if wA.Code != http.StatusOK {
		t.Fatalf("engine A status = %d; body = %s", wA.Code, wA.Body.String())
	}
	if hitA != "qwen3.5-35b" {
		t.Fatalf("engine A upstream model = %q, want qwen3.5-35b", hitA)
	}

	reqB := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"localengine/strata-qwen4-384"}`))
	wB := httptest.NewRecorder()
	h.ChatCompletions(wB, reqB)
	if wB.Code != http.StatusOK {
		t.Fatalf("engine B status = %d; body = %s", wB.Code, wB.Body.String())
	}
	if hitB != "strata-qwen4-384" {
		t.Fatalf("engine B upstream model = %q, want strata-qwen4-384", hitB)
	}
	if len(ensurer.calls) != 2 {
		t.Fatalf("EnsureReady calls = %d, want 2", len(ensurer.calls))
	}
}

// TestLocalEngineActiveKeyUsesResolvedBaseURL 验证受管 LocalEngine 即使配置了
// Active Key（不走 placeholder 分支），仍使用 ResolveLocalEngineTarget 返回的 BaseURL。
func TestLocalEngineActiveKeyUsesResolvedBaseURL(t *testing.T) {
	var hitResolved bool
	resolvedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitResolved = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resolved","choices":[]}`))
	}))
	defer resolvedSrv.Close()

	var hitConfigured bool
	configuredSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitConfigured = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"configured","choices":[]}`))
	}))
	defer configuredSrv.Close()

	cfg := config.DefaultConfig()
	cfg.Providers = []config.Provider{
		{
			ID:       config.LocalEngineProviderID,
			Name:     "Local Engine",
			Prefix:   config.LocalEngineProviderID,
			BaseURL:  configuredSrv.URL,
			APIType:  config.APITypeLocalEngine,
			IsActive: true,
			Keys:     []config.Key{{ID: "k1", Key: "sk-local", Name: "K1", IsActive: true, Priority: 1}},
			Models:   []config.ModelDef{{ID: "m1"}},
		},
	}
	h, _ := newLocalEngineTestHandler(cfg)
	ensurer := &multiPortLocalEngineEnsurer{
		fakeLocalEngineEnsurer: fakeLocalEngineEnsurer{
			managed: map[string]bool{config.LocalEngineProviderID: true},
		},
		targets: map[string]struct {
			baseURL       string
			upstreamModel string
		}{
			"m1": {baseURL: resolvedSrv.URL, upstreamModel: "m1"},
		},
	}
	h.SetLocalEngineEnsurer(ensurer)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"localengine/m1"}`))
	w := httptest.NewRecorder()
	h.ChatCompletions(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body = %s", w.Code, w.Body.String())
	}
	if !hitResolved || hitConfigured {
		t.Fatalf("expected resolved BaseURL hit=%v (got configured hit=%v)", hitResolved, hitConfigured)
	}
}
