package providers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/registry"
)

func newTestProvidersHandler(t *testing.T, p config.Provider) (*chi.Mux, *registry.Registry) {
	t.Helper()
	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	if p.ID != "" {
		reg.AddProvider(p)
	}
	deps := &apibase.Deps{
		Reg:        reg,
		ConfigPath: filepath.Join(t.TempDir(), "config.yaml"),
		Logger:     console.New(100),
	}
	h := NewHandler(deps)
	r := chi.NewRouter()
	h.Register(r)
	return r, reg
}

func TestUpdateModelImgProtocol(t *testing.T) {
	prov := config.Provider{
		ID:       "p1",
		Name:     "Provider 1",
		Prefix:   "p1",
		BaseURL:  "https://api.example.com",
		APIType:  "openai-compatible",
		IsActive: true,
		Models: []config.ModelDef{
			{ID: "m-img", Kind: "image", ImgProtocol: "gpt"},
		},
	}
	r, reg := newTestProvidersHandler(t, prov)

	cases := []struct {
		name       string
		model      string
		protocol   string
		wantStatus int
		wantProto  string
	}{
		{"sensenova protocol", "m-img", "sensenova", http.StatusOK, "sensenova"},
		{"modelscope protocol", "m-img", "modelscope", http.StatusOK, "modelscope"},
		{"xai protocol", "m-img", "xai", http.StatusOK, "xai"},
		{"gpt protocol", "m-img", "gpt", http.StatusOK, "gpt"},
		{"invalid protocol", "m-img", "dall-e-3", http.StatusBadRequest, "gpt"},
		{"missing model", "", "sensenova", http.StatusBadRequest, "gpt"},
		{"unknown model", "m-unknown", "sensenova", http.StatusNotFound, "gpt"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]string{
				"model":       tc.model,
				"imgProtocol": tc.protocol,
			}
			data, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPatch, "/providers/p1/models/imgProtocol", bytes.NewReader(data))
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, req)

			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rr.Code, tc.wantStatus, rr.Body.String())
			}

			if tc.wantStatus == http.StatusOK {
				// Verify in registry
				p, ok := reg.GetProvider("p1")
				if !ok {
					t.Fatalf("provider p1 not found")
				}
				for _, m := range p.Models {
					if m.ID == tc.model && m.ImgProtocol != tc.wantProto {
						t.Errorf("model imgProtocol = %q, want %q", m.ImgProtocol, tc.wantProto)
					}
				}
			}
		})
	}
}

func TestCreateLocalEngineProviderWithoutFields(t *testing.T) {
	r, reg := newTestProvidersHandler(t, config.Provider{})
	req := httptest.NewRequest(http.MethodPost, "/providers", bytes.NewBufferString(`{"apiType":"local-engine"}`))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d; body = %s", rr.Code, http.StatusCreated, rr.Body.String())
	}
	var dto ProviderDTO
	if err := json.NewDecoder(rr.Body).Decode(&dto); err != nil {
		t.Fatal(err)
	}
	if dto.Name != "LocalEngine" || dto.APIType != config.APITypeLocalEngine || dto.Prefix == "" {
		t.Fatalf("unexpected local provider DTO: %+v", dto)
	}
	p, ok := reg.GetProvider(dto.ID)
	if !ok || !p.IsLocalEngine() || p.Name != "LocalEngine" {
		t.Fatalf("local provider was not persisted: %+v", p)
	}
}

func TestBindLocalEngineProvider(t *testing.T) {
	r, reg := newTestProvidersHandler(t, config.Provider{})
	createReq := httptest.NewRequest(http.MethodPost, "/providers", bytes.NewBufferString(`{"apiType":"local-engine"}`))
	createRR := httptest.NewRecorder()
	r.ServeHTTP(createRR, createReq)
	if createRR.Code != http.StatusCreated {
		t.Fatalf("create status = %d; body = %s", createRR.Code, createRR.Body.String())
	}
	var dto ProviderDTO
	if err := json.NewDecoder(createRR.Body).Decode(&dto); err != nil {
		t.Fatal(err)
	}
	cfg := reg.Config()
	cfg.LocalEngines.Enabled = true
	cfg.LocalEngines.Engines = config.EngineMap{
		"engine-1": {ID: "engine-1", Executable: "fake", Host: "127.0.0.1", Port: 19091},
	}
	reg.Reload(&cfg)

	req := httptest.NewRequest(http.MethodPost, "/providers/"+dto.ID+"/local-engine/bind", bytes.NewBufferString(`{"engineId":"engine-1"}`))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("bind status = %d, want %d; body = %s", rr.Code, http.StatusOK, rr.Body.String())
	}
	cfg = reg.Config()
	spec := cfg.LocalEngines.Engines["engine-1"]
	if spec.ProviderID != dto.ID {
		t.Fatalf("engine binding = %q, want %q", spec.ProviderID, dto.ID)
	}
	p, _ := reg.GetProvider(dto.ID)
	if p.BaseURL != "http://127.0.0.1:19091" {
		t.Fatalf("derived base URL = %q", p.BaseURL)
	}
}

func TestCreateLocalEngineProviderWithEngineIDPersistsBinding(t *testing.T) {
	r, reg := newTestProvidersHandler(t, config.Provider{})
	cfg := reg.Config()
	cfg.LocalEngines.Enabled = true
	cfg.LocalEngines.Engines = config.EngineMap{
		"engine-1": {ID: "engine-1", Executable: "fake", Host: "127.0.0.1", Port: 19092},
	}
	reg.Reload(&cfg)

	req := httptest.NewRequest(http.MethodPost, "/providers", bytes.NewBufferString(`{"apiType":"local-engine","engineId":"engine-1"}`))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d; body = %s", rr.Code, http.StatusCreated, rr.Body.String())
	}
	var dto ProviderDTO
	if err := json.NewDecoder(rr.Body).Decode(&dto); err != nil {
		t.Fatal(err)
	}
	if dto.LocalEngineID != "engine-1" {
		t.Fatalf("dto.LocalEngineID = %q, want engine-1", dto.LocalEngineID)
	}
	cfg = reg.Config()
	spec := cfg.LocalEngines.Engines["engine-1"]
	if spec.ProviderID != dto.ID {
		t.Fatalf("persisted engine binding = %q, want %q", spec.ProviderID, dto.ID)
	}
	p, ok := reg.GetProvider(dto.ID)
	if !ok || p.BaseURL != "http://127.0.0.1:19092" {
		t.Fatalf("derived base URL = %q, ok=%v", p.BaseURL, ok)
	}
}
