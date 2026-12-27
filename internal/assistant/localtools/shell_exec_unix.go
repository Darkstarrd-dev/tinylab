//go:build !windows

package localtools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const unixForceKillGrace = 5 * time.Second

func resolveUnixShell(pref string) (string, string, error) {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "powershell":
		if p, err := exec.LookPath("pwsh"); err == nil && p != "" {
			return p, "powershell", nil
		}
		return "", "", fmt.Errorf("pwsh not found in PATH")
	default:
		if _, err := os.Stat("/bin/bash"); err == nil {
			return "/bin/bash", "bash", nil
		}
		if p, err := exec.LookPath("bash"); err == nil && p != "" {
			return p, "bash", nil
		}
		if _, err := os.Stat("/bin/sh"); err == nil {
			return "/bin/sh", "sh", nil
		}
		if p, err := exec.LookPath("sh"); err == nil && p != "" {
			return p, "sh", nil
		}
		return "", "", fmt.Errorf("no POSIX shell (bash/sh) found")
	}
}

func executeShellPlatform(ctx context.Context, req shellExecRequest) (shellExecResult, error) {
	exePath, family, err := resolveUnixShell(req.Shell)
	if err != nil {
		return shellExecResult{}, err
	}

	var args []string
	if family == "powershell" {
		args = []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", req.Command}
	} else {
		args = []string{"-c", req.Command}
	}

	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		return shellExecResult{}, fmt.Errorf("os.Pipe: %w", err)
	}
	defer rPipe.Close()

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		_ = wPipe.Close()
		return shellExecResult{}, fmt.Errorf("open /dev/null: %w", err)
	}

	cmd := exec.Command(exePath, args...)
	cmd.Dir = req.Cwd
	cmd.Env = req.Env
	cmd.Stdin = devNull
	cmd.Stdout = wPipe
	cmd.Stderr = wPipe
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	startTime := time.Now()
	if err := cmd.Start(); err != nil {
		_ = wPipe.Close()
		_ = devNull.Close()
		return shellExecResult{}, fmt.Errorf("start shell: %w", err)
	}
	_ = wPipe.Close()
	_ = devNull.Close()

	pgid := cmd.Process.Pid
	activityCh := make(chan struct{}, 1)
	capture := newBoundedOutputCapture(MaxShellCaptureBytes, func() {
		select {
		case activityCh <- struct{}{}:
		default:
		}
	})

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		drainPipeToCapture(rPipe, capture)
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	hardTimer := time.NewTimer(req.Timeout)
	defer hardTimer.Stop()
	stallTimer := time.NewTimer(req.StallTimeout)
	defer stallTimer.Stop()

	var killOnce sync.Once
	terminateGroup := func() {
		killOnce.Do(func() {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
			go func() {
				timer := time.NewTimer(unixForceKillGrace)
				defer timer.Stop()
				select {
				case <-readDone:
				case <-timer.C:
					_ = syscall.Kill(-pgid, syscall.SIGKILL)
				}
			}()
		})
	}

	timedOut := false
	stalled := false
	canceled := false
	var waitErr error

waitLoop:
	for {
		select {
		case waitErr = <-waitCh:
			break waitLoop
		case <-activityCh:
			if !stallTimer.Stop() {
				select {
				case <-stallTimer.C:
				default:
				}
			}
			stallTimer.Reset(req.StallTimeout)
		case <-hardTimer.C:
			timedOut = true
			terminateGroup()
			break waitLoop
		case <-stallTimer.C:
			stalled = true
			terminateGroup()
			break waitLoop
		case <-ctx.Done():
			canceled = true
			terminateGroup()
			break waitLoop
		}
	}

	if timedOut || stalled || canceled {
		select {
		case waitErr = <-waitCh:
		case <-time.After(unixForceKillGrace + time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			_ = rPipe.Close()
		}
	}

	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = rPipe.Close()
		<-readDone
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}
	if (timedOut || stalled || canceled) && exitCode == 0 {
		exitCode = 1
	}

	output, overflowed := capture.Snapshot()
	wallMs := time.Since(startTime).Milliseconds()
	if wallMs < 0 {
		wallMs = 0
	}

	return shellExecResult{
		Output:     output,
		ExitCode:   exitCode,
		WallTimeMs: wallMs,
		ShellName:  family,
		TimedOut:   timedOut,
		Stalled:    stalled,
		Canceled:   canceled,
		Overflowed: overflowed,
	}, nil
}
