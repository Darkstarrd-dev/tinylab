package localengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const defaultLogCapacity = 256

type flight struct {
	done chan struct{}
	err  error
}

type managedInstance struct {
	id          string
	spec        config.EngineSpec
	profile     string
	modelID     string
	process     Process
	state       State
	pid         uint32
	endpoint    string
	lastErr     error
	startedAt   time.Time
	updatedAt   time.Time
	fingerprint string
	processDone chan struct{}
	readyProof  bool
	logs        *BoundedLog
}

// Manager serializes lifecycle operations without holding its mutex during
// process or network calls. Each exclusive group has a channel semaphore and
// each identical request has a singleflight entry.
type Manager struct {
	mu          sync.Mutex
	engines     map[string]config.EngineSpec
	instances   map[string]*managedInstance
	groups      map[string]chan struct{}
	flights     map[string]*flight
	starter     Starter
	portProbe   PortProbe
	health      HealthChecker
	readOnly    bool
	logCapacity int
	globalLog   *BoundedLog
}

// Option configures a Manager before it is used.
type Option func(*Manager)

func WithStarter(starter Starter) Option {
	return func(m *Manager) {
		if starter != nil {
			m.starter = starter
		}
	}
}

func WithPortProbe(probe PortProbe) Option {
	return func(m *Manager) {
		if probe != nil {
			m.portProbe = probe
		}
	}
}

func WithHealthChecker(checker HealthChecker) Option {
	return func(m *Manager) {
		if checker != nil {
			m.health = checker
		}
	}
}

func WithReadOnly(readOnly bool) Option {
	return func(m *Manager) { m.readOnly = readOnly }
}

func WithLogCapacity(capacity int) Option {
	return func(m *Manager) {
		if capacity > 0 {
			m.logCapacity = capacity
		}
	}
}

// WithEngines registers valid or invalid specs for later strict validation at
// the operation boundary. Register is preferable when construction errors must
// be returned immediately.
func WithEngines(engines map[string]config.EngineSpec) Option {
	return func(m *Manager) {
		for id, spec := range engines {
			spec.ID = id
			m.engines[id] = cloneEngineSpec(spec)
			m.instances[id] = newManagedInstance(id, spec, m.logCapacity)
		}
	}
}

func NewManager(options ...Option) *Manager {
	probe := &SystemProbe{}
	m := &Manager{
		engines:     make(map[string]config.EngineSpec),
		instances:   make(map[string]*managedInstance),
		groups:      make(map[string]chan struct{}),
		flights:     make(map[string]*flight),
		starter:     defaultStarter(),
		portProbe:   probe,
		health:      probe,
		logCapacity: defaultLogCapacity,
	}
	m.globalLog = NewBoundedLog(m.logCapacity)
	for _, option := range options {
		if option != nil {
			option(m)
		}
	}
	m.globalLog = NewBoundedLog(m.logCapacity)
	return m
}

// Register adds an engine definition. An active instance cannot be replaced.
func (m *Manager) Register(spec config.EngineSpec) error {
	if spec.ID == "" {
		return fmt.Errorf("local engine id is required")
	}
	if err := config.ValidateEngineSpec(&spec); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst := m.instances[spec.ID]; inst != nil && inst.process != nil {
		return fmt.Errorf("local engine %q is active", spec.ID)
	}
	m.engines[spec.ID] = cloneEngineSpec(spec)
	m.instances[spec.ID] = newManagedInstance(spec.ID, spec, m.logCapacity)
	return nil
}

// ReloadEngines updates the configured engine definitions in place without
// terminating running processes. Newly added engines become immediately
// visible; removed stopped engines are pruned while active ones keep process
// ownership until stopped.
func (m *Manager) ReloadEngines(engines map[string]config.EngineSpec) {
	m.mu.Lock()
	defer m.mu.Unlock()

	seen := make(map[string]bool, len(engines))
	for id, spec := range engines {
		if id == "" {
			continue
		}
		seen[id] = true
		spec.ID = id
		cloned := cloneEngineSpec(spec)
		m.engines[id] = cloned
		if inst := m.instances[id]; inst != nil {
			inst.spec = cloned
			if inst.process == nil {
				inst.endpoint = endpointFor(cloned)
				inst.updatedAt = time.Now()
			}
		} else {
			m.instances[id] = newManagedInstance(id, cloned, m.logCapacity)
		}
	}
	for id, inst := range m.instances {
		if seen[id] {
			continue
		}
		delete(m.engines, id)
		if inst == nil || inst.process == nil {
			delete(m.instances, id)
		}
	}
}

func (m *Manager) SetReadOnly(readOnly bool) {
	m.mu.Lock()
	m.readOnly = readOnly
	m.mu.Unlock()
}

func (m *Manager) isReadOnly() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readOnly
}

// Start starts or switches an engine. With no options it selects the default
// profile. Concurrent identical requests share one singleflight execution.
func (m *Manager) Start(ctx context.Context, engineID string, options ...StartOptions) error {
	if len(options) > 1 {
		return fmt.Errorf("Start accepts at most one StartOptions value")
	}
	var opts StartOptions
	if len(options) == 1 {
		opts = options[0]
	}
	if err := validateStartOptions(opts); err != nil {
		return err
	}
	if m.isReadOnly() {
		return ErrReadOnly
	}
	key := "start:" + engineID + ":" + requestFingerprint(opts)
	return m.doFlight(ctx, key, func() error {
		if m.isReadOnly() {
			return ErrReadOnly
		}
		spec, ok := m.engine(engineID)
		if !ok {
			return fmt.Errorf("%w: %s", ErrEngineNotFound, engineID)
		}
		if !spec.IsEnabled() {
			return fmt.Errorf("%w: %s", ErrEngineDisabled, engineID)
		}
		ctx, cancel := context.WithTimeout(ctx, engineOperationBudget(spec))
		defer cancel()
		group := exclusiveGroup(spec)
		release, err := m.acquireGroup(ctx, group)
		if err != nil {
			return err
		}
		defer release()
		return m.startInGroup(ctx, engineID, spec, opts)
	})
}

// Stop terminates only an instance owned by this Manager. The optional force
// argument is accepted for Harness call-site symmetry; stopping an owned job is
// always the explicit Stop operation and never targets an external PID.
func (m *Manager) Stop(ctx context.Context, engineID string, _ ...bool) error {
	if m.isReadOnly() {
		return ErrReadOnly
	}
	return m.doFlight(ctx, "stop:"+engineID, func() error {
		if m.isReadOnly() {
			return ErrReadOnly
		}
		spec, ok := m.engine(engineID)
		if !ok {
			return fmt.Errorf("%w: %s", ErrEngineNotFound, engineID)
		}
		if !spec.IsEnabled() {
			return fmt.Errorf("%w: %s", ErrEngineDisabled, engineID)
		}
		ctx, cancel := context.WithTimeout(ctx, engineOperationBudget(spec))
		defer cancel()
		release, err := m.acquireGroup(ctx, exclusiveGroup(spec))
		if err != nil {
			return err
		}
		defer release()
		m.mu.Lock()
		inst := m.instances[engineID]
		m.mu.Unlock()
		if inst == nil {
			return fmt.Errorf("%w: %s", ErrEngineNotFound, engineID)
		}
		return m.stopManaged(ctx, inst)
	})
}

func (m *Manager) startInGroup(ctx context.Context, engineID string, spec config.EngineSpec, opts StartOptions) error {
	launch, err := makeLaunch(engineID, spec, opts)
	if err != nil {
		m.noteStartFailure(engineID, err)
		return err
	}
	fingerprint := launchFingerprint(launch)

	m.mu.Lock()
	current := m.instances[engineID]
	if current == nil {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrEngineNotFound, engineID)
	}
	currentActive := current.process != nil
	currentState := current.state
	currentFingerprint := current.fingerprint
	currentReadyProof := current.readyProof && !processChannelClosed(current.processDone)
	m.mu.Unlock()

	if currentActive && !opts.ForceSwitch && currentState != StateError {
		if currentState == StateExternalOccupied {
			return fmt.Errorf("%w: %s", ErrExternalOccupied, engineID)
		}
		if currentFingerprint == fingerprint {
			if currentState == StateReady && currentReadyProof {
				return nil
			}
			return fmt.Errorf("%w: engine %s is not ready", ErrHealthTimeout, engineID)
		}
		return fmt.Errorf("%w: engine %s in group %s", ErrSwitchRejected, engineID, exclusiveGroup(spec))
	}

	conflicts := m.groupConflicts(exclusiveGroup(spec), engineID)
	if len(conflicts) > 0 && !opts.ForceSwitch {
		return fmt.Errorf("%w: group %s has an active engine", ErrSwitchRejected, exclusiveGroup(spec))
	}

	// Do not stop a working old engine just to discover that this manager has
	// no runner. The target preflight has already completed in makeLaunch.
	if m.starter == nil {
		err := ErrUnsupportedPlatform
		m.noteStartFailure(engineID, err)
		return err
	}

	toStop := append([]*managedInstance(nil), conflicts...)
	if currentActive && (opts.ForceSwitch || currentState == StateError || currentFingerprint != fingerprint) {
		toStop = append(toStop, current)
	}

	status, err := m.portProbe.Probe(ctx, launch.Engine.Host, launch.Engine.Port)
	if err != nil {
		m.noteStartFailure(engineID, err)
		return err
	}
	if status.Occupied {
		// A managed instance that is about to be stopped is not an external
		// occupant. This lets forceSwitch reach the stop step for same-group,
		// same-port engines while still rejecting every other owner.
		if err := m.checkStartPortOwner(status, current, toStop); err != nil {
			m.markExternal(engineID, err)
			return err
		}
	}

	for _, inst := range toStop {
		if m.isReadOnly() {
			return ErrReadOnly
		}
		if err := m.stopManaged(ctx, inst); err != nil {
			return err
		}
	}

	// A new external listener may have appeared while the old job was stopped.
	// Re-check before creating the target process.
	status, err = m.portProbe.Probe(ctx, launch.Engine.Host, launch.Engine.Port)
	if err != nil {
		m.noteStartFailure(engineID, err)
		return err
	}
	if status.Occupied {
		if err := m.checkPortOwner(status, nil); err != nil {
			m.markExternal(engineID, err)
			return err
		}
	}
	if m.isReadOnly() {
		return ErrReadOnly
	}

	m.mu.Lock()
	inst := m.instances[engineID]
	inst.state = StateStarting
	inst.profile = launch.ProfileName
	inst.modelID = launch.ModelID
	inst.lastErr = nil
	inst.fingerprint = fingerprint
	inst.readyProof = false
	inst.updatedAt = time.Now()
	inst.logs.Append(LogEntry{Level: "info", Message: "starting"})
	m.mu.Unlock()

	process, err := m.starter.Start(ctx, launch)
	if err != nil {
		m.noteStartFailure(engineID, err)
		return err
	}
	if process == nil {
		err := fmt.Errorf("starter returned a nil process")
		m.noteStartFailure(engineID, err)
		return err
	}

	m.mu.Lock()
	inst = m.instances[engineID]
	inst.process = process
	inst.pid = process.PID()
	inst.state = StateStarting
	inst.processDone = make(chan struct{})
	inst.readyProof = false
	inst.startedAt = time.Now()
	inst.updatedAt = inst.startedAt
	inst.logs.Append(LogEntry{Level: "info", Message: fmt.Sprintf("process started pid=%d", inst.pid)})
	processDone := inst.processDone
	m.mu.Unlock()
	go m.watchProcess(inst, process)

	healthCtx, cancel := context.WithTimeout(ctx, time.Duration(launch.Engine.StartTimeoutSec)*time.Second)
	defer cancel()
	if err := m.waitHealthy(healthCtx, inst, process, launch.Engine, processDone); err != nil {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = process.Stop(cleanupCtx)
		_ = process.Close()
		cleanupCancel()
		m.mu.Lock()
		if inst.process == process {
			closeProcessDoneLocked(inst)
			inst.process = nil
			inst.pid = 0
			inst.readyProof = false
			inst.state = StateError
			inst.lastErr = err
			inst.updatedAt = time.Now()
		}
		m.mu.Unlock()
		return err
	}

	m.mu.Lock()
	validReady := inst.process == process && inst.state == StateStarting &&
		inst.processDone != nil && !processChannelClosed(inst.processDone)
	if validReady {
		inst.state = StateReady
		inst.readyProof = true
		inst.lastErr = nil
		inst.updatedAt = time.Now()
		inst.logs.Append(LogEntry{Level: "info", Message: "ready"})
	}
	m.mu.Unlock()
	if !validReady {
		err := fmt.Errorf("%w: process exited during startup", ErrHealthTimeout)
		m.noteStartFailure(engineID, err)
		return err
	}
	return nil
}

func (m *Manager) waitHealthy(ctx context.Context, inst *managedInstance, process Process, spec config.EngineSpec, processDone <-chan struct{}) error {
	interval := time.Duration(spec.HealthCheck.IntervalMs) * time.Millisecond
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	var lastErr error
	for {
		if processChannelClosed(processDone) {
			return fmt.Errorf("%w: process exited during startup", ErrHealthTimeout)
		}
		err := m.health.Check(ctx, spec.Host, spec.Port, spec.HealthCheck)
		if err == nil {
			status, probeErr := m.portProbe.Probe(ctx, spec.Host, spec.Port)
			if probeErr != nil {
				return fmt.Errorf("%w: port probe after health check: %v", ErrHealthTimeout, probeErr)
			}
			if !status.Occupied {
				return fmt.Errorf("%w: health succeeded but port is not occupied", ErrHealthTimeout)
			}
			if !processOwnsPID(process, status.PID) {
				return externalOccupiedErrorFromStatus(status)
			}
			m.mu.Lock()
			current := inst.process == process && inst.state == StateStarting
			m.mu.Unlock()
			if !current || processChannelClosed(processDone) {
				return fmt.Errorf("%w: process exited during startup", ErrHealthTimeout)
			}
			return nil
		}
		lastErr = err
		timer := time.NewTimer(interval)
		select {
		case <-processDone:
			timer.Stop()
			return fmt.Errorf("%w: process exited during startup", ErrHealthTimeout)
		case <-ctx.Done():
			timer.Stop()
			if lastErr != nil {
				return fmt.Errorf("%w: %v (last probe: %v)", ErrHealthTimeout, ctx.Err(), lastErr)
			}
			return fmt.Errorf("%w: %v", ErrHealthTimeout, ctx.Err())
		case <-timer.C:
		}
	}
}

func (m *Manager) watchProcess(inst *managedInstance, process Process) {
	err := process.Wait(context.Background())
	closeProcess := false
	m.mu.Lock()
	if m.instances[inst.id] == inst && inst.process == process {
		if inst.state == StateStarting || inst.state == StateReady {
			closeProcessDoneLocked(inst)
			inst.process = nil
			inst.pid = 0
			inst.readyProof = false
			inst.updatedAt = time.Now()
			if err != nil {
				inst.state = StateError
				inst.lastErr = err
				inst.logs.Append(LogEntry{Level: "error", Message: err.Error()})
			} else {
				inst.state = StateStopped
				inst.lastErr = nil
				inst.logs.Append(LogEntry{Level: "info", Message: "process exited"})
			}
			closeProcess = true
		} else if inst.state == StateStopping {
			closeProcessDoneLocked(inst)
		}
	}
	m.mu.Unlock()
	if closeProcess {
		_ = process.Close()
	}
}

func (m *Manager) stopManaged(ctx context.Context, inst *managedInstance) error {
	m.mu.Lock()
	process := inst.process
	if process == nil {
		m.mu.Unlock()
		status, err := m.portProbe.Probe(ctx, inst.spec.Host, inst.spec.Port)
		if err == nil && status.Occupied {
			err = m.checkPortOwner(status, nil)
			m.markExternal(inst.id, err)
			return err
		}
		if err != nil {
			m.noteStartFailure(inst.id, err)
			return err
		}
		m.mu.Lock()
		closeProcessDoneLocked(inst)
		inst.state = StateStopped
		inst.readyProof = false
		inst.lastErr = nil
		inst.updatedAt = time.Now()
		m.mu.Unlock()
		return ErrNotRunning
	}
	m.mu.Unlock()

	status, probeErr := m.portProbe.Probe(ctx, inst.spec.Host, inst.spec.Port)
	if probeErr != nil {
		m.noteStartFailure(inst.id, probeErr)
		return probeErr
	}
	if status.Occupied && !processOwnsPID(process, status.PID) {
		err := m.checkPortOwner(status, inst)
		if !errors.Is(err, ErrPortOccupied) {
			// An external listener is a hard stop barrier. A different managed
			// owner is safe to stop our own job: forceSwitch may be stopping
			// both ends of a same-port exclusive group.
			m.markExternal(inst.id, err)
			return err
		}
	}
	if m.isReadOnly() {
		return ErrReadOnly
	}

	m.mu.Lock()
	if inst.process != process {
		m.mu.Unlock()
		return nil
	}
	inst.state = StateStopping
	inst.lastErr = nil
	inst.updatedAt = time.Now()
	inst.logs.Append(LogEntry{Level: "info", Message: "stopping owned job"})
	m.mu.Unlock()

	if err := process.Stop(ctx); err != nil {
		m.mu.Lock()
		inst.state = StateError
		inst.readyProof = false
		inst.lastErr = err
		inst.updatedAt = time.Now()
		inst.logs.Append(LogEntry{Level: "error", Message: err.Error()})
		m.mu.Unlock()
		return err
	}

	m.mu.Lock()
	if inst.process == process {
		closeProcessDoneLocked(inst)
		inst.process = nil
		inst.pid = 0
		inst.readyProof = false
		inst.state = StateStopped
		inst.lastErr = nil
		inst.updatedAt = time.Now()
		inst.logs.Append(LogEntry{Level: "info", Message: "stopped"})
	}
	m.mu.Unlock()
	if err := process.Close(); err != nil {
		return err
	}
	return nil
}

func (m *Manager) checkPortOwner(status PortStatus, current *managedInstance) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if current != nil && current.process != nil && processOwnsPID(current.process, status.PID) {
		return nil
	}
	for id, inst := range m.instances {
		if inst.process != nil && processOwnsPID(inst.process, status.PID) {
			if inst == current && current != nil && current.process != nil {
				return nil
			}
			return fmt.Errorf("%w: managed engine %s pid=%d", ErrPortOccupied, id, status.PID)
		}
	}
	return externalOccupiedErrorFromStatus(status)
}

// checkStartPortOwner accepts owners that are explicitly in toStop. All
// other managed owners and every unknown/external PID remain hard barriers.
func (m *Manager) checkStartPortOwner(status PortStatus, current *managedInstance, toStop []*managedInstance) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if current != nil && current.process != nil && processOwnsPID(current.process, status.PID) {
		return nil
	}
	for _, inst := range toStop {
		if inst != nil && inst.process != nil && processOwnsPID(inst.process, status.PID) {
			return nil
		}
	}
	for id, inst := range m.instances {
		if inst.process != nil && processOwnsPID(inst.process, status.PID) {
			return fmt.Errorf("%w: managed engine %s pid=%d", ErrPortOccupied, id, status.PID)
		}
	}
	return externalOccupiedErrorFromStatus(status)
}

func closeProcessDoneLocked(inst *managedInstance) {
	if inst.processDone != nil {
		close(inst.processDone)
		inst.processDone = nil
	}
}

func processChannelClosed(done <-chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func (m *Manager) groupConflicts(group, except string) []*managedInstance {
	m.mu.Lock()
	defer m.mu.Unlock()
	var conflicts []*managedInstance
	for id, inst := range m.instances {
		if id == except || inst.process == nil {
			continue
		}
		if exclusiveGroup(inst.spec) == group {
			conflicts = append(conflicts, inst)
		}
	}
	return conflicts
}

func (m *Manager) engine(id string) (config.EngineSpec, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	spec, ok := m.engines[id]
	return cloneEngineSpec(spec), ok
}

func (m *Manager) noteStartFailure(id string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.instances[id]
	if inst == nil {
		return
	}
	if inst.process == nil {
		inst.state = StateError
	}
	inst.lastErr = err
	inst.updatedAt = time.Now()
	inst.logs.Append(LogEntry{Level: "error", Message: err.Error()})
	m.globalLog.Append(LogEntry{Level: "error", Message: id + ": " + err.Error()})
}

func (m *Manager) markExternal(id string, err error) {
	if !errors.Is(err, ErrExternalOccupied) {
		m.noteStartFailure(id, err)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.instances[id]
	if inst == nil {
		return
	}
	if inst.process == nil {
		inst.state = StateExternalOccupied
	}
	inst.lastErr = err
	inst.updatedAt = time.Now()
	inst.logs.Append(LogEntry{Level: "error", Message: err.Error()})
}

func (m *Manager) doFlight(ctx context.Context, key string, fn func() error) (err error) {
	m.mu.Lock()
	if call, ok := m.flights[key]; ok {
		m.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	call := &flight{done: make(chan struct{})}
	m.flights[key] = call
	m.mu.Unlock()

	defer func() {
		if recovered := recover(); recovered != nil {
			// A lifecycle flight must never leave its singleflight entry stuck.
			// Convert an unexpected implementation panic into an error for both
			// the leader and any followers waiting on call.done.
			err = fmt.Errorf("local engine flight panic: %v", recovered)
		}
		m.mu.Lock()
		call.err = err
		delete(m.flights, key)
		close(call.done)
		m.mu.Unlock()
	}()
	err = fn()
	return err
}

func (m *Manager) acquireGroup(ctx context.Context, group string) (func(), error) {
	m.mu.Lock()
	ch := m.groups[group]
	if ch == nil {
		ch = make(chan struct{}, 1)
		m.groups[group] = ch
	}
	m.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Get returns a consistent instance snapshot.
func (m *Manager) Get(id string) (Instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.instances[id]
	if inst == nil {
		return Instance{}, false
	}
	return snapshotInstance(inst), true
}

// Snapshot returns all managed instance states.
func (m *Manager) Snapshot() map[string]Instance {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]Instance, len(m.instances))
	for id, inst := range m.instances {
		out[id] = snapshotInstance(inst)
	}
	return out
}

// Logs returns a copy of an instance's bounded ring. An empty id returns the
// manager-wide ring.
func (m *Manager) Logs(id string) []LogEntry {
	m.mu.Lock()
	var log *BoundedLog
	if id == "" {
		log = m.globalLog
	} else if inst := m.instances[id]; inst != nil {
		log = inst.logs
	}
	m.mu.Unlock()
	return log.Entries()
}

func snapshotInstance(inst *managedInstance) Instance {
	snapshot := Instance{
		EngineID: inst.id, Profile: inst.profile, ModelID: inst.modelID,
		State: inst.state, PID: inst.pid, Endpoint: inst.endpoint,
		StartedAt: inst.startedAt, UpdatedAt: inst.updatedAt,
	}
	if inst.lastErr != nil {
		snapshot.Error = inst.lastErr.Error()
	}
	return snapshot
}

func newManagedInstance(id string, spec config.EngineSpec, logCapacity int) *managedInstance {
	wrapper := config.LocalEnginesConfig{Engines: config.EngineMap{id: spec}}
	config.FinalizeLocalEngines(&wrapper)
	spec = wrapper.Engines[id]
	spec.ID = id
	now := time.Now()
	return &managedInstance{
		id: id, spec: cloneEngineSpec(spec), state: StateStopped,
		endpoint: endpointFor(spec), updatedAt: now,
		logs: NewBoundedLog(logCapacity),
	}
}

func endpointFor(spec config.EngineSpec) string {
	host := spec.Host
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(spec.Port))
}

func exclusiveGroup(spec config.EngineSpec) string {
	if spec.ExclusiveGroup == "" {
		return DefaultExclusiveGroup
	}
	return spec.ExclusiveGroup
}

func processOwnsPID(process Process, pid uint32) bool {
	if process == nil || pid == 0 {
		return false
	}
	if process.PID() == pid {
		return true
	}
	ownership, ok := process.(ProcessOwnership)
	return ok && ownership.OwnsProcess(pid)
}

func externalOccupiedError(spec config.EngineSpec, pid uint32) error {
	return fmt.Errorf("%w: %s pid=%d", ErrExternalOccupied, endpointFor(spec), pid)
}

func externalOccupiedErrorFromStatus(status PortStatus) error {
	return fmt.Errorf("%w: pid=%d", ErrExternalOccupied, status.PID)
}

func requestFingerprint(opts StartOptions) string {
	data, _ := json.Marshal(opts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func launchFingerprint(launch LaunchSpec) string {
	data, _ := json.Marshal(struct {
		Profile string
		ModelID string
		Args    []string
		Env     map[string]string
	}{launch.ProfileName, launch.ModelID, launch.Args, launch.Env})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func cloneEngineSpec(spec config.EngineSpec) config.EngineSpec {
	clone := spec
	if spec.Enabled != nil {
		v := *spec.Enabled
		clone.Enabled = &v
	}
	clone.Args = append([]string(nil), spec.Args...)
	clone.RequiredPaths = append([]string(nil), spec.RequiredPaths...)
	clone.AllowedOverrides = append([]string(nil), spec.AllowedOverrides...)
	clone.Env = cloneStringMap(spec.Env)
	if spec.Profiles != nil {
		clone.Profiles = make(config.ProfileMap, len(spec.Profiles))
		for name, profile := range spec.Profiles {
			profile.Args = append([]string(nil), profile.Args...)
			profile.Env = cloneStringMap(profile.Env)
			clone.Profiles[name] = profile
		}
	}
	return clone
}
