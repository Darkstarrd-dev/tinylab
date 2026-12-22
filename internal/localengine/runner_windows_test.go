//go:build windows

package localengine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/tinylab/tinylab/internal/config"
	"golang.org/x/sys/windows"
)

const helperEnvironment = "TINYLAB_LOCALENGINE_HELPER"

// TestHelperProcess is the only executable used by the Windows integration
// tests. It never starts infernix, basalt, or any service on port 8080.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnvironment) != "1" {
		return
	}
	if err := runHelperProcess(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func runHelperProcess() error {
	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	if separator < 0 || separator+1 >= len(os.Args) {
		return fmt.Errorf("helper mode is missing")
	}
	args := os.Args[separator+1:]
	mode := args[0]
	switch mode {
	case "tree":
		if len(args) != 3 {
			return fmt.Errorf("tree helper needs directory and stop file")
		}
		return runTreeHelper(args[1], args[2], "parent")
	case "child":
		if len(args) != 3 {
			return fmt.Errorf("child helper needs directory and stop file")
		}
		return runTreeHelper(args[1], args[2], "child")
	case "grandchild":
		if len(args) != 3 {
			return fmt.Errorf("grandchild helper needs directory and stop file")
		}
		return runTreeHelper(args[1], args[2], "grandchild")
	case "listen":
		if len(args) != 3 {
			return fmt.Errorf("listen helper needs address and stop files")
		}
		return runListenHelper(args[1], args[2])
	default:
		return fmt.Errorf("unknown helper mode %q", mode)
	}
}

func runTreeHelper(dir, stopFile, role string) error {
	if err := os.WriteFile(filepath.Join(dir, role+".pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		return err
	}
	if role == "grandchild" {
		return waitForHelperStop(stopFile)
	}
	childRole := "child"
	if role == "child" {
		childRole = "grandchild"
	}
	command := exec.Command(os.Args[0], "-test.run=TestHelperProcess", "--", childRole, dir, stopFile)
	command.Env = append(os.Environ(), helperEnvironment+"=1")
	if err := command.Start(); err != nil {
		return err
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	if role == "parent" {
		if err := waitForHelperFile(filepath.Join(dir, "child.pid")); err != nil {
			return err
		}
		if err := waitForHelperFile(filepath.Join(dir, "grandchild.pid")); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "parent.ready"), []byte("ready"), 0600); err != nil {
			return err
		}
	} else if err := waitForHelperFile(filepath.Join(dir, "grandchild.pid")); err != nil {
		return err
	}
	if err := waitForHelperStop(stopFile); err != nil {
		return err
	}
	return <-waitDone
}

func runListenHelper(addressFile, stopFile string) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.WriteFile(addressFile, []byte(listener.Addr().String()), 0600); err != nil {
		return err
	}
	return waitForHelperStop(stopFile)
}

func waitForHelperStop(stopFile string) error {
	for {
		if _, err := os.Stat(stopFile); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForHelperFile(path string) error {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s", path)
}

func TestWindowsRunnerTerminatesOwnedTree(t *testing.T) {
	dir := t.TempDir()
	stopFile := filepath.Join(dir, "stop")
	process := startHelperTree(t, dir, stopFile)
	defer func() {
		_ = os.WriteFile(stopFile, []byte("stop"), 0600)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = process.Stop(ctx)
		_ = process.Close()
		cancel()
	}()
	waitForTestFile(t, filepath.Join(dir, "parent.ready"))
	pids := helperTreePIDs(t, dir)
	for role, pid := range pids {
		if !helperProcessAlive(pid) {
			t.Fatalf("%s process %d is not alive before Stop", role, pid)
		}
	}
	owned := process.(ProcessOwnership)
	for role, pid := range pids {
		if !owned.OwnsProcess(pid) {
			t.Fatalf("%s process %d is not in the owned job", role, pid)
		}
	}
	assertJobLimits(t, process)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := process.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for role, pid := range pids {
		waitForHelperProcessExit(t, pid)
		t.Logf("%s process %d exited", role, pid)
	}
}

func TestWindowsRunnerKillOnJobClose(t *testing.T) {
	dir := t.TempDir()
	stopFile := filepath.Join(dir, "stop")
	process := startHelperTree(t, dir, stopFile)
	defer func() {
		_ = os.WriteFile(stopFile, []byte("stop"), 0600)
		_ = process.Close()
	}()
	waitForTestFile(t, filepath.Join(dir, "parent.ready"))
	pids := helperTreePIDs(t, dir)
	assertJobLimits(t, process)
	// Closing the last job handle is an independent ownership-lifetime test;
	// KILL_ON_JOB_CLOSE must terminate the whole tree without TerminateProcess.
	if err := process.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for role, pid := range pids {
		waitForHelperProcessExit(t, pid)
		t.Logf("%s process %d exited after job close", role, pid)
	}
}

func TestWindowsManagerExternalPortStaysAlive(t *testing.T) {
	dir := t.TempDir()
	addressFile := filepath.Join(dir, "address")
	stopFile := filepath.Join(dir, "stop")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=TestHelperProcess", "--", "listen", addressFile, stopFile)
	command.Env = append(os.Environ(), helperEnvironment+"=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	defer func() {
		_ = os.WriteFile(stopFile, []byte("stop"), 0600)
		select {
		case <-waitDone:
		case <-time.After(5 * time.Second):
			t.Errorf("external helper did not exit after stop file")
		}
	}()
	waitForTestFile(t, addressFile)
	address, err := os.ReadFile(addressFile)
	if err != nil {
		t.Fatal(err)
	}
	_, portText, err := net.SplitHostPort(strings.TrimSpace(string(address)))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	externalPID := uint32(command.Process.Pid)
	if !helperProcessAlive(externalPID) {
		t.Fatal("external helper is not alive after listen startup")
	}
	if owner, ok := lookupPortOwner("127.0.0.1", port); !ok || owner != externalPID {
		t.Fatalf("port owner = (%d, %v), want external pid %d", owner, ok, externalPID)
	}

	manager := NewManager(WithStarter(NewWindowsRunner()))
	spec := config.EngineSpec{
		ID: "external-test", Executable: executable, WorkingDir: dir,
		Host: "127.0.0.1", Port: port, StartTimeoutSec: 1,
		HealthCheck: config.HealthCheckSpec{Type: "tcp", IntervalMs: 10},
	}
	if err := manager.Register(spec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Start(ctx, spec.ID); !errors.Is(err, ErrExternalOccupied) {
		t.Fatalf("Start error = %v, want ErrExternalOccupied", err)
	}
	if err := manager.Stop(ctx, spec.ID); !errors.Is(err, ErrExternalOccupied) {
		t.Fatalf("Stop error = %v, want ErrExternalOccupied", err)
	}
	if !helperProcessAlive(externalPID) {
		t.Fatal("external process was terminated by Start or Stop")
	}
}

func TestWindowsSystemProbeUnusedPortIsNotOccupied(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	status, err := (&SystemProbe{}).Probe(context.Background(), "127.0.0.1", port)
	if err != nil {
		t.Fatalf("SystemProbe.Probe on unused port returned error: %v", err)
	}
	if status.Occupied {
		t.Fatalf("SystemProbe.Probe on unused port reported Occupied=true: %+v", status)
	}
}

func startHelperTree(t *testing.T, dir, stopFile string) Process {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launch := LaunchSpec{
		EngineID: "helper-tree",
		Engine: config.EngineSpec{
			Executable: executable, WorkingDir: dir, Host: "127.0.0.1", Port: 19201,
		},
		Args: []string{"-test.run=TestHelperProcess", "--", "tree", dir, stopFile},
		Env:  map[string]string{helperEnvironment: "1"},
	}
	process, err := NewWindowsRunner().Start(context.Background(), launch)
	if err != nil {
		t.Fatalf("start helper tree: %v", err)
	}
	return process
}

func assertJobLimits(t *testing.T, process Process) {
	t.Helper()
	windowsProcess := process.(*windowsProcess)
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	var returned uint32
	if err := windows.QueryInformationJobObject(
		windowsProcess.job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
		&returned,
	); err != nil {
		t.Fatalf("QueryInformationJobObject: %v", err)
	}
	if limits.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
		t.Fatalf("KILL_ON_JOB_CLOSE is not enabled: %#x", limits.BasicLimitInformation.LimitFlags)
	}
	if limits.BasicLimitInformation.LimitFlags&(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK) != 0 {
		t.Fatalf("breakaway is enabled: %#x", limits.BasicLimitInformation.LimitFlags)
	}
}

func helperTreePIDs(t *testing.T, dir string) map[string]uint32 {
	t.Helper()
	result := make(map[string]uint32)
	for _, role := range []string{"parent", "child", "grandchild"} {
		data, err := os.ReadFile(filepath.Join(dir, role+".pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		result[role] = uint32(pid)
	}
	return result
}

func helperProcessAlive(pid uint32) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	event, err := windows.WaitForSingleObject(handle, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}

func waitForHelperProcessExit(t *testing.T, pid uint32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !helperProcessAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d is still alive", pid)
}

func waitForTestFile(t *testing.T, path string) {
	t.Helper()
	if err := waitForHelperFile(path); err != nil {
		t.Fatal(err)
	}
}
