package harness

import (
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

func TestProviderUpdateReloadsRuntimePrivateNetworkOverlay(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{})
	cfg := env.Reg.Config()
	cfg.Providers[0].SetRuntimeAllowPrivateNetwork(true)
	env.Reg.Reload(&cfg)

	reloads := 0
	env.Reg.SetReloadHook(func(cfg *config.Config) {
		reloads++
		for i := range cfg.Providers {
			allowed := strings.HasPrefix(cfg.Providers[i].BaseURL, "http://127.0.0.1:")
			cfg.Providers[i].SetRuntimeAllowPrivateNetwork(allowed)
		}
	})

	nonLoopback := "http://192.168.1.20:1"
	if _, apiErr := env.Svc.ProviderUpdate("prov-test", ProviderPatch{BaseURL: &nonLoopback}); apiErr != nil {
		t.Fatalf("provider_update to non-loopback: %v", apiErr)
	}
	if reloads != 1 {
		t.Fatalf("reload hook calls = %d, want 1", reloads)
	}
	provider, ok := env.Reg.GetProvider("prov-test")
	if !ok {
		t.Fatal("updated provider disappeared")
	}
	if provider.PrivateNetworkAllowed() {
		t.Fatal("non-loopback BaseURL retained runtime private-network permission")
	}
	if provider.AllowPrivateNetwork {
		t.Fatal("runtime overlay was persisted as AllowPrivateNetwork")
	}

	loopback := "http://127.0.0.1:1"
	if _, apiErr := env.Svc.ProviderUpdate("prov-test", ProviderPatch{BaseURL: &loopback}); apiErr != nil {
		t.Fatalf("provider_update back to loopback: %v", apiErr)
	}
	if reloads != 2 {
		t.Fatalf("reload hook calls = %d, want 2", reloads)
	}
	provider, _ = env.Reg.GetProvider("prov-test")
	if !provider.PrivateNetworkAllowed() {
		t.Fatal("loopback BaseURL did not recompute runtime private-network permission")
	}
}
