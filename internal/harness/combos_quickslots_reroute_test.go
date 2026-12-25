package harness

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// TestHarnessQuickSlotAndComboUpdate_ReroutesInFlightProxy verifies that
// modifying a QuickSlot or Combo via the Harness API / MCP tools immediately
// interrupts an in-flight retrying proxy request and switches to the new target.
func TestHarnessQuickSlotAndComboUpdate_ReroutesInFlightProxy(t *testing.T) {
	var oldHits atomic.Int32
	var newHits atomic.Int32
	oldHitCh := make(chan struct{}, 2)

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
			_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"harness-switched"}}]}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	env := newTestEnv(t, testEnvOpts{WithRealProxy: true})
	cfg := env.Reg.Config()
	cfg.Providers = []config.Provider{{
		ID:                  "p1",
		Name:                "P1",
		Prefix:              "p1",
		BaseURL:             srv.URL,
		IsActive:            true,
		AllowPrivateNetwork: true,
		Keys:                []config.Key{{ID: "k1", Name: "K1", Key: "secret", IsActive: true}},
		Models:              []config.ModelDef{{ID: "old-model"}, {ID: "new-model"}},
	}}
	cfg.QuickSlots = []config.QuickSlot{{
		ID:            "qs-h1",
		Name:          "h-slot",
		Models:        []string{"p1/old-model", "p1/new-model"},
		SelectedIndex: 0,
	}}
	cfg.Combos = []config.Combo{{
		ID:       "cb-h1",
		Name:     "h-combo",
		Strategy: "round-robin",
		Models:   []string{"p1/old-model"},
	}}
	cfg.Rotation = config.RotationConfig{Strategy: "fill-first", StickyLimit: 3, MaxRetries: 10, BackoffMaxSec: 300}
	env.Reg.Reload(&cfg)

	// 1. Harness REST PATCH /api/harness/quickslots/{id} switches an in-flight QuickSlot request.
	rec1 := httptest.NewRecorder()
	reqBody1 := `{"model":"h-slot","messages":[{"role":"user","content":"hi"}]}`
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(reqBody1))
	req1.Header.Set("Content-Type", "application/json")
	go func() {
		<-oldHitCh
		time.Sleep(50 * time.Millisecond)
		w, _ := doHarnessRequest(t, env, "PATCH", "/api/harness/quickslots/qs-h1", map[string]any{
			"selectedModel": "p1/new-model",
		}, "")
		if w.Code != http.StatusOK {
			t.Errorf("PATCH quickslot status = %d: %s", w.Code, w.Body.String())
		}
	}()
	start1 := time.Now()
	env.Real.ChatCompletions(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), "harness-switched") {
		t.Fatalf("quickslot reroute failed: %d %s", rec1.Code, rec1.Body.String())
	}
	if time.Since(start1) >= 800*time.Millisecond {
		t.Fatalf("quickslot harness reroute took too long: %v", time.Since(start1))
	}

	// 2. Harness MCP tools/call combo_update switches an in-flight round-robin Combo request.
	oldHits.Store(0)
	newHits.Store(0)
	rec2 := httptest.NewRecorder()
	reqBody2 := `{"model":"h-combo","messages":[{"role":"user","content":"hi"}]}`
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(reqBody2))
	req2.Header.Set("Content-Type", "application/json")
	go func() {
		<-oldHitCh
		time.Sleep(50 * time.Millisecond)
		w, out := doHarnessRequest(t, env, "POST", "/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{
				"name":      "combo_update",
				"arguments": map[string]any{"id": "cb-h1", "models": []string{"p1/new-model", "p1/old-model"}},
			},
		}, "")
		if w.Code != http.StatusOK || out["error"] != nil {
			t.Errorf("MCP combo_update failed: %d %v", w.Code, out["error"])
		}
	}()
	start2 := time.Now()
	env.Real.ChatCompletions(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "harness-switched") {
		t.Fatalf("combo reroute failed: %d %s", rec2.Code, rec2.Body.String())
	}
	if oldHits.Load() != 1 || newHits.Load() != 1 {
		t.Fatalf("combo hits old=%d new=%d, want 1/1", oldHits.Load(), newHits.Load())
	}
	if time.Since(start2) >= 800*time.Millisecond {
		t.Fatalf("combo harness reroute took too long: %v", time.Since(start2))
	}
}
