package settings

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
)

func TestUpdateSettings_PetModelSyncsCallback(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Proxy.Enabled = false
	cfgPath := filepath.Join(dir, "config.yaml")
	reg := registry.New(cfg)
	logger := console.New(100)
	selector := rotation.New(reg, &cfg.Rotation)
	ph := proxy.New(reg, selector, nil, nil, nil, logger, 30)

	var syncedModel string
	var quickSlotOnly, logRequests, debugMode, redactSensitive atomic.Bool
	h := NewHandler(&apibase.Deps{
		Reg:             reg,
		ConfigPath:      cfgPath,
		Logger:          logger,
		Selector:        selector,
		ProxyHandler:    ph,
		QuickSlotOnly:   &quickSlotOnly,
		LogRequests:     &logRequests,
		DebugMode:       &debugMode,
		RedactSensitive: &redactSensitive,
		PetSettingsFn: func(p config.PetConfig) {
			syncedModel = p.Model
		},
	})

	req := httptest.NewRequest(http.MethodPatch, "/api/settings", strings.NewReader(`{"pet":{"model":"  alpha/gpt-4o  "}}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.updateSettings(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("PATCH /api/settings status=%d body=%s", w.Code, w.Body.String())
	}
	if got := reg.Config().Pet.Model; got != "alpha/gpt-4o" {
		t.Fatalf("registry Pet.Model=%q, want alpha/gpt-4o", got)
	}
	if syncedModel != "alpha/gpt-4o" {
		t.Fatalf("PetSettingsFn received model=%q, want alpha/gpt-4o", syncedModel)
	}
}
