//go:build windows

package localengine

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// WindowsRunner creates each engine in its own job object. The job is the
// sole termination boundary used by Stop.
type WindowsRunner struct{}

func NewWindowsRunner() *WindowsRunner { return &WindowsRunner{} }

func defaultStarter() Starter { return NewWindowsRunner() }

type windowsProcess struct {
	mu            sync.Mutex
	job           windows.Handle
	process       windows.Handle
	pid           uint32
	closed        bool
	terminateOnce sync.Once
	terminateErr  error
}

func (r *WindowsRunner) Start(ctx context.Context, launch LaunchSpec) (Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Normalize direct Starter callers as well as Manager callers. Preflight
	// checks the same paths that CreateProcess will receive below.
	normalizeEnginePaths(&launch.Engine)
	if err := Preflight(launch.Engine); err != nil {
		return nil, err
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	// Breakaway is never enabled. Setting only KILL_ON_JOB_CLOSE also makes
	// the disallow-breakaway policy explicit and auditable.
	limits.BasicLimitInformation.LimitFlags &^= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK | windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}

	environment, err := makeWindowsEnvironment(launch.Env)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	var environmentPtr *uint16
	if len(environment) != 0 {
		environmentPtr = &environment[0]
	}
	application, err := windows.UTF16PtrFromString(launch.Engine.Executable)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{launch.Engine.Executable}, launch.Args...)))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	var currentDirectory *uint16
	if launch.Engine.WorkingDir != "" {
		currentDirectory, err = windows.UTF16PtrFromString(launch.Engine.WorkingDir)
		if err != nil {
			_ = windows.CloseHandle(job)
			return nil, err
		}
	}
	startup := windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{}))}
	var processInfo windows.ProcessInformation
	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(
		application,
		commandLine,
		nil,
		nil,
		false,
		flags,
		environmentPtr,
		currentDirectory,
		&startup,
		&processInfo,
	); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("CreateProcess: %w", err)
	}

	// The process is suspended and its handles are exclusively ours. This
	// rollback is only for an assignment failure before ResumeThread; normal
	// Stop never calls TerminateProcess and never targets an existing PID.
	if err := windows.AssignProcessToJobObject(job, processInfo.Process); err != nil {
		_ = windows.TerminateProcess(processInfo.Process, 1)
		_ = windows.CloseHandle(processInfo.Process)
		_ = windows.CloseHandle(processInfo.Thread)
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	if _, err := windows.ResumeThread(processInfo.Thread); err != nil {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(processInfo.Process)
		_ = windows.CloseHandle(processInfo.Thread)
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("ResumeThread: %w", err)
	}
	_ = windows.CloseHandle(processInfo.Thread)
	return &windowsProcess{job: job, process: processInfo.Process, pid: processInfo.ProcessId}, nil
}

func (p *windowsProcess) PID() uint32 { return p.pid }

func (p *windowsProcess) Stop(ctx context.Context) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil
	}
	p.terminateOnce.Do(func() {
		p.terminateErr = windows.TerminateJobObject(p.job, 1)
	})
	if p.terminateErr != nil {
		return fmt.Errorf("TerminateJobObject: %w", p.terminateErr)
	}
	return p.waitForExit(ctx)
}

func (p *windowsProcess) Wait(ctx context.Context) error {
	return p.waitForExit(ctx)
}

func (p *windowsProcess) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	process, job := p.process, p.job
	p.mu.Unlock()
	var firstErr error
	if err := windows.CloseHandle(process); err != nil {
		firstErr = err
	}
	if err := windows.CloseHandle(job); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// OwnsProcess checks membership in this process's own job, including child and
// grandchild processes. It never opens or terminates the supplied PID.
func (p *windowsProcess) OwnsProcess(pid uint32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || pid == 0 {
		return false
	}
	_, ids, err := p.jobProcessList()
	if err != nil {
		return false
	}
	for _, candidate := range ids {
		if candidate == pid {
			return true
		}
	}
	return false
}

func (p *windowsProcess) waitForExit(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		assigned, _, err := p.jobProcessList()
		if err != nil {
			return err
		}
		event, waitErr := windows.WaitForSingleObject(p.process, 0)
		if waitErr != nil {
			return waitErr
		}
		if event == windows.WAIT_OBJECT_0 && assigned == 0 {
			return nil
		}
		wait := 50 * time.Millisecond
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return context.DeadlineExceeded
			}
			if remaining < wait {
				wait = remaining
			}
		}
		if event == windows.WAIT_OBJECT_0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		milliseconds := uint32(wait / time.Millisecond)
		if milliseconds == 0 {
			milliseconds = 1
		}
		if _, err := windows.WaitForSingleObject(p.process, milliseconds); err != nil {
			return err
		}
	}
}

// jobProcessList uses the documented JOBOBJECT_BASIC_PROCESS_ID_LIST layout.
// ULONG_PTR is pointer-sized, so the parser handles both 32- and 64-bit Windows.
func (p *windowsProcess) jobProcessList() (uint32, []uint32, error) {
	size := uint32(64)
	for range 8 {
		buffer := make([]byte, size)
		var returned uint32
		err := windows.QueryInformationJobObject(
			p.job,
			windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(&buffer[0])),
			size,
			&returned,
		)
		if err == nil {
			return parseJobProcessList(buffer)
		}
		if err != windows.ERROR_MORE_DATA && err != windows.ERROR_INSUFFICIENT_BUFFER {
			return 0, nil, err
		}
		if returned > size {
			size = returned
		} else {
			size *= 2
		}
		if size > 1<<20 {
			return 0, nil, fmt.Errorf("job process list exceeds 1 MiB")
		}
	}
	return 0, nil, fmt.Errorf("job process list did not stabilize")
}

func parseJobProcessList(buffer []byte) (uint32, []uint32, error) {
	if len(buffer) < 8 {
		return 0, nil, fmt.Errorf("short job process list")
	}
	assigned := binary.LittleEndian.Uint32(buffer[0:4])
	count := int(binary.LittleEndian.Uint32(buffer[4:8]))
	pointerSize := unsafe.Sizeof(uintptr(0))
	if count < 0 || len(buffer) < 8+count*int(pointerSize) {
		return 0, nil, fmt.Errorf("invalid job process list length")
	}
	ids := make([]uint32, 0, count)
	for i := range count {
		offset := 8 + i*int(pointerSize)
		if pointerSize == 8 {
			ids = append(ids, uint32(binary.LittleEndian.Uint64(buffer[offset:offset+8])))
		} else {
			ids = append(ids, binary.LittleEndian.Uint32(buffer[offset:offset+4]))
		}
	}
	return assigned, ids, nil
}

func makeWindowsEnvironment(overrides map[string]string) ([]uint16, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	entries := make(map[string]string)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		entries[strings.ToUpper(key)] = entry
	}
	for key, value := range overrides {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("invalid environment entry %q", key)
		}
		entries[strings.ToUpper(key)] = key + "=" + value
	}
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var block strings.Builder
	for _, key := range keys {
		block.WriteString(entries[key])
		block.WriteByte(0)
	}
	block.WriteByte(0)
	return utf16.Encode([]rune(block.String())), nil
}
