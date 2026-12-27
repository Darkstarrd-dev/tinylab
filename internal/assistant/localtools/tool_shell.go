package localtools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/assistant"
)

// shellExecRequest carries platform-independent execution parameters.
type shellExecRequest struct {
	Command      string
	Cwd          string
	Shell        string // "auto" | "powershell" | "bash"
	Timeout      time.Duration
	StallTimeout time.Duration
	Env          []string
	TempDir      string // private directory for temporary .ps1 script on Windows
}

// shellExecResult carries the outcome of a single shell execution.
type shellExecResult struct {
	Output     string
	ExitCode   int
	WallTimeMs int64
	ShellName  string
	TimedOut   bool
	Stalled    bool
	Canceled   bool
	Overflowed bool
}

// boundedOutputCapture collects up to maxBytes of combined stdout+stderr while
// continuing to drain incoming bytes (so the child never blocks on a full pipe)
// and signaling activity on every write to reset the Stall Guard timer.
type boundedOutputCapture struct {
	mu          sync.Mutex
	buf         bytes.Buffer
	maxBytes    int
	overflowed  bool
	onActivity  func()
}

func newBoundedOutputCapture(maxBytes int, onActivity func()) *boundedOutputCapture {
	return &boundedOutputCapture{
		maxBytes:   maxBytes,
		onActivity: onActivity,
	}
}

func (c *boundedOutputCapture) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.onActivity != nil {
		c.onActivity()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rem := c.maxBytes - c.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = c.buf.Write(p)
		} else {
			_, _ = c.buf.Write(p[:rem])
			c.overflowed = true
		}
	} else {
		c.overflowed = true
	}
	return len(p), nil
}

func (c *boundedOutputCapture) Snapshot() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String(), c.overflowed
}

func drainPipeToCapture(r io.Reader, cap *boundedOutputCapture) {
	buf := make([]byte, 16*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = cap.Write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (p *LocalToolProvider) execShell(ctx context.Context, args map[string]any) assistant.ToolResult {
	cmdStr, _ := args["command"].(string)
	cmdStr = strings.TrimSpace(cmdStr)
	if cmdStr == "" {
		return validationError("command is required")
	}
	if len(cmdStr) > MaxShellCommandBytes {
		return validationError(fmt.Sprintf("command exceeds %d bytes limit", MaxShellCommandBytes))
	}

	rawCwd, _ := args["cwd"].(string)
	rawCwd = strings.TrimSpace(rawCwd)
	if rawCwd == "" {
		rawCwd = "."
	}
	cwdResolved, cwdDisplay, err := p.guard.Resolve(rawCwd, OpCwd)
	if err != nil {
		return pathErrorToToolResult(err)
	}
	// Ensure workspace root exists if executing in the default workspace.
	if err := os.MkdirAll(p.guard.WorkspaceRoot, 0o700); err != nil {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("failed to prepare workspace: %v", err)},
		}
	}
	if info, statErr := os.Stat(cwdResolved); statErr != nil || !info.IsDir() {
		return validationError(fmt.Sprintf("cwd %q does not exist or is not a directory", cwdDisplay))
	}

	timeoutSec := intArg(args, "timeout", p.cfg.DefaultTimeoutSec)
	if timeoutSec <= 0 {
		timeoutSec = p.cfg.DefaultTimeoutSec
	}
	if timeoutSec < MinTimeoutSec {
		timeoutSec = MinTimeoutSec
	}
	if timeoutSec > p.cfg.MaxTimeoutSec {
		timeoutSec = p.cfg.MaxTimeoutSec
	}

	stallSec := p.cfg.StallTimeoutSec
	if stallSec <= 0 {
		stallSec = DefaultStallTimeoutSec
	}

	env := BuildSanitizedEnv(map[string]string{
		"POWERSHELL_TELEMETRY_OPTOUT": "1",
		"TERM":                        "dumb",
		"CI":                          "true",
		"GIT_TERMINAL_PROMPT":         "0",
	})

	tempDir := ""
	if p.overflow != nil {
		tempDir = p.overflow.Dir()
	}

	res, err := executeShellPlatform(ctx, shellExecRequest{
		Command:      cmdStr,
		Cwd:          cwdResolved,
		Shell:        p.cfg.Shell,
		Timeout:      time.Duration(timeoutSec) * time.Second,
		StallTimeout: time.Duration(stallSec) * time.Second,
		Env:          env,
		TempDir:      tempDir,
	})
	if err != nil {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "SHELL_EXEC_ERROR", Message: RedactLocalOutput(err.Error())},
		}
	}

	redactedFull := RedactLocalOutput(res.Output)
	tailed, tailTruncated := TruncateTail(redactedFull, MaxShellReturnLines, MaxShellReturnBytes)
	truncated := res.Overflowed || tailTruncated

	overflowLogID := ""
	if truncated && p.overflow != nil && p.overflow.Dir() != "" {
		if id, saveErr := p.overflow.Save(p.ownerID, p.sessionID, redactedFull); saveErr == nil {
			overflowLogID = id
		}
	}

	ok := res.ExitCode == 0 && !res.TimedOut && !res.Stalled && !res.Canceled
	data := map[string]any{
		"output":         tailed,
		"exitCode":       res.ExitCode,
		"wallTimeMs":     res.WallTimeMs,
		"cwd":            cwdDisplay,
		"shell":          res.ShellName,
		"timedOut":       res.TimedOut,
		"stalled":        res.Stalled,
		"canceled":       res.Canceled,
		"truncated":      truncated,
		"overflowLogId":  overflowLogID,
		"fullOutputPath": overflowLogID,
	}

	tr := assistant.ToolResult{
		OK:        ok,
		Truncated: truncated,
		Data:      data,
		Metadata: map[string]any{
			"budgetManaged": true,
			"exitCode":      res.ExitCode,
			"wallTimeMs":    res.WallTimeMs,
			"shell":         res.ShellName,
		},
	}
	if !ok {
		code := "COMMAND_FAILED"
		msg := fmt.Sprintf("command exited with code %d", res.ExitCode)
		if res.Canceled {
			code = "COMMAND_CANCELED"
			msg = "command canceled by caller"
		} else if res.TimedOut {
			code = "COMMAND_TIMEOUT"
			msg = fmt.Sprintf("command timed out after %ds", timeoutSec)
		} else if res.Stalled {
			code = "COMMAND_STALLED"
			msg = fmt.Sprintf("command stalled with no output for %ds", stallSec)
		}
		tr.Error = &assistant.ToolError{Code: code, Message: msg}
	}
	return tr
}
