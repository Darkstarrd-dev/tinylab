package localengine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

type fakeProcess struct {
	mu      sync.Mutex
	pid     uint32
	stopped bool
	closed  bool
	waitCh  chan struct{}
	stopErr error
}

func newFakeProcess(pid uint32) *fakeProcess {
	return &fakeProcess{pid: pid, waitCh: make(chan struct{})}
}

func (p *fakeProcess) PID() uint32 { return p.pid }

func (p *fakeProcess) Stop(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return p.stopErr
	}
	if p.stopErr != nil {
		return p.stopErr
	}
	p.stopped = true
	close(p.waitCh)
	return nil
}

func (p *fakeProcess) Wait(ctx context.Context) error {
	select {
	case <-p.waitCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *fakeProcess) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return nil
}

func (p *fakeProcess) isStopped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped
}

type fakeStarter struct {
	mu        sync.Mutex
	calls     []LaunchSpec
	processes []*fakeProcess
	entered   chan struct{}
	release   chan struct{}
	enterOnce sync.Once
}

func (s *fakeStarter) Start(ctx context.Context, launch LaunchSpec) (Process, error) {
	process := newFakeProcess(uint32(1000 + len(s.calls)))
	s.mu.Lock()
	s.calls = append(s.calls, launch)
	s.processes = append(s.processes, process)
	s.mu.Unlock()
	if s.entered != nil {
		s.enterOnce.Do(func() { close(s.entered) })
	}
	if s.release != nil {
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return process, nil
}

func (s *fakeStarter) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *fakeStarter) process(index int) *fakeProcess {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.processes[index]
}

type fakeProbe struct {
	mu     sync.Mutex
	status PortStatus
	err    error
}

func (p *fakeProbe) Probe(context.Context, string, int) (PortStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status, p.err
}

func (p *fakeProbe) set(status PortStatus) {
	p.mu.Lock()
	p.status = status
	p.mu.Unlock()
}

func testSpec(t *testing.T, id string, port int, group string) config.EngineSpec {
	t.Helper()
	dir := t.TempDir()
	executable := filepath.Join(dir, "fake-engine.exe")
	if err := os.WriteFile(executable, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	required := filepath.Join(dir, "required.model")
	if err := os.WriteFile(required, []byte("model"), 0600); err != nil {
		t.Fatal(err)
	}
	return config.EngineSpec{
		ID: id, Executable: executable, WorkingDir: dir, Host: "127.0.0.1", Port: port,
		ExclusiveGroup: group, StartTimeoutSec: 1,
		HealthCheck:      config.HealthCheckSpec{Type: "tcp", IntervalMs: 1},
		AllowedOverrides: []string{"--model"},
		RequiredPaths:    []string{required},
		Profiles:         config.ProfileMap{"default": {Args: []string{"--model", "old"}}},
	}
}

func newTestManager(starter *fakeStarter, probe *fakeProbe, options ...Option) *Manager {
	options = append([]Option{
		WithStarter(starter),
		WithPortProbe(probe),
		WithHealthChecker(HealthCheckerFunc(func(context.Context, string, int, config.HealthCheckSpec) error { return nil })),
	}, options...)
	return NewManager(options...)
}

func TestManagerStateMachineAndExclusiveGroup(t *testing.T) {
	starter := &fakeStarter{}
	probe := &fakeProbe{}
	manager := newTestManager(starter, probe)
	first := testSpec(t, "first", 19101, "")
	second := testSpec(t, "second", 19102, "")
	if err := manager.Register(first); err != nil {
		t.Fatal(err)
	}
	if err := manager.Register(second); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Start(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if state, _ := manager.Get("first"); state.State != StateReady {
		t.Fatalf("first state = %s", state.State)
	}
	if err := manager.Start(ctx, "second"); !errors.Is(err, ErrSwitchRejected) {
		t.Fatalf("second start error = %v", err)
	}
	if state, _ := manager.Get("second"); state.State != StateStopped {
		t.Fatalf("rejected second state = %s", state.State)
	}
	if err := manager.Start(ctx, "second", StartOptions{ForceSwitch: true}); err != nil {
		t.Fatal(err)
	}
	if !starter.process(0).isStopped() {
		t.Fatal("force switch did not stop the first owned process")
	}
	if state, _ := manager.Get("first"); state.State != StateStopped {
		t.Fatalf("first state after switch = %s", state.State)
	}
	if err := manager.Stop(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(ctx, "second"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("second stop error = %v", err)
	}
}

func TestManagerSingleflightAndStartingState(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	starter := &fakeStarter{entered: entered, release: release}
	manager := newTestManager(starter, &fakeProbe{})
	if err := manager.Register(testSpec(t, "single", 19103, "single-group")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	firstResult := make(chan error, 1)
	go func() { firstResult <- manager.Start(ctx, "single") }()
	<-entered
	if state, _ := manager.Get("single"); state.State != StateStarting {
		t.Fatalf("state while starter blocked = %s", state.State)
	}
	const followers = 5
	results := make(chan error, followers)
	for range followers {
		go func() { results <- manager.Start(ctx, "single") }()
	}
	time.Sleep(30 * time.Millisecond)
	if got := starter.callCount(); got != 1 {
		t.Fatalf("singleflight starter calls = %d, want 1", got)
	}
	close(release)
	if err := <-firstResult; err != nil {
		t.Fatal(err)
	}
	for range followers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got := starter.callCount(); got != 1 {
		t.Fatalf("starter calls after followers = %d", got)
	}
}

func TestManagerPreflightPrecedesOldInstanceStop(t *testing.T) {
	starter := &fakeStarter{}
	manager := newTestManager(starter, &fakeProbe{})
	spec := testSpec(t, "preflight", 19104, "preflight-group")
	if err := manager.Register(spec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Start(ctx, "preflight"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(spec.RequiredPaths[0]); err != nil {
		t.Fatal(err)
	}
	err := manager.Start(ctx, "preflight", StartOptions{ForceSwitch: true, ModelID: "new-model"})
	if !errors.Is(err, ErrPreflight) {
		t.Fatalf("preflight error = %v", err)
	}
	if starter.process(0).isStopped() {
		t.Fatal("old instance was stopped before target preflight")
	}
	if state, _ := manager.Get("preflight"); state.State != StateReady {
		t.Fatalf("old instance state changed on preflight failure: %s", state.State)
	}
}

func TestManagerExternalOccupiedIsDiagnosticOnly(t *testing.T) {
	starter := &fakeStarter{}
	probe := &fakeProbe{status: PortStatus{Occupied: true, PID: 4242}}
	manager := newTestManager(starter, probe)
	if err := manager.Register(testSpec(t, "external", 19105, "external-group")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Start(ctx, "external"); !errors.Is(err, ErrExternalOccupied) {
		t.Fatalf("start error = %v", err)
	}
	if state, _ := manager.Get("external"); state.State != StateExternalOccupied {
		t.Fatalf("state = %s", state.State)
	}
	if err := manager.Stop(ctx, "external"); !errors.Is(err, ErrExternalOccupied) {
		t.Fatalf("stop error = %v", err)
	}
	if got := starter.callCount(); got != 0 {
		t.Fatalf("external occupancy started %d processes", got)
	}
}

func TestManagerReadOnlyAndIndependentGroups(t *testing.T) {
	starter := &fakeStarter{}
	manager := newTestManager(starter, &fakeProbe{})
	if err := manager.Register(testSpec(t, "one", 19106, "one")); err != nil {
		t.Fatal(err)
	}
	if err := manager.Register(testSpec(t, "two", 19107, "two")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Start(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Start(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	manager.SetReadOnly(true)
	if err := manager.Start(ctx, "one"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only start error = %v", err)
	}
	if err := manager.Stop(ctx, "one"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only stop error = %v", err)
	}
	if starter.process(0).isStopped() {
		t.Fatal("read-only stop terminated a process")
	}
}

func TestBoundedLogAndStructuredOverrides(t *testing.T) {
	log := NewBoundedLog(2)
	for i := range 4 {
		log.Append(LogEntry{Message: string(rune('a' + i))})
	}
	entries := log.Entries()
	if len(entries) != 2 || entries[0].Message != "c" || entries[1].Message != "d" {
		t.Fatalf("ring entries = %+v", entries)
	}
	args, err := applyOverrides([]string{"--model", "old", "--other=old"}, []string{"--model", "--other"}, map[string]string{"--model": "new"})
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 3 || args[1] != "new" || args[2] != "--other=old" {
		t.Fatalf("override args = %v", args)
	}
	if _, err := applyOverrides(nil, nil, map[string]string{"--model": "new"}); !errors.Is(err, ErrInvalidOverride) {
		t.Fatalf("disallowed override error = %v", err)
	}
}
