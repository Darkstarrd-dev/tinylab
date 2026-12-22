package localengine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// IsLocalEngineProvider reports whether providerID has an engine binding.
// It is a read-only lookup and does not probe a port or start a process.
func (m *Manager) IsLocalEngineProvider(providerID string) bool {
	_, ok := m.engineForProvider(providerID)
	return ok
}

// EnsureReady starts or switches the engine bound to providerID when needed.
// An unbound provider is a no-op, which lets the proxy avoid all local-engine
// work for ordinary providers. Model changes retain Start's wait_then_reject
// default; callers that explicitly need a forced switch must use Start directly.
func (m *Manager) EnsureReady(ctx context.Context, providerID, modelID string) error {
	engineID, ok := m.engineForProvider(providerID)
	if !ok {
		return nil
	}
	if m.isReadOnly() {
		return ErrReadOnly
	}

	m.mu.Lock()
	inst := m.instances[engineID]
	ready := inst != nil && inst.process != nil && inst.state == StateReady && inst.modelID == modelID
	m.mu.Unlock()
	if ready {
		return nil
	}
	return m.Start(ctx, engineID, StartOptions{ModelID: modelID})
}

// LocalEngineColdStartBudget returns the bounded write-deadline budget for a
// streaming request that needs a start/switch. Zero means the instance is
// already ready for modelID and the normal response path needs no exemption.
func (m *Manager) LocalEngineColdStartBudget(providerID, modelID string) time.Duration {
	engineID, ok := m.engineForProvider(providerID)
	if !ok {
		return 0
	}
	m.mu.Lock()
	inst := m.instances[engineID]
	ready := inst != nil && inst.process != nil && inst.state == StateReady && inst.modelID == modelID
	spec := m.engines[engineID]
	m.mu.Unlock()
	if ready {
		return 0
	}
	startTimeout := spec.StartTimeoutSec
	if startTimeout <= 0 {
		startTimeout = config.DefaultLocalEngineStartTimeoutSec
	}
	healthTimeout := spec.HealthCheck.TimeoutSec
	if healthTimeout <= 0 {
		healthTimeout = 5
	}
	return time.Duration(startTimeout+healthTimeout+5) * time.Second
}

// ShutdownAll stops only processes owned by this Manager. Inactive instances
// are not probed, so shutdown never turns into an external-port diagnostic or
// termination attempt. Read-only mode retains the manager's no-start/no-stop
// guarantee; an app shutdown may still rely on Job Object KILL_ON_JOB_CLOSE
// when the process exits.
func (m *Manager) ShutdownAll(ctx context.Context) error {
	if m.isReadOnly() {
		return ErrReadOnly
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.instances))
	for id := range m.instances {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	sort.Strings(ids)

	var errs []error
	for _, id := range ids {
		spec, ok := m.engine(id)
		if !ok {
			continue
		}
		release, err := m.acquireGroup(ctx, exclusiveGroup(spec))
		if err != nil {
			errs = append(errs, fmt.Errorf("local engine %s: %w", id, err))
			continue
		}
		m.mu.Lock()
		inst := m.instances[id]
		active := inst != nil && inst.process != nil
		m.mu.Unlock()
		if active {
			if err := m.stopManaged(ctx, inst); err != nil && !errors.Is(err, ErrNotRunning) {
				errs = append(errs, fmt.Errorf("local engine %s: %w", id, err))
			}
		}
		release()
	}
	return errors.Join(errs...)
}

func (m *Manager) engineForProvider(providerID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, spec := range m.engines {
		if id == providerID && spec.ProviderID == providerID {
			return id, true
		}
	}
	ids := make([]string, 0, len(m.engines))
	for id := range m.engines {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if m.engines[id].ProviderID == providerID {
			return id, true
		}
	}
	return "", false
}
