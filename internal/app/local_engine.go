package app

import (
	"context"
	"net"
	"net/url"
	"strings"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/localengine"
)

// localEngineManager is the app-owned lifecycle surface. The concrete
// *localengine.Manager satisfies it; the interface keeps shutdown tests fake.
type localEngineManager interface {
	EnsureReady(context.Context, string, string) error
	ShutdownAll(context.Context) error
	SetReadOnly(bool)
}

type localEngineReloader interface {
	ReloadEngines(map[string]config.EngineSpec)
}

// applyLocalEnginesConfig hot-applies localEngines.enabled and engine specs
// into the running Manager, proxy handler, and Harness service without
// requiring a TinyLab restart.
func (a *App) applyLocalEnginesConfig(lc config.LocalEnginesConfig) {
	a.localEngineMu.Lock()
	defer a.localEngineMu.Unlock()

	if !lc.Enabled {
		if a.proxyHandler != nil {
			a.proxyHandler.SetLocalEngineEnsurer(nil)
		}
		if a.harnessService != nil {
			a.harnessService.SetLocalEngine(nil)
		}
		return
	}

	readOnly := false
	if a.reg != nil {
		readOnly = a.reg.Config().Harness.ReadOnly
	}
	if a.localEngineManager == nil {
		a.localEngineManager = localengine.NewManager(
			localengine.WithEngines(lc.Engines),
			localengine.WithReadOnly(readOnly),
		)
	} else {
		if reloader, ok := a.localEngineManager.(localEngineReloader); ok {
			reloader.ReloadEngines(lc.Engines)
		}
		a.localEngineManager.SetReadOnly(readOnly)
	}

	if a.proxyHandler != nil {
		a.proxyHandler.SetLocalEngineEnsurer(a.localEngineManager)
	}
	if a.harnessService != nil {
		view, _ := a.localEngineManager.(harness.LocalEngineView)
		a.harnessService.SetLocalEngine(view)
	}
}

// enableManagedLocalProviderNetwork opts only loopback providers explicitly
// bound to a local engine into private-network management probes. Other
// providers and non-loopback BaseURLs retain their existing policy.
func enableManagedLocalProviderNetwork(cfg *config.Config) {
	if cfg == nil {
		return
	}
	// Clear the overlay first so disabling/unbinding local engines cannot
	// leave a process-local private-network permission behind.
	for i := range cfg.Providers {
		cfg.Providers[i].SetRuntimeAllowPrivateNetwork(false)
	}
	if !cfg.LocalEngines.Enabled {
		return
	}
	for i := range cfg.Providers {
		provider := &cfg.Providers[i]
		u, err := url.Parse(provider.BaseURL)
		if err != nil || !isLoopbackHostname(u.Hostname()) {
			continue
		}
		for _, spec := range cfg.LocalEngines.Engines {
			if spec.ProviderID == provider.ID {
				provider.SetRuntimeAllowPrivateNetwork(true)
				break
			}
		}
	}
}

// recordLocalEngineModel persists a model discovered through a successful
// managed local-engine call. The proxy supplies the resolved upstream model ID;
// aliases and manually-created records retain their existing API behavior.
func (a *App) recordLocalEngineModel(providerID, modelID string) {
	if modelID == "" {
		return
	}
	a.localEngineModelSaveMu.Lock()
	defer a.localEngineModelSaveMu.Unlock()

	p, ok := a.reg.GetProvider(providerID)
	if !ok || !p.IsLocalEngine() {
		return
	}
	for _, model := range p.Models {
		if model.ID == modelID {
			return
		}
	}
	if !a.reg.AddModel(providerID, config.ModelDef{ID: modelID}) {
		a.logger.Warn("failed to add discovered local engine model %s/%s", providerID, modelID)
		return
	}
	cfg := a.reg.Config()
	if err := config.Save(a.configPath, &cfg); err != nil {
		a.logger.Warn("failed to save discovered local engine model %s/%s: %v", providerID, modelID, err)
		return
	}
	a.reg.Reload(&cfg)
}

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
