//go:build !tray

package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/registry"
)

type fakeAppLocalEngineManager struct {
	shutdownCalls int
	readOnly      bool
}

func (f *fakeAppLocalEngineManager) EnsureReady(context.Context, string, string) error { return nil }
func (f *fakeAppLocalEngineManager) ShutdownAll(context.Context) error {
	f.shutdownCalls++
	return nil
}
func (f *fakeAppLocalEngineManager) SetReadOnly(value bool) { f.readOnly = value }

func TestShutdown_CallsLocalEngineShutdown(t *testing.T) {
	manager := &fakeAppLocalEngineManager{}
	a := &App{logger: console.New(100), localEngineManager: manager}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if manager.shutdownCalls != 1 {
		t.Fatalf("ShutdownAll calls = %d, want 1", manager.shutdownCalls)
	}
}

func TestRecordLocalEngineModelPersistsDiscoveredModel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Providers = []config.Provider{
		{ID: "local", Name: "LocalEngine", Prefix: "local", APIType: config.APITypeLocalEngine, IsActive: true},
		{ID: "ordinary", Name: "Ordinary", Prefix: "ordinary", APIType: "openai", IsActive: true},
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	a := &App{reg: registry.New(cfg), configPath: path, logger: console.New(100)}

	a.recordLocalEngineModel("local", "real-model")
	a.recordLocalEngineModel("ordinary", "ignored-model")

	local, ok := a.reg.GetProvider("local")
	if !ok || len(local.Models) != 1 || local.Models[0].ID != "real-model" {
		t.Fatalf("discovered model was not added: %+v", local)
	}
	ordinary, _ := a.reg.GetProvider("ordinary")
	if len(ordinary.Models) != 0 {
		t.Fatalf("ordinary provider was changed: %+v", ordinary.Models)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "real-model") || strings.Contains(string(data), "ignored-model") {
		t.Fatalf("persisted config does not match discovered models:\n%s", data)
	}
}

func TestEnableManagedLocalProviderNetwork(t *testing.T) {
	cfg := &config.Config{
		LocalEngines: config.LocalEnginesConfig{
			Enabled: true,
			Engines: config.EngineMap{
				"engine":        {ID: "engine", ProviderID: "local", Executable: "fake", Port: 19112},
				"remote-engine": {ID: "remote-engine", ProviderID: "remote", Executable: "fake", Port: 19113},
			},
		},
		Providers: []config.Provider{
			{ID: "local", BaseURL: "http://127.0.0.1:19112"},
			{ID: "remote", BaseURL: "https://example.com"},
			{ID: "unbound", BaseURL: "http://localhost:19112"},
		},
	}
	enableManagedLocalProviderNetwork(cfg)
	if !cfg.Providers[0].PrivateNetworkAllowed() || cfg.Providers[0].AllowPrivateNetwork {
		t.Fatal("bound loopback provider was not allowed private network access")
	}
	if cfg.Providers[1].PrivateNetworkAllowed() || cfg.Providers[2].PrivateNetworkAllowed() {
		t.Fatal("unbound or non-loopback provider policy was changed")
	}
	cfg.Providers[0].BaseURL = "http://192.168.1.20:19112"
	enableManagedLocalProviderNetwork(cfg)
	if cfg.Providers[0].PrivateNetworkAllowed() {
		t.Fatal("BaseURL change to non-loopback retained private-network permission")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"allowPrivateNetwork":true`) {
		t.Fatal("runtime private-network overlay leaked into persisted provider config")
	}
	cfg.LocalEngines.Enabled = false
	enableManagedLocalProviderNetwork(cfg)
	if cfg.Providers[0].PrivateNetworkAllowed() {
		t.Fatal("private-network permission remained after local engines were disabled")
	}
}

func TestSyncLocalEngineProviderEnabledAndDisabled(t *testing.T) {
	off := false
	cfg := &config.Config{
		LocalEngines: config.LocalEnginesConfig{
			Enabled: true,
			Engines: config.EngineMap{
				"llama-qwen35-256": {ID: "llama-qwen35-256", Executable: "fake", Port: 19201},
				"strata-qwen4-384": {ID: "strata-qwen4-384", Enabled: &off, Executable: "fake", Port: 19202},
			},
		},
	}
	enableManagedLocalProviderNetwork(cfg)
	var found *config.Provider
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == config.LocalEngineProviderID {
			found = &cfg.Providers[i]
		}
	}
	if found == nil || !found.IsActive || found.Prefix != config.LocalEngineProviderID {
		t.Fatalf("expected active unified localengine provider, got %+v", found)
	}
	if len(found.Models) != 1 || found.Models[0].ID != "llama-qwen35-256" {
		t.Fatalf("expected only enabled engine model, got %+v", found.Models)
	}

	// Disabling global localEngines removes the unified provider
	cfg.LocalEngines.Enabled = false
	enableManagedLocalProviderNetwork(cfg)
	for _, p := range cfg.Providers {
		if p.ID == config.LocalEngineProviderID {
			t.Fatalf("localengine provider must be removed when localEngines.enabled=false")
		}
	}
}
