package localengine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// SystemProbe implements loopback-only TCP and HTTP diagnostics. It never
// issues a process-management operation.
type SystemProbe struct{}

func (p *SystemProbe) Probe(ctx context.Context, host string, port int) (PortStatus, error) {
	if err := validateProbeAddress(host, port); err != nil {
		return PortStatus{}, err
	}
	if host == "" {
		host = "127.0.0.1"
	} else if strings.EqualFold(host, "localhost") {
		// Do not let a hosts-file/DNS override turn a supposedly loopback
		// probe into a connection to a non-loopback address.
		host = "127.0.0.1"
	}
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err == nil {
		_ = conn.Close()
		pid, _ := lookupPortOwner(host, port)
		return PortStatus{Occupied: true, PID: pid}, nil
	}
	if ctx.Err() != nil {
		return PortStatus{}, ctx.Err()
	}
	if isConnectionRefused(err) {
		return PortStatus{}, nil
	}
	// A loopback timeout is fail-closed: starting another listener could race
	// an existing one. The owner remains unknown and is never killed.
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return PortStatus{Occupied: true}, nil
	}
	return PortStatus{}, fmt.Errorf("loopback port probe: %w", err)
}

func (p *SystemProbe) Check(ctx context.Context, host string, port int, spec config.HealthCheckSpec) error {
	if err := validateProbeAddress(host, port); err != nil {
		return err
	}
	if host == "" {
		host = "127.0.0.1"
	} else if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	typeName := spec.Type
	if typeName == "" {
		if spec.Path != "" {
			typeName = "http"
		} else {
			typeName = "tcp"
		}
	}
	timeout := time.Duration(spec.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	address := net.JoinHostPort(host, strconv.Itoa(port))
	if typeName == "tcp" {
		dialer := net.Dialer{}
		conn, err := dialer.DialContext(probeCtx, "tcp", address)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	if typeName != "http" {
		return fmt.Errorf("unsupported health check type %q", typeName)
	}
	path := spec.Path
	if path == "" {
		path = "/"
	}
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://"+address+path, nil)
	if err != nil {
		return err
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("health check redirect is not allowed")
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	expected := spec.ExpectedStatus
	if expected == 0 {
		expected = http.StatusOK
	}
	if response.StatusCode != expected {
		return fmt.Errorf("health check returned HTTP %d, want %d", response.StatusCode, expected)
	}
	return nil
}

func validateProbeAddress(host string, port int) error {
	if host != "" && !isLoopbackHost(host) {
		return fmt.Errorf("probe host %q is not loopback", host)
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("probe port %d is invalid", port)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isConnectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(strings.ToLower(err.Error()), "connection refused")
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
