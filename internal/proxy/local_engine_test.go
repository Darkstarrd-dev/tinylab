package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	mu      sync.Mutex
	managed map[string]bool
	err     error
	budget  time.Duration
	calls   []string
}

func (f *fakeLocalEngineEnsurer) EnsureReady(_ context.Context, providerID, modelID string) error {
	f.mu.Lock()
	f.calls = append(f.calls, providerID+"/"+modelID)
	f.mu.Unlock()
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
	mu        sync.Mutex
	deadlines []time.Time
}

func (w *deadlineRecordingWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	w.deadlines = append(w.deadlines, deadline)
	w.mu.Unlock()
	return nil
}

func TestLocalEngineColdStartSetsBoundedWriteDeadlineBeforeEnsureReady(t *testing.T) {
	cfg := localEngineTestConfig("http://127.0.0.1:1")
	cfg.Providers = cfg.Providers[1:]
	cfg.Combos = nil
	cfg.QuickSlots = nil
	ensurer := &fakeLocalEngineEnsurer{managed: map[string]bool{"ordinary": true}, err: errors.New("stop"), budget: 50 * time.Millisecond}
	h, _ := newLocalEngineTestHandler(cfg)
	h.SetLocalEngineEnsurer(ensurer)
	w := &deadlineRecordingWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"ordinary/m1","stream":true}`))
	parsed := map[string]any{"model": "m1", "stream": true}
	ok, _ := h.forwardWithRetry(w, req, "ordinary", "m1", "/v1/chat/completions", nil, parsed, true, 0, "", "Ordinary", combo.EntryFormatOpenAI, "", "")
	if !ok || w.Code != http.StatusServiceUnavailable {
		t.Fatalf("forward result ok=%v status=%d", ok, w.Code)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadlines) < 2 || !w.deadlines[0].IsZero() || w.deadlines[len(w.deadlines)-1].IsZero() {
		t.Fatalf("cold-start deadlines = %+v, want clear then finite", w.deadlines)
	}
	if remaining := time.Until(w.deadlines[len(w.deadlines)-1]); remaining <= 0 || remaining > time.Second {
		t.Fatalf("cold-start deadline is not bounded to the requested budget: %v", remaining)
	}
}
