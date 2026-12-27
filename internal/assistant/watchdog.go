package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultTTFTTimeout is the default first-chunk silence timeout for remote models.
	DefaultTTFTTimeout = 180 * time.Second
	// DefaultLocalTTFTTimeout is the relaxed first-chunk silence timeout for
	// local models (e.g. LocalEngine prefill on large prompts).
	DefaultLocalTTFTTimeout = 10 * time.Minute
	// DefaultStreamIdleTimeout is the default inter-chunk silence timeout after
	// the first stream chunk has arrived.
	DefaultStreamIdleTimeout = 90 * time.Second
)

var (
	// ErrStreamTTFTTimeout is returned when no chunk arrives from the upstream
	// LLM stream before the TTFT watchdog expires.
	ErrStreamTTFTTimeout = errors.New("upstream LLM stream timed out waiting for first token")

	// ErrStreamIdleTimeout is returned when an active upstream LLM stream goes
	// silent past the inter-chunk idle watchdog threshold.
	ErrStreamIdleTimeout = errors.New("upstream LLM stream timed out due to inactivity")
)

// StreamWatchdogConfig configures silence timeouts for ProxyLLMClient.StreamChat.
// Zero or negative fields fall back to production defaults.
type StreamWatchdogConfig struct {
	TTFTTimeout       time.Duration
	LocalTTFTTimeout  time.Duration
	StreamIdleTimeout time.Duration
}

func (c StreamWatchdogConfig) resolveTTFT(model string, localResolver func(string) bool) time.Duration {
	isLocal := false
	if localResolver != nil {
		isLocal = localResolver(model)
	} else {
		isLocal = isLocalModelName(model)
	}
	if isLocal {
		if c.LocalTTFTTimeout > 0 {
			return c.LocalTTFTTimeout
		}
		return DefaultLocalTTFTTimeout
	}
	if c.TTFTTimeout > 0 {
		return c.TTFTTimeout
	}
	return DefaultTTFTTimeout
}

func (c StreamWatchdogConfig) resolveStreamIdle() time.Duration {
	if c.StreamIdleTimeout > 0 {
		return c.StreamIdleTimeout
	}
	return DefaultStreamIdleTimeout
}

func isLocalModelName(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "local/") ||
		strings.HasPrefix(m, "local:") ||
		strings.HasPrefix(m, "localengine/") ||
		strings.HasPrefix(m, "local_engine/")
}

// userWaitTracker tracks active interactive user wait periods (such as waiting
// on ApprovalBroker.Wait) so stream/idle watchdogs never fire while the user is
// reading an approval card.
type userWaitTracker struct {
	active atomic.Int32
}

// Begin marks the start of a user wait interval and returns an idempotent
// closure to end it.
func (u *userWaitTracker) Begin() func() {
	if u == nil {
		return func() {}
	}
	u.active.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() {
			u.active.Add(-1)
		})
	}
}

// IsWaiting reports whether at least one user wait interval is currently active.
func (u *userWaitTracker) IsWaiting() bool {
	if u == nil {
		return false
	}
	return u.active.Load() > 0
}

type userWaitCtxKey struct{}

func withUserWaitTracker(ctx context.Context, w *userWaitTracker) context.Context {
	if w == nil {
		return ctx
	}
	return context.WithValue(ctx, userWaitCtxKey{}, w)
}

func userWaitTrackerFromContext(ctx context.Context) *userWaitTracker {
	if ctx == nil {
		return nil
	}
	w, _ := ctx.Value(userWaitCtxKey{}).(*userWaitTracker)
	return w
}
