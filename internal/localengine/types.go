// Package localengine owns the lifecycle of local engine processes. It has no
// dependency on the proxy, harness, or app assembly layers.
package localengine

import (
	"context"
	"errors"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// State is the externally visible lifecycle state of one managed engine.
type State string

const (
	StateStopped          State = "stopped"
	StateStarting         State = "starting"
	StateReady            State = "ready"
	StateStopping         State = "stopping"
	StateError            State = "error"
	StateExternalOccupied State = "external_occupied"
)

const (
	// DefaultExclusiveGroup is used when exclusiveGroup is empty. It provides
	// the single-card default: all such engines exclude one another.
	DefaultExclusiveGroup = "default"
	SwitchWaitThenReject  = "wait_then_reject"
	SwitchForce           = "force"
)

var (
	ErrReadOnly            = errors.New("local engine manager is read-only")
	ErrEngineNotFound      = errors.New("local engine is not registered")
	ErrEngineDisabled      = errors.New("local engine is disabled")
	ErrNotRunning          = errors.New("local engine is not running")
	ErrExternalOccupied    = errors.New("local engine port is occupied by an external process")
	ErrPortOccupied        = errors.New("local engine port is occupied by another managed engine")
	ErrSwitchRejected      = errors.New("local engine switch rejected: wait_then_reject")
	ErrPreflight           = errors.New("local engine preflight failed")
	ErrHealthTimeout       = errors.New("local engine did not become healthy")
	ErrUnsupportedPlatform = errors.New("local engine process runner is unsupported on this platform")
	ErrInvalidOverride     = errors.New("local engine override is not allowed")
)

// StartOptions selects a profile and optional structured argument overrides.
// ForceSwitch is the only operation that permits stopping another ready
// instance in the same exclusive group.
type StartOptions struct {
	Profile     string
	ModelID     string
	ForceSwitch bool
	Overrides   map[string]string
}

// LaunchSpec is the complete, shell-free input to a Starter. Args and Env are
// structured values; no command interpreter is involved.
type LaunchSpec struct {
	EngineID    string
	Engine      config.EngineSpec
	ProfileName string
	Profile     config.ProfileSpec
	ModelID     string
	Args        []string
	Env         map[string]string
}

// Process is the ownership handle returned by a Starter. Stop must terminate
// only the process tree owned by this handle. Wait may be used by the manager
// to observe unexpected process exit.
type Process interface {
	PID() uint32
	Stop(context.Context) error
	Wait(context.Context) error
	Close() error
}

// ProcessOwnership is implemented by Windows job-backed processes. It lets the
// manager distinguish a child process in its own job from an external listener.
type ProcessOwnership interface {
	OwnsProcess(pid uint32) bool
}

// Starter starts one structured launch. Implementations must not use a shell.
type Starter interface {
	Start(context.Context, LaunchSpec) (Process, error)
}

// StarterFunc adapts a function to Starter.
type StarterFunc func(context.Context, LaunchSpec) (Process, error)

func (f StarterFunc) Start(ctx context.Context, launch LaunchSpec) (Process, error) {
	return f(ctx, launch)
}

// PortStatus is read-only endpoint diagnostics. PID is zero when the OS cannot
// provide an owner; zero must never be interpreted as permission to kill.
type PortStatus struct {
	Occupied bool
	PID      uint32
}

// PortProbe checks a loopback endpoint without changing it.
type PortProbe interface {
	Probe(context.Context, string, int) (PortStatus, error)
}

// PortProbeFunc adapts a function to PortProbe.
type PortProbeFunc func(context.Context, string, int) (PortStatus, error)

func (f PortProbeFunc) Probe(ctx context.Context, host string, port int) (PortStatus, error) {
	return f(ctx, host, port)
}

// HealthChecker performs one readiness probe.
type HealthChecker interface {
	Check(context.Context, string, int, config.HealthCheckSpec) error
}

// HealthCheckerFunc adapts a function to HealthChecker.
type HealthCheckerFunc func(context.Context, string, int, config.HealthCheckSpec) error

func (f HealthCheckerFunc) Check(ctx context.Context, host string, port int, spec config.HealthCheckSpec) error {
	return f(ctx, host, port, spec)
}

// Instance is an immutable snapshot of a managed instance.
type Instance struct {
	EngineID  string    `json:"engineId"`
	Profile   string    `json:"profile,omitempty"`
	ModelID   string    `json:"modelId,omitempty"`
	State     State     `json:"state"`
	PID       uint32    `json:"pid,omitempty"`
	Endpoint  string    `json:"endpoint,omitempty"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// LogEntry is one bounded-ring log record.
type LogEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
}
