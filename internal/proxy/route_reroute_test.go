package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

func newRerouteTestEnv(t *testing.T, cfg *config.Config) (*Handler, *registry.Registry, *rotation.Selector, *combo.Resolver) {
	t.Helper()
	reg := registry.New(cfg)
	sel := rotation.New(reg, &cfg.Rotation)
	comboRes := combo.New(reg)
	logger := console.New(200)
	h := New(reg, sel, comboRes, usage.New(100), usage.NewQuotaTracker(), logger, 30)
	return h, reg, sel, comboRes
}

func makeChatReq(t *testing.T, ctx context.Context, model string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	return req
}

func TestRouteReroute_QuickSlotSwitchInterrupts429Backoff(t *testing.T) {
	var oldHits atomic.Int32
	var newHits atomic.Int32
	oldHitCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "old-model" {
			oldHits.Add(1)
			select {
			case oldHitCh <- struct{}{}:
			default:
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limit exceeded"}}`)
			return
		}
		if model == "new-model" {
			newHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"switched"}}]}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			ID:                  "p1",
			Name:                "P1",
			Prefix:              "p1",
			BaseURL:             srv.URL,
			IsActive:            true,
			AllowPrivateNetwork: true,
			Keys:                []config.Key{{ID: "k1", Name: "K1", Key: "secret", IsActive: true}},
			Models:              []config.ModelDef{{ID: "old-model"}, {ID: "new-model"}},
		}},
		QuickSlots: []config.QuickSlot{{
			ID:            "qs1",
			Name:          "agent-slot",
			Models:        []string{"p1/old-model", "p1/new-model"},
			SelectedIndex: 0,
		}},
		Rotation: config.RotationConfig{Strategy: "fill-first", MaxRetries: 10, BackoffMaxSec: 300},
	}

	h, reg, _, _ := newRerouteTestEnv(t, cfg)
	rec := httptest.NewRecorder()

	go func() {
		<-oldHitCh
		// Wait briefly so the proxy enters the 429 backoff sleep.
		time.Sleep(50 * time.Millisecond)
		reg.SetQuickSlotSelectedIndex("qs1", 1)
	}()

	start := time.Now()
	h.ChatCompletions(rec, makeChatReq(t, context.Background(), "agent-slot"))
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "switched") {
		t.Fatalf("expected response from new-model, got %s", rec.Body.String())
	}
	if oldHits.Load() != 1 {
		t.Fatalf("old-model hits = %d, want 1 (should not retry after quickslot switch)", oldHits.Load())
	}
	if newHits.Load() != 1 {
		t.Fatalf("new-model hits = %d, want 1", newHits.Load())
	}
	if elapsed >= 800*time.Millisecond {
		t.Fatalf("reroute took %v, expected immediate interrupt of 429 backoff", elapsed)
	}
}

func TestRouteReroute_QuickSlotToComboUpdateInterrupts(t *testing.T) {
	var oldHits atomic.Int32
	var newHits atomic.Int32
	oldHitCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "old-model" {
			oldHits.Add(1)
			select {
			case oldHitCh <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limit"}}`)
			return
		}
		newHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"combo-switched"}}]}`)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			ID:                  "p1",
			Name:                "P1",
			Prefix:              "p1",
			BaseURL:             srv.URL,
			IsActive:            true,
			AllowPrivateNetwork: true,
			Keys:                []config.Key{{ID: "k1", Name: "K1", Key: "secret", IsActive: true}},
			Models:              []config.ModelDef{{ID: "old-model"}, {ID: "new-model"}},
		}},
		Combos: []config.Combo{{
			ID:       "cb1",
			Name:     "agent-combo",
			Strategy: "fallback",
			Models:   []string{"p1/old-model"},
		}},
		QuickSlots: []config.QuickSlot{{
			ID:            "qs1",
			Name:          "agent-slot",
			Models:        []string{"agent-combo"},
			SelectedIndex: 0,
		}},
		Rotation: config.RotationConfig{Strategy: "fill-first", MaxRetries: 10, BackoffMaxSec: 300},
	}

	h, reg, _, _ := newRerouteTestEnv(t, cfg)
	rec := httptest.NewRecorder()

	go func() {
		<-oldHitCh
		time.Sleep(50 * time.Millisecond)
		reg.UpdateCombo("cb1", config.Combo{
			Name:     "agent-combo",
			Strategy: "fallback",
			Models:   []string{"p1/new-model"},
		})
	}()

	start := time.Now()
	h.ChatCompletions(rec, makeChatReq(t, context.Background(), "agent-slot"))
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "combo-switched") {
		t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body.String())
	}
	if oldHits.Load() != 1 || newHits.Load() != 1 {
		t.Fatalf("hits old=%d new=%d, want 1/1", oldHits.Load(), newHits.Load())
	}
	if elapsed >= 800*time.Millisecond {
		t.Fatalf("reroute took %v, expected immediate interrupt", elapsed)
	}
}

func TestRouteReroute_ComboRoundRobinResetsAndInterrupts(t *testing.T) {
	var oldHits atomic.Int32
	var newHits atomic.Int32
	oldHitCh := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "old-model" {
			oldHits.Add(1)
			select {
			case oldHitCh <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limit"}}`)
			return
		}
		if model == "new-model" {
			newHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"rr-switched"}}]}`)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			ID:                  "p1",
			Name:                "P1",
			Prefix:              "p1",
			BaseURL:             srv.URL,
			IsActive:            true,
			AllowPrivateNetwork: true,
			Keys:                []config.Key{{ID: "k1", Name: "K1", Key: "secret", IsActive: true}},
			Models:              []config.ModelDef{{ID: "old-model"}, {ID: "new-model"}, {ID: "third-model"}},
		}},
		Combos: []config.Combo{{
			ID:       "cb1",
			Name:     "rr-combo",
			Strategy: "round-robin",
			Models:   []string{"p1/old-model", "p1/third-model"},
		}},
		Rotation: config.RotationConfig{Strategy: "fill-first", StickyLimit: 3, MaxRetries: 10, BackoffMaxSec: 300},
	}

	h, reg, _, _ := newRerouteTestEnv(t, cfg)
	rec := httptest.NewRecorder()

	go func() {
		<-oldHitCh
		time.Sleep(50 * time.Millisecond)
		// Put new-model first: round-robin cursor must reset to index 0 immediately.
		reg.UpdateCombo("cb1", config.Combo{
			Name:     "rr-combo",
			Strategy: "round-robin",
			Models:   []string{"p1/new-model", "p1/old-model"},
		})
	}()

	start := time.Now()
	h.ChatCompletions(rec, makeChatReq(t, context.Background(), "rr-combo"))
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "rr-switched") {
		t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body.String())
	}
	if oldHits.Load() != 1 || newHits.Load() != 1 {
		t.Fatalf("hits old=%d new=%d, want 1/1", oldHits.Load(), newHits.Load())
	}
	if elapsed >= 800*time.Millisecond {
		t.Fatalf("reroute took %v, expected immediate interrupt", elapsed)
	}
}

func TestRouteReroute_CancelsStalledOldUpstreamWithoutCoolingKey(t *testing.T) {
	oldStarted := make(chan struct{}, 1)
	oldCanceled := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "old-model" {
			select {
			case oldStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				select {
				case oldCanceled <- struct{}{}:
				default:
				}
			case <-time.After(10 * time.Second):
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"fast-new"}}]}`)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Providers: []config.Provider{{
			ID:                  "p1",
			Name:                "P1",
			Prefix:              "p1",
			BaseURL:             srv.URL,
			IsActive:            true,
			AllowPrivateNetwork: true,
			Keys:                []config.Key{{ID: "k1", Name: "K1", Key: "secret", IsActive: true}},
			Models:              []config.ModelDef{{ID: "old-model"}, {ID: "new-model"}},
		}},
		QuickSlots: []config.QuickSlot{{
			ID:            "qs1",
			Name:          "agent-slot",
			Models:        []string{"p1/old-model", "p1/new-model"},
			SelectedIndex: 0,
		}},
		Rotation: config.RotationConfig{Strategy: "fill-first", MaxRetries: 5, BackoffMaxSec: 300},
	}

	h, reg, _, _ := newRerouteTestEnv(t, cfg)
	rec := httptest.NewRecorder()

	go func() {
		<-oldStarted
		reg.SetQuickSlotSelectedIndex("qs1", 1)
	}()

	start := time.Now()
	h.ChatCompletions(rec, makeChatReq(t, context.Background(), "agent-slot"))
	elapsed := time.Since(start)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "fast-new") {
		t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body.String())
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("expected stalled upstream to be canceled immediately, took %v", elapsed)
	}
	select {
	case <-oldCanceled:
	case <-time.After(time.Second):
		t.Fatalf("expected old upstream request context to be canceled")
	}
	ks := reg.GetKeyState("p1", "k1")
	ks.Lock()
	_, locked := ks.ModelLocks["old-model"]
	ks.Unlock()
	if locked {
		t.Fatalf("old-model key must not be cooled down on route-change cancel")
	}
}

func TestResolveQuickSlotModel_DisabledAndDisabledModels(t *testing.T) {
	// Disabled slot rejected.
	if _, err := resolveQuickSlotModel(&config.QuickSlot{
		Name:     "s",
		Models:   []string{"p1/m1"},
		Disabled: true,
	}); err == nil {
		t.Fatalf("expected error for disabled quickslot")
	}

	// Selected model disabled -> skips to next enabled entry.
	got, err := resolveQuickSlotModel(&config.QuickSlot{
		Name:           "s",
		Models:         []string{"p1/m1", "p1/m2", "p1/m3"},
		SelectedIndex:  0,
		DisabledModels: []string{"p1/m1"},
	})
	if err != nil || got != "p1/m2" {
		t.Fatalf("got (%q, %v), want (p1/m2, nil)", got, err)
	}

	// All models disabled -> error.
	if _, err := resolveQuickSlotModel(&config.QuickSlot{
		Name:           "s",
		Models:         []string{"p1/m1"},
		DisabledModels: []string{"p1/m1"},
	}); err == nil {
		t.Fatalf("expected error when all quickslot models are disabled")
	}
}
