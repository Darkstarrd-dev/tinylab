package assistant

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

// DefaultApprovalTimeout caps how long a paused run waits for user approval
// before automatically timing out as rejected.
const DefaultApprovalTimeout = 5 * time.Minute

// ErrApprovalNotFound is returned when resolving an unknown or already-settled
// approval ID.
var ErrApprovalNotFound = errors.New("approval request not found or already resolved")

// ApprovalRequest describes one pending tool invocation awaiting user decision.
type ApprovalRequest struct {
	ApprovalID     string         `json:"approvalId"`
	RunID          string         `json:"runId"`
	CallID         string         `json:"callId"`
	ToolName       string         `json:"toolName"`
	Domain         string         `json:"domain"`
	Risk           RiskLevel      `json:"risk"`
	Summary        string         `json:"summary"`
	Reason         string         `json:"reason,omitempty"`
	Arguments      map[string]any `json:"arguments"`
	ExpiresAt      int64          `json:"expiresAt"`
	uiConfirmNonce string         // unexported 128-bit hex nonce; never persisted to sessions or logs
}

// UIConfirmNonce returns the per-approval 128-bit hex confirmation nonce
// delivered solely over the originating SSE stream.
func (r ApprovalRequest) UIConfirmNonce() string {
	return r.uiConfirmNonce
}

// ApprovalDecision is the user's response to an ApprovalRequest.
type ApprovalDecision struct {
	Approved bool   `json:"approved"`
	Reason   string `json:"reason,omitempty"`
	TimedOut bool   `json:"timedOut,omitempty"`
}

type pendingApproval struct {
	req ApprovalRequest
	ch  chan ApprovalDecision
}

// ApprovalBroker coordinates interactive approvals between the running agent
// loop and external HTTP/UI decision endpoints. Safe for concurrent use and
// guaranteed not to leak goroutines on cancellation or timeout.
type ApprovalBroker struct {
	mu      sync.Mutex
	timeout time.Duration
	pending map[string]*pendingApproval // key: runID + ":" + approvalID
}

// NewApprovalBroker creates an ApprovalBroker with the given timeout
// (<=0 falls back to DefaultApprovalTimeout).
func NewApprovalBroker(timeout time.Duration) *ApprovalBroker {
	if timeout <= 0 {
		timeout = DefaultApprovalTimeout
	}
	return &ApprovalBroker{
		timeout: timeout,
		pending: make(map[string]*pendingApproval),
	}
}

func approvalKey(runID, approvalID string) string {
	return runID + ":" + approvalID
}

// Wait registers a new pending ApprovalRequest and blocks until resolved,
// canceled, or timed out. Calling onRegistered before waiting lets callers
// emit the approval_required SSE event with zero race against fast UI responses.
func (b *ApprovalBroker) Wait(ctx context.Context, req ApprovalRequest, onRegistered func(ApprovalRequest)) (ApprovalDecision, error) {
	if req.ApprovalID == "" {
		req.ApprovalID = newRandomID("apr")
	}
	if req.uiConfirmNonce == "" {
		req.uiConfirmNonce = newRandomHex(16) // 128-bit nonce
	}
	deadline := time.Now().Add(b.timeout)
	req.ExpiresAt = deadline.UnixMilli()

	pa := &pendingApproval{
		req: req,
		ch:  make(chan ApprovalDecision, 1),
	}
	key := approvalKey(req.RunID, req.ApprovalID)

	b.mu.Lock()
	b.pending[key] = pa
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(b.pending, key)
		b.mu.Unlock()
	}()

	if onRegistered != nil {
		onRegistered(req)
	}

	timer := time.NewTimer(b.timeout)
	defer timer.Stop()

	select {
	case dec := <-pa.ch:
		return dec, nil
	case <-ctx.Done():
		return ApprovalDecision{Approved: false, Reason: "run canceled"}, ctx.Err()
	case <-timer.C:
		return ApprovalDecision{
			Approved: false,
			TimedOut: true,
			Reason:   fmt.Sprintf("approval timed out after %s", b.timeout),
		}, nil
	}
}

// Resolve delivers a user approval/rejection to a waiting agent step without
// nonce verification (for in-process callers and unit tests).
func (b *ApprovalBroker) Resolve(runID, approvalID string, dec ApprovalDecision) error {
	key := approvalKey(runID, approvalID)
	b.mu.Lock()
	pa, ok := b.pending[key]
	if ok {
		delete(b.pending, key)
	}
	b.mu.Unlock()
	if !ok {
		return ErrApprovalNotFound
	}
	select {
	case pa.ch <- dec:
	default:
	}
	return nil
}

// ResolveWithNonce verifies the 128-bit uiConfirmNonce in constant time before
// delivering the approval decision. On nonce mismatch the pending approval
// remains intact and ErrInvalidApprovalNonce is returned.
func (b *ApprovalBroker) ResolveWithNonce(runID, approvalID, nonce string, dec ApprovalDecision) error {
	key := approvalKey(runID, approvalID)
	b.mu.Lock()
	pa, ok := b.pending[key]
	if !ok {
		b.mu.Unlock()
		return ErrApprovalNotFound
	}
	expected := pa.req.uiConfirmNonce
	if expected == "" || len(nonce) != len(expected) || subtle.ConstantTimeCompare([]byte(nonce), []byte(expected)) != 1 {
		b.mu.Unlock()
		return ErrInvalidApprovalNonce
	}
	delete(b.pending, key)
	b.mu.Unlock()

	select {
	case pa.ch <- dec:
	default:
	}
	return nil
}

// PendingForRun returns a snapshot of currently awaiting approvals for a run.
func (b *ApprovalBroker) PendingForRun(runID string) []ApprovalRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []ApprovalRequest
	for _, pa := range b.pending {
		if pa.req.RunID == runID {
			out = append(out, pa.req)
		}
	}
	return out
}

func newRandomID(prefix string) string {
	return prefix + "-" + newRandomHex(8)
}

func newRandomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
