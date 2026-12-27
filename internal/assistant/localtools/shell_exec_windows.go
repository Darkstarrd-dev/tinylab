//go:build windows

package localtools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func resolveWindowsShell(pref string) (exePath string, family string, err error) {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case "bash":
		p, err := findWindowsGitBash()
		if err != nil {
			return "", "", err
		}
		return p, "bash", nil
	default: // "auto" | "powershell"
		if p, err := exec.LookPath("pwsh.exe"); err == nil && p != "" {
			return p, "powershell", nil
		}
		if sysRoot := os.Getenv("SystemRoot"); sysRoot != "" {
			candidate := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
			if _, err := os.Stat(candidate); err == nil {
				return candidate, "powershell", nil
			}
		}
		if p, err := exec.LookPath("powershell.exe"); err == nil && p != "" {
			return p, "powershell", nil
		}
		return "", "", fmt.Errorf("neither pwsh.exe nor powershell.exe found in PATH")
	}
}

func findWindowsGitBash() (string, error) {
	candidates := []string{}
	if pf := os.Getenv("ProgramFiles"); pf != "" {
		candidates = append(candidates,
			filepath.Join(pf, "Git", "bin", "bash.exe"),
			filepath.Join(pf, "Git", "usr", "bin", "bash.exe"),
		)
	}
	if gitExe, err := exec.LookPath("git.exe"); err == nil && gitExe != "" {
		gitRoot := filepath.Dir(filepath.Dir(gitExe))
		candidates = append(candidates,
			filepath.Join(gitRoot, "bin", "bash.exe"),
			filepath.Join(gitRoot, "usr", "bin", "bash.exe"),
		)
	}
	if bashExe, err := exec.LookPath("bash.exe"); err == nil && bashExe != "" {
		candidates = append(candidates, bashExe)
	}

	sysRoot := strings.ToLower(os.Getenv("SystemRoot"))
	for _, c := range candidates {
		clean := filepath.Clean(c)
		low := strings.ToLower(clean)
		// Exclude WSL forwarder System32\bash.exe so Job Object containment stays valid.
		if sysRoot != "" && strings.HasPrefix(low, filepath.Join(sysRoot, "system32")) {
			continue
		}
		if strings.Contains(low, `\windows\system32\bash.exe`) {
			continue
		}
		if info, err := os.Stat(clean); err == nil && !info.IsDir() {
			return clean, nil
		}
	}
	return "", fmt.Errorf("Git Bash not found on Windows; switch assistant.advancedMode.shell to 'powershell' or 'auto'")
}

func buildPowerShellScript(userCmd string) []byte {
	var b strings.Builder
	// UTF-8 BOM guarantees Windows PowerShell 5.1 reads the script as UTF-8 instead of system ANSI/GBK.
	b.Write([]byte{0xEF, 0xBB, 0xBF})
	b.WriteString("$ErrorActionPreference = 'Continue'\r\n")
	b.WriteString("$ProgressPreference = 'SilentlyContinue'\r\n")
	b.WriteString("try {\r\n")
	b.WriteString("  [Console]::InputEncoding  = [System.Text.UTF8Encoding]::new($false)\r\n")
	b.WriteString("  [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\r\n")
	b.WriteString("  $OutputEncoding           = [System.Text.UTF8Encoding]::new($false)\r\n")
	b.WriteString("} catch {}\r\n")
	b.WriteString("# --- User Command Start ---\r\n")
	b.WriteString(userCmd)
	b.WriteString("\r\n# --- User Command End ---\r\n")
	b.WriteString("$__tl_ok = $?\r\n")
	b.WriteString("if ($__tl_ok) { exit 0 }\r\n")
	b.WriteString("if (($LASTEXITCODE -eq 0) -and ($Error.Count -gt 0) -and (\"$($Error[0].FullyQualifiedErrorId)\" -like \"NativeCommandError*\")) { exit 0 }\r\n")
	b.WriteString("if ($null -ne $LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit $LASTEXITCODE }\r\n")
	b.WriteString("exit 1\r\n")
	return []byte(b.String())
}

func executeShellPlatform(ctx context.Context, req shellExecRequest) (shellExecResult, error) {
	exePath, family, err := resolveWindowsShell(req.Shell)
	if err != nil {
		return shellExecResult{}, err
	}

	var args []string
	var cleanupScript func()
	if family == "powershell" {
		scriptDir := req.TempDir
		var ownedTempDir string
		if scriptDir == "" {
			tmpDir, mkErr := os.MkdirTemp("", "tinylab-ps-*")
			if mkErr != nil {
				return shellExecResult{}, fmt.Errorf("create temp script dir: %w", mkErr)
			}
			scriptDir = tmpDir
			ownedTempDir = tmpDir
		} else {
			if mkErr := os.MkdirAll(scriptDir, 0o700); mkErr != nil {
				return shellExecResult{}, fmt.Errorf("prepare script dir: %w", mkErr)
			}
		}
		scriptPath := filepath.Join(scriptDir, fmt.Sprintf("exec-%s.ps1", newUUIDv4()))
		if wErr := atomicWriteWorkspaceFile(scriptPath, buildPowerShellScript(req.Command), 0o600); wErr != nil {
			if ownedTempDir != "" {
				_ = os.RemoveAll(ownedTempDir)
			}
			return shellExecResult{}, fmt.Errorf("write temp ps1: %w", wErr)
		}
		cleanupScript = func() {
			_ = os.Remove(scriptPath)
			if ownedTempDir != "" {
				_ = os.RemoveAll(ownedTempDir)
			}
		}
		defer cleanupScript()

		args = []string{
			"-NoLogo",
			"-NoProfile",
			"-NonInteractive",
			"-ExecutionPolicy", "Bypass",
			"-File", scriptPath,
		}
	} else {
		args = []string{"-c", req.Command}
	}

	// 1. Create Job Object with KILL_ON_JOB_CLOSE and breakaway explicitly disabled.
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return shellExecResult{}, fmt.Errorf("CreateJobObject: %w", err)
	}
	defer windows.CloseHandle(job)

	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	limits.BasicLimitInformation.LimitFlags &^= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK | windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	); err != nil {
		return shellExecResult{}, fmt.Errorf("SetInformationJobObject: %w", err)
	}

	// 2. Create anonymous pipe for merged stdout+stderr and NUL handle for stdin.
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		return shellExecResult{}, fmt.Errorf("os.Pipe: %w", err)
	}
	defer rPipe.Close()

	// Make child's write end inheritable, keep parent's read end non-inheritable.
	wHandle := windows.Handle(wPipe.Fd())
	rHandle := windows.Handle(rPipe.Fd())
	_ = windows.SetHandleInformation(rHandle, windows.HANDLE_FLAG_INHERIT, 0)
	if err := windows.SetHandleInformation(wHandle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = wPipe.Close()
		return shellExecResult{}, fmt.Errorf("SetHandleInformation(stdout): %w", err)
	}

	nulPath, _ := windows.UTF16PtrFromString("NUL")
	var nulSA windows.SecurityAttributes
	nulSA.Length = uint32(unsafe.Sizeof(nulSA))
	nulSA.InheritHandle = 1
	nulHandle, err := windows.CreateFile(
		nulPath,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		&nulSA,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		_ = wPipe.Close()
		return shellExecResult{}, fmt.Errorf("open NUL stdin: %w", err)
	}

	// 3. Build UTF-16 environment block.
	envBlock := encodeWindowsEnvBlock(req.Env)
	var envPtr *uint16
	if len(envBlock) > 0 {
		envPtr = &envBlock[0]
	}

	appPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		_ = wPipe.Close()
		_ = windows.CloseHandle(nulHandle)
		return shellExecResult{}, err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exePath}, args...)))
	if err != nil {
		_ = wPipe.Close()
		_ = windows.CloseHandle(nulHandle)
		return shellExecResult{}, err
	}
	var cwdPtr *uint16
	if req.Cwd != "" {
		cwdPtr, err = windows.UTF16PtrFromString(req.Cwd)
		if err != nil {
			_ = wPipe.Close()
			_ = windows.CloseHandle(nulHandle)
			return shellExecResult{}, err
		}
	}

	startup := windows.StartupInfo{
		Cb:         uint32(unsafe.Sizeof(windows.StartupInfo{})),
		Flags:      windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW,
		ShowWindow: windows.SW_HIDE,
		StdInput:   nulHandle,
		StdOutput:  wHandle,
		StdErr:     wHandle,
	}
	var procInfo windows.ProcessInformation
	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_UNICODE_ENVIRONMENT)

	startTime := time.Now()
	if err := windows.CreateProcess(
		appPtr,
		cmdLinePtr,
		nil,
		nil,
		true, // inherit handles (stdin=NUL, stdout/stderr=wHandle)
		flags,
		envPtr,
		cwdPtr,
		&startup,
		&procInfo,
	); err != nil {
		_ = wPipe.Close()
		_ = windows.CloseHandle(nulHandle)
		return shellExecResult{}, fmt.Errorf("CreateProcess: %w", err)
	}

	// Close parent-side child handles immediately so EOF triggers cleanly when child tree exits.
	_ = wPipe.Close()
	_ = windows.CloseHandle(nulHandle)

	defer windows.CloseHandle(procInfo.Process)

	// Assign suspended process to Job Object BEFORE ResumeThread (zero race window).
	if err := windows.AssignProcessToJobObject(job, procInfo.Process); err != nil {
		_ = windows.TerminateProcess(procInfo.Process, 1)
		_ = windows.CloseHandle(procInfo.Thread)
		return shellExecResult{}, fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	if _, err := windows.ResumeThread(procInfo.Thread); err != nil {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(procInfo.Thread)
		return shellExecResult{}, fmt.Errorf("ResumeThread: %w", err)
	}
	_ = windows.CloseHandle(procInfo.Thread)

	// 4. Start output reader goroutine + Hard Timeout + Stall Guard.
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

	procDone := make(chan struct{})
	go func() {
		defer close(procDone)
		_, _ = windows.WaitForSingleObject(procInfo.Process, windows.INFINITE)
	}()

	hardTimer := time.NewTimer(req.Timeout)
	defer hardTimer.Stop()
	stallTimer := time.NewTimer(req.StallTimeout)
	defer stallTimer.Stop()

	var terminateOnce sync.Once
	killTree := func() {
		terminateOnce.Do(func() {
			_ = windows.TerminateJobObject(job, 1)
		})
	}

	timedOut := false
	stalled := false
	canceled := false

waitLoop:
	for {
		select {
		case <-procDone:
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
			killTree()
			break waitLoop
		case <-stallTimer.C:
			stalled = true
			killTree()
			break waitLoop
		case <-ctx.Done():
			canceled = true
			killTree()
			break waitLoop
		}
	}

	// Ensure process has exited and drain pipe for up to 2s before forcing rPipe.Close().
	if timedOut || stalled || canceled {
		select {
		case <-procDone:
		case <-time.After(2 * time.Second):
		}
	} else {
		// Even on normal exit, terminate any lingering background grandchildren in the job
		// once the main shell process exits if they hold the stdout pipe open past 2s.
	}

	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		killTree()
		_ = rPipe.Close()
		<-readDone
	}

	var exitCode uint32
	if err := windows.GetExitCodeProcess(procInfo.Process, &exitCode); err != nil {
		exitCode = 1
	}
	if timedOut || stalled || canceled {
		if exitCode == 0 {
			exitCode = 1
		}
	}

	output, overflowed := capture.Snapshot()
	wallMs := time.Since(startTime).Milliseconds()
	if wallMs < 0 {
		wallMs = 0
	}

	return shellExecResult{
		Output:     output,
		ExitCode:   int(exitCode),
		WallTimeMs: wallMs,
		ShellName:  family,
		TimedOut:   timedOut,
		Stalled:    stalled,
		Canceled:   canceled,
		Overflowed: overflowed,
	}, nil
}

func encodeWindowsEnvBlock(env []string) []uint16 {
	if len(env) == 0 {
		return nil
	}
	var b strings.Builder
	for _, entry := range env {
		if entry == "" {
			continue
		}
		b.WriteString(entry)
		b.WriteByte(0)
	}
	b.WriteByte(0)
	return utf16.Encode([]rune(b.String()))
}
