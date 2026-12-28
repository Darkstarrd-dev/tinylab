package settings

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

func TestTraceRedactSensitive_DefaultAndPartialPatch(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	// Legacy config.yaml without redactSensitive field must default to true.
	if err := os.WriteFile(cfgPath, []byte("port: 18080\ntrace:\n  enabled: true\n  retainDays: 3\n"), 0600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !cfg.Trace.ShouldRedactSensitive() {
		t.Fatal("legacy config without redactSensitive must default to true")
	}

	reg := registry.New(cfg)
	logger := console.New(100)
	sel := rotation.New(reg, &cfg.Rotation)
	ph := proxy.New(reg, sel, nil, usage.New(20), usage.NewQuotaTracker(), logger, 0)
	var debugMode, logReqs, quickSlotOnly, redactSensitive atomic.Bool
	logReqs.Store(cfg.Trace.Enabled)
	redactSensitive.Store(cfg.Trace.ShouldRedactSensitive())

	deps := &apibase.Deps{
		Reg:             reg,
		ConfigPath:      cfgPath,
		Logger:          logger,
		Selector:        sel,
		ProxyHandler:    ph,
		DebugMode:       &debugMode,
		LogRequests:     &logReqs,
		RedactSensitive: &redactSensitive,
		QuickSlotOnly:   &quickSlotOnly,
	}
	h := NewHandler(deps)
	r := chi.NewRouter()
	h.Register(r)

	// 1. GET /settings exposes trace.redactSensitive = true by default.
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d: %s", rr.Code, rr.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET /settings: %v", err)
	}
	traceMap, _ := got["trace"].(map[string]any)
	if traceMap == nil || traceMap["redactSensitive"] != true {
		t.Fatalf("trace.redactSensitive = %v, want true", traceMap)
	}

	// 2. PATCH /settings disables redactSensitive -> atomic bool flips false and persists.
	patch := func(body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPatch, "/settings", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	patch(`{"trace":{"redactSensitive":false}}`)
	if redactSensitive.Load() {
		t.Fatal("expected atomic RedactSensitive=false after PATCH")
	}
	if reg.Config().Trace.ShouldRedactSensitive() {
		t.Fatal("expected config Trace.ShouldRedactSensitive()=false after PATCH")
	}

	// 3. Partial PATCH on retainDays MUST NOT reset redactSensitive back to true.
	patch(`{"trace":{"retainDays":7}}`)
	if redactSensitive.Load() {
		t.Fatal("partial PATCH on retainDays reset RedactSensitive back to true")
	}
	if reg.Config().Trace.ShouldRedactSensitive() {
		t.Fatal("partial PATCH on retainDays reset config Trace.ShouldRedactSensitive()")
	}
	if reg.Config().Trace.RetainDays != 7 {
		t.Fatalf("retainDays = %d, want 7", reg.Config().Trace.RetainDays)
	}

	// 4. Reload from disk preserves redactSensitive=false.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if reloaded.Trace.ShouldRedactSensitive() {
		t.Fatal("reloaded config lost redactSensitive=false")
	}
}

func TestTraceSettingsValidationAndRetentionSync(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := config.DefaultConfig()
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	reg := registry.New(cfg)
	logger := console.New(100)
	sel := rotation.New(reg, &cfg.Rotation)
	ph := proxy.New(reg, sel, nil, usage.New(20), usage.NewQuotaTracker(), logger, 0)
	var debugMode, logReqs, quickSlotOnly, redactSensitive atomic.Bool
	redactSensitive.Store(true)

	deps := &apibase.Deps{
		Reg:             reg,
		ConfigPath:      cfgPath,
		Logger:          logger,
		Selector:        sel,
		ProxyHandler:    ph,
		DebugMode:       &debugMode,
		LogRequests:     &logReqs,
		RedactSensitive: &redactSensitive,
		QuickSlotOnly:   &quickSlotOnly,
	}
	h := NewHandler(deps)
	r := chi.NewRouter()
	h.Register(r)

	sendPatch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/settings", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. 非法下界/上界参数返回 400
	for _, bad := range []string{
		`{"trace":{"retainDays":0}}`,
		`{"trace":{"retainDays":-3}}`,
		`{"trace":{"retainDays":400}}`,
		`{"trace":{"maxDiskMB":-1}}`,
		`{"trace":{"maxDiskMB":10}}`,
	} {
		rec := sendPatch(bad)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("PATCH %s = %d, want 400 (body=%s)", bad, rec.Code, rec.Body.String())
		}
	}

	// 2. 合法值（含 maxDiskMB=0 不限制与 maxDiskMB>=50）成功落盘，且实时同步到 ProxyHandler
	cases := []struct {
		body     string
		wantDays int
		wantMB   int
	}{
		{`{"trace":{"retainDays":10,"maxDiskMB":0}}`, 10, 0},
		{`{"trace":{"retainDays":14,"maxDiskMB":250}}`, 14, 250},
	}
	for _, tc := range cases {
		rec := sendPatch(tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d, want 200 (body=%s)", tc.body, rec.Code, rec.Body.String())
		}
		gotDays, gotMB := ph.TraceRetention()
		if gotDays != tc.wantDays || gotMB != tc.wantMB {
			t.Fatalf("after PATCH %s: ph.TraceRetention() = (%d, %d), want (%d, %d)",
				tc.body, gotDays, gotMB, tc.wantDays, tc.wantMB)
		}
	}
	if reg.Config().Trace.RetainDays != 14 || reg.Config().Trace.MaxDiskMB != 250 {
		t.Fatalf("unexpected persisted trace settings: %+v", reg.Config().Trace)
	}
}
