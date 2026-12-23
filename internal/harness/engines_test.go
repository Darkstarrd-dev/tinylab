package harness

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/localengine"
)

type fakeHarnessEngineView struct {
	mu            sync.Mutex
	instances     map[string]localengine.Instance
	logs          map[string][]localengine.LogEntry
	startIDs      []string
	startOptions  []localengine.StartOptions
	stopIDs       []string
	stopAllCalls  int
	startErr      error
	stopErr       error
	stopAllErr    error
	notRunning    bool
	externalAlive bool
}

func newFakeHarnessEngineView() *fakeHarnessEngineView {
	return &fakeHarnessEngineView{
		instances: map[string]localengine.Instance{
			"alpha": {EngineID: "alpha", State: localengine.StateReady, PID: 123, Endpoint: "127.0.0.1:19299"},
		},
		logs: map[string][]localengine.LogEntry{
			"alpha": {{Timestamp: time.Now(), Level: "info", Message: "ready"}},
			"":      {{Timestamp: time.Now(), Level: "info", Message: "manager ready"}},
		},
		externalAlive: true,
	}
}

func (f *fakeHarnessEngineView) Snapshot() map[string]localengine.Instance {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]localengine.Instance, len(f.instances))
	for id, instance := range f.instances {
		out[id] = instance
	}
	return out
}

func (f *fakeHarnessEngineView) Get(id string) (localengine.Instance, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance, ok := f.instances[id]
	return instance, ok
}

func (f *fakeHarnessEngineView) Logs(id string) []localengine.LogEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]localengine.LogEntry(nil), f.logs[id]...)
}

func (f *fakeHarnessEngineView) Start(_ context.Context, id string, options ...localengine.StartOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startIDs = append(f.startIDs, id)
	if len(options) > 0 {
		f.startOptions = append(f.startOptions, options[0])
	}
	if f.startErr != nil {
		return f.startErr
	}
	instance, ok := f.instances[id]
	if !ok {
		return fmt.Errorf("%w: %s", localengine.ErrEngineNotFound, id)
	}
	instance.State = localengine.StateReady
	instance.PID = 123
	if len(options) > 0 {
		instance.ModelID = options[0].ModelID
	}
	f.instances[id] = instance
	return nil
}

func (f *fakeHarnessEngineView) Stop(_ context.Context, id string, _ ...bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopIDs = append(f.stopIDs, id)
	if f.stopErr != nil {
		return f.stopErr
	}
	if f.notRunning {
		return localengine.ErrNotRunning
	}
	instance, ok := f.instances[id]
	if !ok {
		return fmt.Errorf("%w: %s", localengine.ErrEngineNotFound, id)
	}
	instance.State = localengine.StateStopped
	instance.PID = 0
	f.instances[id] = instance
	return nil
}

func (f *fakeHarnessEngineView) ShutdownAll(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopAllCalls++
	if f.stopAllErr != nil {
		return f.stopAllErr
	}
	for id, instance := range f.instances {
		instance.State = localengine.StateStopped
		instance.PID = 0
		f.instances[id] = instance
	}
	return nil
}

func (f *fakeHarnessEngineView) setStartErr(err error) {
	f.mu.Lock()
	f.startErr = err
	f.mu.Unlock()
}

func (f *fakeHarnessEngineView) setStopErr(err error, notRunning bool) {
	f.mu.Lock()
	f.stopErr = err
	f.notRunning = notRunning
	f.mu.Unlock()
}

func (f *fakeHarnessEngineView) lastStartOptions() localengine.StartOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.startOptions) == 0 {
		return localengine.StartOptions{}
	}
	return f.startOptions[len(f.startOptions)-1]
}

func (f *fakeHarnessEngineView) stopCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.stopIDs)
}

type blockingHarnessEngineView struct {
	*fakeHarnessEngineView
	timeout time.Duration
}

func (b *blockingHarnessEngineView) LocalEngineControlTimeout(string) time.Duration {
	return b.timeout
}

func (b *blockingHarnessEngineView) Start(ctx context.Context, _ string, _ ...localengine.StartOptions) error {
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingHarnessEngineView) Stop(ctx context.Context, _ string, _ ...bool) error {
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingHarnessEngineView) ShutdownAll(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func callEngineMCP(t *testing.T, env *testEnv, name string, arguments map[string]any) map[string]any {
	t.Helper()
	w, out := doHarnessRequest(t, env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("%s MCP status = %d, body = %s", name, w.Code, w.Body.String())
	}
	result, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("%s MCP response missing result: %v", name, out)
	}
	return result
}

func requireMCPErrorCode(t *testing.T, result map[string]any, want string) {
	t.Helper()
	if isError, _ := result["isError"].(bool); !isError {
		t.Fatalf("expected MCP business error %s, result = %v", want, result)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	apiErr, _ := structured["error"].(map[string]any)
	code, _ := apiErr["code"].(string)
	if code != want {
		t.Fatalf("MCP error code = %q, want %q", code, want)
	}
}

func TestEngineRESTAndMCPContract(t *testing.T) {
	view := newFakeHarnessEngineView()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})

	w, body := doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("engine list status = %d", w.Code)
	}
	data := body["data"].(map[string]any)
	if data["controlEnabled"] != true || len(data["engines"].([]any)) != 1 {
		t.Fatalf("engine list data = %v", data)
	}

	w, body = doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/alpha/status", nil, "")
	if w.Code != http.StatusOK || body["data"].(map[string]any)["state"] != "ready" {
		t.Fatalf("engine status = %d %v", w.Code, body)
	}
	w, body = doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/alpha/logs", nil, "")
	if w.Code != http.StatusOK || len(body["data"].(map[string]any)["logs"].([]any)) != 1 {
		t.Fatalf("engine logs = %d %v", w.Code, body)
	}

	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/start", map[string]any{
		"profile": "default", "modelId": "model-b", "forceSwitch": true,
		"overrides": map[string]string{"--model": "model-b"},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("engine start = %d %v", w.Code, body)
	}
	opts := view.lastStartOptions()
	if opts.Profile != "default" || opts.ModelID != "model-b" || !opts.ForceSwitch || opts.Overrides["--model"] != "model-b" {
		t.Fatalf("start options not forwarded: %+v", opts)
	}

	for _, name := range []string{"engine_list", "engine_status", "engine_start", "engine_stop", "engine_stop_all", "engine_logs"} {
		args := map[string]any{}
		switch name {
		case "engine_status", "engine_stop", "engine_logs":
			args["engineId"] = "alpha"
		case "engine_start":
			args["engineId"] = "alpha"
			args["modelId"] = "model-c"
		}
		result := callEngineMCP(t, env, name, args)
		if isError, _ := result["isError"].(bool); isError {
			t.Fatalf("%s MCP failed: %v", name, result)
		}
		if result["structuredContent"] == nil {
			t.Fatalf("%s MCP missing structuredContent", name)
		}
	}

	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/stop", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("engine stop = %d %v", w.Code, body)
	}
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/stop-all", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("engine stop-all = %d %v", w.Code, body)
	}

	w, body = doHarnessRequest(t, env, http.MethodGet, "/api/harness/schema", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("schema status = %d", w.Code)
	}
	schema := body["data"].(map[string]any)
	toolNames := map[string]bool{}
	for _, item := range schema["tools"].([]any) {
		toolNames[item.(map[string]any)["name"].(string)] = true
	}
	for _, name := range []string{"engine_list", "engine_status", "engine_start", "engine_stop", "engine_stop_all", "engine_logs"} {
		if !toolNames[name] {
			t.Errorf("schema missing tool %s", name)
		}
	}
	resourceNames := map[string]bool{}
	for _, item := range schema["resources"].([]any) {
		resourceNames[item.(map[string]any)["uri"].(string)] = true
	}
	if !resourceNames["tinylab://engines"] {
		t.Fatal("schema missing tinylab://engines")
	}

	w, body = doHarnessRequest(t, env, http.MethodGet, "/api/harness/availability", nil, "")
	engineState := body["data"].(map[string]any)["engineState"].(map[string]any)
	if engineState["controlEnabled"] != true || len(engineState["engines"].([]any)) != 1 {
		t.Fatalf("availability engineState = %v", engineState)
	}
}

func TestEngineReadOnlyDisabledAndValidationGuards(t *testing.T) {
	view := newFakeHarnessEngineView()
	readOnly := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view, ReadOnly: true})
	for _, path := range []string{"/api/harness/engines/alpha/start", "/api/harness/engines/alpha/stop", "/api/harness/engines/stop-all"} {
		w, body := doHarnessRequest(t, readOnly, http.MethodPost, path, nil, "")
		if w.Code != http.StatusForbidden || errorCode(t, body) != ErrCodeReadOnlyMode {
			t.Fatalf("readOnly %s = %d %v", path, w.Code, body)
		}
	}
	for _, path := range []string{"/api/harness/engines", "/api/harness/engines/alpha/status", "/api/harness/engines/alpha/logs"} {
		w, _ := doHarnessRequest(t, readOnly, http.MethodGet, path, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("readOnly read %s = %d", path, w.Code)
		}
	}
	requireMCPErrorCode(t, callEngineMCP(t, readOnly, "engine_start", map[string]any{"engineId": "alpha"}), ErrCodeReadOnlyMode)

	disabled := newTestEnv(t, testEnvOpts{FakeProxy: true})
	for _, path := range []string{"/api/harness/engines/alpha/start", "/api/harness/engines/alpha/stop", "/api/harness/engines/stop-all"} {
		w, body := doHarnessRequest(t, disabled, http.MethodPost, path, nil, "")
		if w.Code != http.StatusForbidden || errorCode(t, body) != ErrCodeEngineControlDisabled {
			t.Fatalf("disabled %s = %d %v", path, w.Code, body)
		}
	}
	w, body := doHarnessRequest(t, disabled, http.MethodGet, "/api/harness/engines", nil, "")
	if w.Code != http.StatusOK || body["data"].(map[string]any)["controlEnabled"] != false {
		t.Fatalf("disabled list = %d %v", w.Code, body)
	}
	w, body = doHarnessRequest(t, disabled, http.MethodGet, "/api/harness/availability", nil, "")
	engineState := body["data"].(map[string]any)["engineState"].(map[string]any)
	if engineState["controlEnabled"] != false {
		t.Fatalf("disabled availability engineState = %v", engineState)
	}

	w, body = doHarnessRequest(t, disabled, http.MethodPost, "/api/harness/engines/alpha/start", map[string]any{"unknown": true}, "")
	if w.Code != http.StatusUnprocessableEntity || errorCode(t, body) != ErrCodeValidation {
		t.Fatalf("unknown REST field = %d %v", w.Code, body)
	}
	w, body = doHarnessRequest(t, disabled, http.MethodPost, "/api/harness/engines/alpha/start", map[string]any{"engineId": "beta"}, "")
	if w.Code != http.StatusUnprocessableEntity || errorCode(t, body) != ErrCodeValidation {
		t.Fatalf("path/body id mismatch = %d %v", w.Code, body)
	}
	requireMCPErrorCode(t, callEngineMCP(t, disabled, "engine_start", map[string]any{"engineId": "alpha", "unknown": true}), ErrCodeValidation)
}

func TestEngineLifecycleErrorSemanticsAndIdempotentStop(t *testing.T) {
	view := newFakeHarnessEngineView()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})

	view.setStartErr(fmt.Errorf("%w: bad override", localengine.ErrPreflight))
	w, body := doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/start", nil, "")
	if w.Code != http.StatusUnprocessableEntity || errorCode(t, body) != ErrCodeEnginePreflightFailed {
		t.Fatalf("preflight error = %d %v", w.Code, body)
	}
	view.setStartErr(localengine.ErrSwitchRejected)
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/start", nil, "")
	if w.Code != http.StatusConflict || errorCode(t, body) != ErrCodeEngineBusy {
		t.Fatalf("busy error = %d %v", w.Code, body)
	}
	view.setStartErr(localengine.ErrExternalOccupied)
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/start", nil, "")
	if w.Code != http.StatusConflict || errorCode(t, body) != ErrCodeEnginePortOccupiedExternal {
		t.Fatalf("external start error = %d %v", w.Code, body)
	}
	view.setStartErr(localengine.ErrHealthTimeout)
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/start", nil, "")
	if w.Code != http.StatusServiceUnavailable || errorCode(t, body) != ErrCodeEngineNotReady {
		t.Fatalf("not-ready error = %d %v", w.Code, body)
	}

	view.setStopErr(localengine.ErrExternalOccupied, false)
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/stop", nil, "")
	if w.Code != http.StatusConflict || errorCode(t, body) != ErrCodeEngineExternalNotManaged {
		t.Fatalf("external stop error = %d %v", w.Code, body)
	}
	view.mu.Lock()
	externalAlive := view.externalAlive
	view.mu.Unlock()
	if !externalAlive || view.stopCount() != 1 {
		t.Fatalf("external process was not preserved: alive=%v stops=%d", externalAlive, view.stopCount())
	}

	view.setStopErr(localengine.ErrNotRunning, true)
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/stop", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("idempotent stop = %d %v", w.Code, body)
	}
}

// harnessManagerProcess is a fake owned process used with the real Manager;
// it never starts an OS process.
type harnessManagerProcess struct {
	mu        sync.Mutex
	pid       uint32
	stopCalls int
	waitCh    chan struct{}
	once      sync.Once
}

func newHarnessManagerProcess(pid uint32) *harnessManagerProcess {
	return &harnessManagerProcess{pid: pid, waitCh: make(chan struct{})}
}

func (p *harnessManagerProcess) PID() uint32 { return p.pid }
func (p *harnessManagerProcess) Stop(context.Context) error {
	p.mu.Lock()
	p.stopCalls++
	p.mu.Unlock()
	p.once.Do(func() { close(p.waitCh) })
	return nil
}
func (p *harnessManagerProcess) Wait(ctx context.Context) error {
	select {
	case <-p.waitCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (p *harnessManagerProcess) Close() error {
	p.once.Do(func() { close(p.waitCh) })
	return nil
}
func (p *harnessManagerProcess) stops() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopCalls
}

type harnessManagerProbe struct {
	mu     sync.Mutex
	status localengine.PortStatus
}

func (p *harnessManagerProbe) Probe(context.Context, string, int) (localengine.PortStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status, nil
}
func (p *harnessManagerProbe) set(status localengine.PortStatus) {
	p.mu.Lock()
	p.status = status
	p.mu.Unlock()
}

type harnessManagerStarter struct {
	process *harnessManagerProcess
	probe   *harnessManagerProbe
}

func (s *harnessManagerStarter) Start(context.Context, localengine.LaunchSpec) (localengine.Process, error) {
	s.probe.set(localengine.PortStatus{Occupied: true, PID: s.process.PID()})
	return s.process, nil
}

func TestEngineHarnessReusesManagerExternalProtection(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "fake-engine.exe")
	if err := os.WriteFile(executable, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	required := filepath.Join(dir, "required.model")
	if err := os.WriteFile(required, []byte("model"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := &harnessManagerProbe{}
	process := newHarnessManagerProcess(4242)
	starter := &harnessManagerStarter{process: process, probe: probe}
	spec := config.EngineSpec{
		ID: "alpha", Executable: executable, WorkingDir: dir, Host: "127.0.0.1", Port: 19299,
		StartTimeoutSec: 1, HealthCheck: config.HealthCheckSpec{Type: "tcp", IntervalMs: 1},
		RequiredPaths: []string{required},
	}
	manager := localengine.NewManager(
		localengine.WithEngines(config.EngineMap{"alpha": spec}),
		localengine.WithStarter(starter),
		localengine.WithPortProbe(probe),
		localengine.WithHealthChecker(localengine.HealthCheckerFunc(func(context.Context, string, int, config.HealthCheckSpec) error { return nil })),
	)
	t.Cleanup(func() {
		probe.set(localengine.PortStatus{})
		_ = manager.ShutdownAll(context.Background())
	})
	if err := manager.Start(context.Background(), "alpha"); err != nil {
		t.Fatalf("fake manager start: %v", err)
	}
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: manager})

	// PID 9999 represents an independent external listener. Manager.Stop must
	// return before calling Process.Stop on the owned fake process.
	probe.set(localengine.PortStatus{Occupied: true, PID: 9999})
	w, body := doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/stop", nil, "")
	if w.Code != http.StatusConflict || errorCode(t, body) != ErrCodeEngineExternalNotManaged {
		t.Fatalf("external manager stop = %d %v", w.Code, body)
	}
	if process.stops() != 0 {
		t.Fatalf("owned process Stop called for external listener: %d", process.stops())
	}

	probe.set(localengine.PortStatus{})
	w, body = doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/stop", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("owned manager stop = %d %v", w.Code, body)
	}
	if process.stops() != 1 {
		t.Fatalf("owned process stop calls = %d, want 1", process.stops())
	}
}

func TestEngineUnknownIDIsNotFound(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: newFakeHarnessEngineView()})
	w, body := doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/missing/status", nil, "")
	if w.Code != http.StatusNotFound || errorCode(t, body) != ErrCodeNotFound {
		t.Fatalf("unknown status = %d %v", w.Code, body)
	}
}

func TestEngineLifecycleBudgetBoundsRESTAndMCP(t *testing.T) {
	view := &blockingHarnessEngineView{fakeHarnessEngineView: newFakeHarnessEngineView(), timeout: 25 * time.Millisecond}
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})

	restCalls := []struct {
		name string
		path string
	}{
		{name: "start", path: "/api/harness/engines/alpha/start"},
		{name: "stop", path: "/api/harness/engines/alpha/stop"},
		{name: "stop-all", path: "/api/harness/engines/stop-all"},
	}
	for _, tt := range restCalls {
		t.Run("REST "+tt.name, func(t *testing.T) {
			started := time.Now()
			w, _ := doHarnessRequest(t, env, http.MethodPost, tt.path, nil, "")
			if w.Code < 400 {
				t.Fatalf("blocking lifecycle returned status %d", w.Code)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("REST lifecycle ignored control budget: %v", elapsed)
			}
		})
	}
	for _, name := range []string{"engine_start", "engine_stop", "engine_stop_all"} {
		t.Run("MCP "+name, func(t *testing.T) {
			args := map[string]any{}
			if name != "engine_stop_all" {
				args["engineId"] = "alpha"
			}
			started := time.Now()
			result := callEngineMCP(t, env, name, args)
			if isError, _ := result["isError"].(bool); !isError {
				t.Fatalf("blocking MCP lifecycle succeeded: %v", result)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("MCP lifecycle ignored control budget: %v", elapsed)
			}
		})
	}
}

func TestEngineGuide_REST_MCP_AndResource(t *testing.T) {
	view := newFakeHarnessEngineView()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})

	cfg := env.Reg.Config()
	cfg.LocalEngines.Enabled = true
	cfg.LocalEngines.Engines = config.EngineMap{
		"alpha": {
			ID:               "alpha",
			Executable:       "fake-alpha",
			ProviderID:       "prov-local-1",
			ExclusiveGroup:   "gpu0",
			Host:             "127.0.0.1",
			Port:             18081,
			AllowedOverrides: []string{"--ctx-size", "--model"},
			Profiles: config.ProfileMap{
				"fast": {Name: "fast", Args: []string{"--fast"}},
			},
		},
	}
	cfg.Providers = append(cfg.Providers,
		config.Provider{
			ID:       "prov-local-1",
			Name:     "LocalEngine",
			Prefix:   "prov-local-1",
			APIType:  config.APITypeLocalEngine,
			BaseURL:  "http://127.0.0.1:18081",
			IsActive: true,
			Models:   []config.ModelDef{{ID: "qwen-7b", Alias: "q7"}},
		},
		config.Provider{
			ID:       "prov-unbound",
			Name:     "LocalEngine",
			Prefix:   "prov-unbound",
			APIType:  config.APITypeLocalEngine,
			IsActive: true,
		},
	)
	env.Reg.Reload(&cfg)

	// 1. REST GET /api/harness/engines/guide (all engines)
	w, body := doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/guide", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("guide status = %d; body = %v", w.Code, body)
	}
	data, _ := body["data"].(map[string]any)
	if ok, _ := data["controlEnabled"].(bool); !ok {
		t.Fatalf("expected controlEnabled=true, got %v", data)
	}
	engines, _ := data["engines"].([]any)
	if len(engines) != 1 {
		t.Fatalf("guide engines = %d, want 1", len(engines))
	}
	first, _ := engines[0].(map[string]any)
	if first["engineId"] != "alpha" || first["providerPrefix"] != "localengine" || first["callName"] != "localengine/alpha" {
		t.Fatalf("unexpected guide engine entry: %v", first)
	}
	if enabledVal, _ := first["enabled"].(bool); !enabledVal {
		t.Fatalf("expected enabled=true, got %v", first)
	}
	exampleInvoke, _ := first["exampleInvoke"].(map[string]any)
	invokeBody, _ := exampleInvoke["body"].(map[string]any)
	if invokeBody["model"] != "localengine/alpha" {
		t.Fatalf("exampleInvoke model = %v, want localengine/alpha", invokeBody["model"])
	}
	rules, _ := data["rules"].([]any)
	hasNamingRule := false
	for _, r := range rules {
		if s, ok := r.(string); ok && strings.Contains(s, "<enginename>-<modelname>-<ctx>") {
			hasNamingRule = true
			break
		}
	}
	if !hasNamingRule {
		t.Fatalf("expected enginename-modelname-ctx naming convention in guide rules: %v", rules)
	}

	// 2. REST GET /api/harness/engines/guide?engineId=alpha and unknown 404
	w, _ = doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/guide?engineId=alpha", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("guide filtered status = %d", w.Code)
	}
	w, body = doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/guide?engineId=missing", nil, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing engine guide status = %d, want 404", w.Code)
	}
	errObj, _ := body["error"].(map[string]any)
	errDetails, _ := errObj["details"].(map[string]any)
	if hint, _ := errDetails["hint"].(string); hint == "" {
		t.Fatalf("expected hint in 404 details, got %v", errDetails)
	}

	// 3. MCP tool engine_guide + MCP resource tinylab://engines/guide
	mcpRes := callEngineMCP(t, env, "engine_guide", map[string]any{"engineId": "alpha"})
	if isErr, _ := mcpRes["isError"].(bool); isErr {
		t.Fatalf("MCP engine_guide returned error: %v", mcpRes)
	}
	w, resOut := doHarnessRequest(t, env, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      77,
		"method":  "resources/read",
		"params":  map[string]any{"uri": "tinylab://engines/guide"},
	}, "")
	if w.Code != http.StatusOK || resOut["error"] != nil {
		t.Fatalf("resources/read tinylab://engines/guide failed: status=%d body=%v", w.Code, resOut)
	}

	// 4. EngineList includes guideEndpoint + usageHint; discovery endpoints advertise guide
	listResp := env.Svc.EngineList()
	if listResp.GuideEndpoint != "/api/harness/engines/guide" || listResp.UsageHint == "" {
		t.Fatalf("EngineList missing guide metadata: %+v", listResp)
	}
	_, aiDoc := doHarnessRequest(t, env, http.MethodGet, "/.well-known/ai.json", nil, "")
	aiData, _ := aiDoc["data"].(map[string]any)
	if aiData["enginesGuideEndpoint"] != "/api/harness/engines/guide" {
		t.Fatalf("ai.json missing enginesGuideEndpoint: %v", aiData)
	}
}

func TestEngineLifecycleError_IncludesAIHint(t *testing.T) {
	view := newFakeHarnessEngineView()
	view.startErr = localengine.ErrSwitchRejected
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})

	w, body := doHarnessRequest(t, env, http.MethodPost, "/api/harness/engines/alpha/start", map[string]any{}, "")
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
	errObj, _ := body["error"].(map[string]any)
	details, _ := errObj["details"].(map[string]any)
	hint, _ := details["hint"].(string)
	if !strings.Contains(hint, "forceSwitch=true") {
		t.Fatalf("ENGINE_BUSY hint = %q, want forceSwitch=true guidance", hint)
	}
	if details["guideEndpoint"] != "/api/harness/engines/guide" {
		t.Fatalf("guideEndpoint = %v", details["guideEndpoint"])
	}

	// Disabled manager also returns actionable hint
	disabledEnv := newTestEnv(t, testEnvOpts{FakeProxy: true})
	w, body = doHarnessRequest(t, disabledEnv, http.MethodPost, "/api/harness/engines/alpha/start", map[string]any{}, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("disabled start status = %d, want 403", w.Code)
	}
	errObj, _ = body["error"].(map[string]any)
	details, _ = errObj["details"].(map[string]any)
	if hint, _ := details["hint"].(string); !strings.Contains(hint, "localEngines.enabled") {
		t.Fatalf("disabled hint = %q", hint)
	}
}

func TestEngineConfigUpsertDelete_HotReload(t *testing.T) {
	view := newFakeHarnessEngineView()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})

	var applied []config.LocalEnginesConfig
	env.Svc.deps.LocalEnginesApplyFn = func(lc config.LocalEnginesConfig) {
		applied = append(applied, lc)
	}

	// Upsert via REST PUT /api/harness/engines/strata-qwen4
	w, body := doHarnessRequest(t, env, http.MethodPut, "/api/harness/engines/strata-qwen4", map[string]any{
		"executable":     "python.exe",
		"workingDir":     "C:\\Strata",
		"host":           "127.0.0.1",
		"port":           8080,
		"exclusiveGroup": "gpu0",
		"args":           []string{"server.py", "--port", "8080"},
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("upsert status = %d; body = %v", w.Code, body)
	}
	if len(applied) != 1 || applied[0].Engines["strata-qwen4"].Port != 8080 {
		t.Fatalf("LocalEnginesApplyFn not called on upsert: %+v", applied)
	}

	// Read back via GET /api/harness/engines/config
	w, body = doHarnessRequest(t, env, http.MethodGet, "/api/harness/engines/config", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("config status = %d; body = %v", w.Code, body)
	}
	data, _ := body["data"].(map[string]any)
	enginesMap, _ := data["engines"].(map[string]any)
	if _, ok := enginesMap["strata-qwen4"]; !ok {
		t.Fatalf("upserted engine missing from config response: %v", enginesMap)
	}

	// Delete while running is rejected with 409 ENGINE_BUSY
	view.instances["strata-qwen4"] = localengine.Instance{EngineID: "strata-qwen4", State: localengine.StateReady}
	w, body = doHarnessRequest(t, env, http.MethodDelete, "/api/harness/engines/strata-qwen4", nil, "")
	if w.Code != http.StatusConflict {
		t.Fatalf("delete running engine status = %d, want 409; body = %v", w.Code, body)
	}

	// Delete after stopped succeeds and triggers hot-apply
	view.instances["strata-qwen4"] = localengine.Instance{EngineID: "strata-qwen4", State: localengine.StateStopped}
	w, body = doHarnessRequest(t, env, http.MethodDelete, "/api/harness/engines/strata-qwen4", nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete stopped engine status = %d; body = %v", w.Code, body)
	}
	if len(applied) != 2 {
		t.Fatalf("expected 2 hot-apply calls, got %d", len(applied))
	}
	if _, exists := applied[1].Engines["strata-qwen4"]; exists {
		t.Fatalf("deleted engine still present in applied config")
	}
}

func TestEngineSetEnabled_RESTAndMCP(t *testing.T) {
	view := newFakeHarnessEngineView()
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, LocalEngine: view})
	env.Svc.deps.LocalEnginesApplyFn = func(lc config.LocalEnginesConfig) {}

	w, body := doHarnessRequest(t, env, http.MethodPut, "/api/harness/engines/llama-qwen35-256", map[string]any{
		"executable": "C:\\llama\\llama-server.exe",
		"port":       18082,
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("upsert status = %d; body = %v", w.Code, body)
	}

	w, body = doHarnessRequest(t, env, http.MethodPut, "/api/harness/engines/llama-qwen35-256/enabled", map[string]any{
		"enabled": false,
	}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("disable status = %d; body = %v", w.Code, body)
	}
	cfg := env.Reg.Config()
	if cfg.LocalEngines.Engines["llama-qwen35-256"].IsEnabled() {
		t.Fatalf("expected engine disabled after PUT /enabled=false")
	}

	mcpRes := callEngineMCP(t, env, "engine_set_enabled", map[string]any{
		"engineId": "llama-qwen35-256",
		"enabled":  true,
	})
	if isErr, _ := mcpRes["isError"].(bool); isErr {
		t.Fatalf("MCP engine_set_enabled returned error: %v", mcpRes)
	}
	cfg = env.Reg.Config()
	if !cfg.LocalEngines.Engines["llama-qwen35-256"].IsEnabled() {
		t.Fatalf("expected engine enabled after MCP engine_set_enabled=true")
	}
}
