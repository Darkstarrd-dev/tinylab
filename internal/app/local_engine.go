package app

import (
	"context"
	"net"
	"net/url"
	"strings"

	"github.com/tinylab/tinylab/internal/config"
)

// localEngineManager is the app-owned lifecycle surface. The concrete
// *localengine.Manager satisfies it; the interface keeps shutdown tests fake.
type localEngineManager interface {
	EnsureReady(context.Context, string, string) error
	ShutdownAll(context.Context) error
	SetReadOnly(bool)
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

func isLoopbackHostname(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
