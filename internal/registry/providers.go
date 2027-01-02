package registry

import (
	"fmt"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/keystate"
)

// --- Providers ---

func (r *Registry) ListProviders() []config.Provider {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	out := make([]config.Provider, len(r.config.Providers))
	copy(out, r.config.Providers)
	return out
}

// HasProvider reports whether a provider with the given ID already exists.
func (r *Registry) HasProvider(id string) bool {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	_, ok := r.providerIndexByIDLocked(id)
	return ok
}

func (r *Registry) GetProvider(id string) (*config.Provider, bool) {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	idx, ok := r.providerIndexByIDLocked(id)
	if !ok {
		return nil, false
	}
	p := r.config.Providers[idx]
	return &p, true
}

// GetProviderByPrefix finds a provider by its prefix string.
func (r *Registry) GetProviderByPrefix(prefix string) (*config.Provider, bool) {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	idx, ok := r.providerIndexByPrefixLocked(prefix)
	if !ok {
		return nil, false
	}
	p := r.config.Providers[idx]
	return &p, true
}

func (r *Registry) AddProvider(p config.Provider) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	r.config.Providers = append(r.config.Providers, p)
	r.rebuildProviderIndexesLocked()

	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	for _, k := range p.Keys {
		r.states[p.ID+"/"+k.ID] = &keystate.KeyRuntimeState{
			ModelLocks:  make(map[string]time.Time),
			ModelStatus: make(map[string]string),
			ModelErrors: make(map[string]string),
		}
	}
}

// UpsertProvider inserts p, or — when a provider with the same ID already
// exists — replaces it IN PLACE. It is the refresh path for dynamically
// bridged providers (jethub accounts) whose Keys/Models change
// on every sync: unlike DeleteProvider+AddProvider it never fires the
// stale-reference sweep, because a refresh keeps the provider registered —
// combo/quickslot refs that resolved before the refresh must survive it
// (regression 2026-10-02: the delete+add cycle swept {prefix}/{model} refs
// out of combos at every startup sync).
//
// Callers preserve user-mutable overrides (rotation strategy, retry/cooldown
// overrides, …) on p before upserting, exactly as with UpdateProvider.
func (r *Registry) UpsertProvider(p config.Provider) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	replaced := false
	for i := range r.config.Providers {
		if r.config.Providers[i].ID == p.ID {
			r.config.Providers[i] = p
			replaced = true
			break
		}
	}
	if !replaced {
		r.config.Providers = append(r.config.Providers, p)
	}
	r.rebuildProviderIndexesLocked()
	// Reconcile per-key runtime state with the new key set: keep states of
	// surviving keys (cooldown/lock/backoff survive a refresh), init the new
	// ones, drop the vanished ones.
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	live := make(map[string]bool, len(p.Keys))
	for _, k := range p.Keys {
		key := p.ID + "/" + k.ID
		live[key] = true
		if _, ok := r.states[key]; !ok {
			r.states[key] = &keystate.KeyRuntimeState{
				ModelLocks:  make(map[string]time.Time),
				ModelStatus: make(map[string]string),
				ModelErrors: make(map[string]string),
			}
		}
	}
	prefix := p.ID + "/"
	for key := range r.states {
		if strings.HasPrefix(key, prefix) && !live[key] {
			delete(r.states, key)
		}
	}
}

func (r *Registry) UpdateProvider(id string, updates config.Provider) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i := range r.config.Providers {
		if r.config.Providers[i].ID == id {
			r.config.Providers[i].Name = updates.Name
			r.config.Providers[i].Prefix = updates.Prefix
			r.config.Providers[i].BaseURL = updates.BaseURL
			r.config.Providers[i].APIType = updates.APIType
			r.config.Providers[i].IsActive = updates.IsActive
			r.config.Providers[i].RotationStrategy = updates.RotationStrategy
			r.config.Providers[i].StickyLimit = updates.StickyLimit
			r.config.Providers[i].InjectStreamOpts = updates.InjectStreamOpts
			r.config.Providers[i].NormalizeStreamChunks = updates.NormalizeStreamChunks
			r.config.Providers[i].UseProxy = updates.UseProxy
			r.config.Providers[i].AllowPrivateNetwork = updates.AllowPrivateNetwork
			r.config.Providers[i].UseCustomHeaders = updates.UseCustomHeaders
			r.config.Providers[i].CustomHeaders = updates.CustomHeaders
			r.config.Providers[i].HardLimit = updates.HardLimit
			r.config.Providers[i].MaxRetriesOverride = updates.MaxRetriesOverride
			r.config.Providers[i].RetryIntervalOverrideSec = updates.RetryIntervalOverrideSec
			r.config.Providers[i].CooldownOverrideSec = updates.CooldownOverrideSec
			r.config.Providers[i].StreamTTFBTimeoutSec = updates.StreamTTFBTimeoutSec
			r.config.Providers[i].StreamIdleTimeoutSec = updates.StreamIdleTimeoutSec
			// 注意：Keys 和 Models 不在此更新——前者通过 createKey/updateKey/deleteKey
			// API 操作，后者通过 addProviderModel 等 API 操作，避免误覆盖。
			r.rebuildProviderIndexesLocked()
			return true
		}
	}
	return false
}

func (r *Registry) DeleteProvider(id string) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i, p := range r.config.Providers {
		if p.ID == id {
			r.config.Providers = append(r.config.Providers[:i], r.config.Providers[i+1:]...)
			r.rebuildProviderIndexesLocked()

			r.sweepStaleRefsLocked()

			r.stateMu.Lock()
			for _, k := range p.Keys {
				delete(r.states, stateKey(id, k.ID))
			}
			r.stateMu.Unlock()

			return true
		}
	}
	return false
}

// UpdateProviderStrategy updates per-provider rotation strategy override.
func (r *Registry) UpdateProviderStrategy(providerID, strategy string, stickyLimit int) bool {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	for i := range r.config.Providers {
		if r.config.Providers[i].ID == providerID {
			r.config.Providers[i].RotationStrategy = strategy
			r.config.Providers[i].StickyLimit = stickyLimit
			return true
		}
	}
	return false
}

// ReorderProvider moves the provider with the given ID to targetIndex (1-indexed).
// Remaining providers shift according to the yield/insertion rule.
func (r *Registry) ReorderProvider(id string, targetIndex int) error {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()

	providers := r.config.Providers
	n := len(providers)
	if targetIndex < 1 || targetIndex > n {
		return fmt.Errorf("target index %d out of range [1, %d]", targetIndex, n)
	}

	var target *config.Provider
	var locals, ordinary []config.Provider
	for _, p := range providers {
		if p.IsLocalEngine() {
			locals = append(locals, p)
			continue
		}
		ordinary = append(ordinary, p)
		if p.ID == id {
			target = &ordinary[len(ordinary)-1]
		}
	}
	if target == nil {
		for _, p := range locals {
			if p.ID == id {
				return fmt.Errorf("local engine provider %s cannot be reordered", id)
			}
		}
		return fmt.Errorf("provider %s not found", id)
	}

	// The UI always displays local engine providers first. Reorder indices are
	// display indices, so skip the pinned prefix when inserting an ordinary card.
	newIdx := targetIndex - 1 - len(locals)
	if newIdx < 0 || newIdx > len(ordinary) {
		return fmt.Errorf("target index %d is before the local engine providers", targetIndex)
	}
	oldIdx := -1
	for i := range ordinary {
		if ordinary[i].ID == id {
			oldIdx = i
			break
		}
	}
	if oldIdx == newIdx {
		return nil
	}

	targetProv := ordinary[oldIdx]
	ordinary = append(ordinary[:oldIdx], ordinary[oldIdx+1:]...)
	if newIdx > len(ordinary) {
		newIdx = len(ordinary)
	}
	ordinary = append(ordinary[:newIdx], append([]config.Provider{targetProv}, ordinary[newIdx:]...)...)
	providers = append(append([]config.Provider{}, locals...), ordinary...)

	r.config.Providers = providers
	r.rebuildProviderIndexesLocked()
	return nil
}
