package pet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	domainpet "github.com/tinylab/tinylab/internal/pet"
	"github.com/tinylab/tinylab/internal/registry"
)

func TestPatchConfig_ModelUpdatesAndBroadcasts(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfgPath := filepath.Join(dir, "config.yaml")
	reg := registry.New(cfg)
	svc := domainpet.NewService(filepath.Join(dir, "pets"), cfg.Pet, nil, nil)
	h := NewHandler(&apibase.Deps{
		Reg:        reg,
		ConfigPath: cfgPath,
	}, svc)

	r := chi.NewRouter()
	r.Route("/api/pet", func(r chi.Router) {
		h.Register(r, nil)
	})

	ch, unsub := svc.Subscribe()
	defer unsub()

	req := httptest.NewRequest(http.MethodPatch, "/api/pet/config", strings.NewReader(`{"model":"  alpha/gpt-4o-mini  "}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("PATCH /api/pet/config status=%d body=%s", w.Code, w.Body.String())
	}
	var snap domainpet.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Config.Model != "alpha/gpt-4o-mini" {
		t.Fatalf("expected trimmed model=alpha/gpt-4o-mini, got %q", snap.Config.Model)
	}
	if reg.Config().Pet.Model != "alpha/gpt-4o-mini" {
		t.Fatalf("registry Pet.Model not updated: %q", reg.Config().Pet.Model)
	}

	select {
	case ev := <-ch:
		if ev.Config.Model != "alpha/gpt-4o-mini" {
			t.Fatalf("SSE broadcast missing model: %+v", ev.Config)
		}
	default:
		t.Fatal("expected SSE broadcast on pet model update")
	}

	// 验证清空回自动跟随
	reqClear := httptest.NewRequest(http.MethodPatch, "/api/pet/config", strings.NewReader(`{"model":""}`))
	reqClear.Header.Set("Content-Type", "application/json")
	wClear := httptest.NewRecorder()
	r.ServeHTTP(wClear, reqClear)
	if wClear.Code != http.StatusOK {
		t.Fatalf("PATCH clear model status=%d body=%s", wClear.Code, wClear.Body.String())
	}
	if svc.Snapshot().Config.Model != "" {
		t.Fatalf("expected cleared model, got %q", svc.Snapshot().Config.Model)
	}
}
