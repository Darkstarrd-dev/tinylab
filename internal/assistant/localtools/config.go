// Package localtools implements TinyLab Assistant's Advanced Mode local
// automation tools (local_read, local_edit, local_write, local_shell) with
// zero third-party dependencies, strict workspace sandboxing, deterministic
// command risk classification, and cross-platform process-tree containment.
package localtools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	ToolNameRead  = "local_read"
	ToolNameEdit  = "local_edit"
	ToolNameWrite = "local_write"
	ToolNameShell = "local_shell"

	DomainLocal         = "local"
	SourceLocalAdvanced = "local_advanced"

	ShellOutDirName       = "assistant-shell-out"
	VirtualShellOutPrefix = "@shell-out/"

	DefaultReadMaxLines = 2000
	MaxReadBytes        = 32 * 1024 // 32 KiB
	MaxReadScanBytes    = 64 << 20  // 64 MiB max scan offset
	MaxReadLineBytes    = 4096      // per-line UTF-8 safe cap
	BinarySniffBytes    = 8 * 1024  // 8 KiB NUL sniff

	MaxEditableFileBytes    = 4 << 20  // 4 MiB
	MaxWritableFileBytes    = 2 << 20  // 2 MiB
	MaxEditDiffSummaryBytes = 4 * 1024 // 4 KiB
	MaxEditsPerCall         = 50

	MaxShellCommandBytes = 16384
	MaxShellCaptureBytes = 200 * 1024 // 200 KiB raw capture
	MaxShellReturnBytes  = 22 * 1024  // 22 KiB tail budget (< 24 KiB JSON envelope)
	MaxShellReturnLines  = 2000

	DefaultTimeoutSec      = 120
	MinTimeoutSec          = 5
	MaxTimeoutSec          = 600
	DefaultStallTimeoutSec = 90
	MinStallTimeoutSec     = 10
	MaxStallTimeoutSec     = 300

	DefaultOverflowMaxDiskBytes = 32 << 20
	DefaultOverflowTTL          = 24 * time.Hour
)

// RuntimeConfig is the normalized, immutable snapshot of Advanced Mode settings.
type RuntimeConfig struct {
	Enabled                     bool
	WorkspaceRoot               string
	AllowOutsideWorkspace       bool
	Shell                       string // "auto" | "powershell" | "bash"
	DefaultTimeoutSec           int
	MaxTimeoutSec               int
	StallTimeoutSec             int
	AutoApproveReadOnlyShell    bool
	RequireConfirmOnDestructive bool
	ConfigDir                   string
}

// EffectiveShell returns the concrete shell family name ("powershell" or "bash")
// that will be used on the current OS for UI display and prompt context.
func (c RuntimeConfig) EffectiveShell() string {
	switch strings.ToLower(strings.TrimSpace(c.Shell)) {
	case "powershell":
		return "powershell"
	case "bash":
		return "bash"
	default:
		if runtime.GOOS == "windows" {
			return "powershell"
		}
		return "bash"
	}
}

// WorkspaceLabel returns a safe display label (base directory name only)
// without leaking full host filesystem paths.
func (c RuntimeConfig) WorkspaceLabel() string {
	root := strings.TrimSpace(c.WorkspaceRoot)
	if root == "" {
		return "workspace"
	}
	base := filepath.Base(filepath.Clean(root))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "workspace"
	}
	return base
}

// NormalizeRuntimeConfig converts a persisted config.AssistantAdvancedConfig
// and configDir into a clamped, safe RuntimeConfig.
func NormalizeRuntimeConfig(cfg config.AssistantAdvancedConfig, configDir string) RuntimeConfig {
	defaultTimeout := cfg.DefaultTimeoutSec
	if defaultTimeout <= 0 {
		defaultTimeout = DefaultTimeoutSec
	}
	if defaultTimeout < MinTimeoutSec {
		defaultTimeout = MinTimeoutSec
	}
	if defaultTimeout > MaxTimeoutSec {
		defaultTimeout = MaxTimeoutSec
	}

	maxTimeout := cfg.MaxTimeoutSec
	if maxTimeout <= 0 {
		maxTimeout = MaxTimeoutSec
	}
	if maxTimeout < defaultTimeout {
		maxTimeout = defaultTimeout
	}
	if maxTimeout > MaxTimeoutSec {
		maxTimeout = MaxTimeoutSec
	}

	stallTimeout := cfg.StallTimeoutSec
	if stallTimeout <= 0 {
		stallTimeout = DefaultStallTimeoutSec
	}
	if stallTimeout < MinStallTimeoutSec {
		stallTimeout = MinStallTimeoutSec
	}
	if stallTimeout > MaxStallTimeoutSec {
		stallTimeout = MaxStallTimeoutSec
	}

	shell := strings.ToLower(strings.TrimSpace(cfg.Shell))
	switch shell {
	case "powershell", "bash":
	default:
		shell = "auto"
	}

	autoApproveRO := true
	if cfg.AutoApproveReadOnlyShell != nil {
		autoApproveRO = *cfg.AutoApproveReadOnlyShell
	}
	reqConfirmDestr := true
	if cfg.RequireConfirmOnDestructive != nil {
		reqConfirmDestr = *cfg.RequireConfirmOnDestructive
	}

	cleanCfgDir := strings.TrimSpace(configDir)
	if cleanCfgDir != "" {
		if abs, err := filepath.Abs(cleanCfgDir); err == nil {
			cleanCfgDir = filepath.Clean(abs)
		} else {
			cleanCfgDir = filepath.Clean(cleanCfgDir)
		}
	}

	wsRoot := config.ResolveAssistantWorkspaceRoot(cfg.WorkspaceRoot, cleanCfgDir)
	if wsRoot != "" {
		if abs, err := filepath.Abs(wsRoot); err == nil {
			wsRoot = filepath.Clean(abs)
		} else {
			wsRoot = filepath.Clean(wsRoot)
		}
	}

	return RuntimeConfig{
		Enabled:                     cfg.Enabled,
		WorkspaceRoot:               wsRoot,
		AllowOutsideWorkspace:       cfg.AllowOutsideWorkspace,
		Shell:                       shell,
		DefaultTimeoutSec:           defaultTimeout,
		MaxTimeoutSec:               maxTimeout,
		StallTimeoutSec:             stallTimeout,
		AutoApproveReadOnlyShell:    autoApproveRO,
		RequireConfirmOnDestructive: reqConfirmDestr,
		ConfigDir:                   cleanCfgDir,
	}
}

// Runtime holds shared, concurrency-safe state for Advanced Mode across runs:
// hot-reloadable RuntimeConfig, FileMutationQueue, and OverflowStore.
type Runtime struct {
	mu       sync.RWMutex
	cfg      RuntimeConfig
	queue    *FileMutationQueue
	overflow *OverflowStore
}

// NewRuntime creates a localtools Runtime backed by the given config and configDir.
func NewRuntime(cfg config.AssistantAdvancedConfig, configDir string) *Runtime {
	rc := NormalizeRuntimeConfig(cfg, configDir)
	var shellOutDir string
	if rc.ConfigDir != "" {
		shellOutDir = config.ResolveAssistantShellOutDir(rc.ConfigDir)
	}
	return &Runtime{
		cfg:      rc,
		queue:    NewFileMutationQueue(),
		overflow: NewOverflowStore(shellOutDir, DefaultOverflowMaxDiskBytes, DefaultOverflowTTL),
	}
}

// Snapshot returns a value copy of the current RuntimeConfig.
func (r *Runtime) Snapshot() RuntimeConfig {
	if r == nil {
		return RuntimeConfig{}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg
}

// UpdateConfig hot-reloads Advanced Mode settings without restarting TinyLab.
func (r *Runtime) UpdateConfig(cfg config.AssistantAdvancedConfig) {
	if r == nil {
		return
	}
	r.mu.Lock()
	rc := NormalizeRuntimeConfig(cfg, r.cfg.ConfigDir)
	r.cfg = rc
	r.mu.Unlock()
}

// Queue returns the shared per-path FileMutationQueue.
func (r *Runtime) Queue() *FileMutationQueue {
	if r == nil {
		return nil
	}
	return r.queue
}

// Overflow returns the shared private OverflowStore.
func (r *Runtime) Overflow() *OverflowStore {
	if r == nil {
		return nil
	}
	return r.overflow
}

// EnsureWorkspaceDir ensures the configured workspace root exists before tool
// execution (creating {configDir}/workspace with 0700 if needed).
func (r *Runtime) EnsureWorkspaceDir(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return os.ErrInvalid
	}
	return os.MkdirAll(dir, 0o700)
}

// Cleanup removes expired overflow shell logs and temporary files.
func (r *Runtime) Cleanup() {
	if r != nil && r.overflow != nil {
		r.overflow.Sweep()
	}
}
