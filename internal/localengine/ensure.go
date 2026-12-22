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

func supportsModelOverride(spec config.EngineSpec) bool {
	return overrideAllowed(spec.AllowedOverrides, "--model") || overrideAllowed(spec.AllowedOverrides, "model")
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
	if err := validateStartOptions(StartOptions{ModelID: modelID}); err != nil {
		return err
	}

	m.mu.Lock()
	spec := m.engines[engineID]
	effectiveModelID := ""
	if supportsModelOverride(spec) {
		effectiveModelID = modelID
	}
	inst := m.instances[engineID]
	ready := inst != nil && inst.process != nil && inst.state == StateReady &&
		inst.modelID == effectiveModelID && inst.readyProof && !processChannelClosed(inst.processDone)
	m.mu.Unlock()
	if ready {
		return nil
	}
	if m.isReadOnly() {
		return ErrReadOnly
	}
	return m.Start(ctx, engineID, StartOptions{ModelID: effectiveModelID})
}

// LocalEngineColdStartBudget returns the bounded EnsureReady context budget for
// a request that needs a start/switch. Zero means the instance is already ready
// for modelID. It does not alter the HTTP response write deadline.
func (m *Manager) LocalEngineColdStartBudget(providerID, modelID string) time.Duration {
	engineID, ok := m.engineForProvider(providerID)
	if !ok {
		return 0
	}
	m.mu.Lock()
	spec := m.engines[engineID]
	effectiveModelID := ""
	if supportsModelOverride(spec) {
		effectiveModelID = modelID
	}
	inst := m.instances[engineID]
	ready := inst != nil && inst.process != nil && inst.state == StateReady &&
		inst.modelID == effectiveModelID && inst.readyProof && !processChannelClosed(inst.processDone)
	m.mu.Unlock()
	if ready {
		return 0
	}
	return engineOperationBudget(spec)
}

// LocalEngineControlTimeout returns the common lifecycle budget used by
// Harness start/stop operations. An empty engineID returns the largest budget
// across all engines, which bounds stop-all without an unbounded context.
func (m *Manager) LocalEngineControlTimeout(engineID string) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if engineID != "" {
		if spec, ok := m.engines[engineID]; ok {
			return engineOperationBudget(spec)
		}
		return 0
	}
	var budget time.Duration
	for _, spec := range m.engines {
		if candidate := engineOperationBudget(spec); candidate > budget {
			budget = candidate
		}
	}
	if budget == 0 {
		budget = engineOperationBudget(config.EngineSpec{})
	}
	return budget
}

func engineOperationBudget(spec config.EngineSpec) time.Duration {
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
	ctx, cancel := context.WithTimeout(ctx, m.LocalEngineControlTimeout(""))
	defer cancel()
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
