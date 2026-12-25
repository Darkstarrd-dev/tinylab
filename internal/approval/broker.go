package approval

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"
)

// BrokerOptions 配置共享审批 Broker 的行为。
type BrokerOptions struct {
	Timeout       time.Duration
	UIGracePeriod time.Duration
	ResultTTL     time.Duration
	OnWakeUI      func()
	OnPending     func(req Request)
	OnResolved    func(req Request)
}

type entry struct {
	req        Request
	execFn     func(context.Context) (any, error)
	execOnce   sync.Once
	execResult *ExecutionResult
	doneCh     chan struct{}
	timer      *time.Timer
	expireAt   time.Time
}

// Broker 协调高危操作审批、活跃 UI 感知、防自批 nonce 校验与单次执行结果缓存。
type Broker struct {
	mu            sync.Mutex
	timeout       time.Duration
	uiGracePeriod time.Duration
	resultTTL     time.Duration
	onWakeUI      func()
	onPending     func(req Request)
	onResolved    func(req Request)

	pending     map[string]*entry
	history     map[string]*entry
	subscribers map[chan Event]struct{}
	uiWaiters   []chan struct{}
}

// NewBroker 创建共享审批 Broker。
func NewBroker(opts BrokerOptions) *Broker {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.UIGracePeriod < 0 {
		opts.UIGracePeriod = 0
	} else if opts.UIGracePeriod == 0 {
		opts.UIGracePeriod = DefaultUIGracePeriod
	}
	if opts.ResultTTL <= 0 {
		opts.ResultTTL = DefaultResultTTL
	}
	return &Broker{
		timeout:       opts.Timeout,
		uiGracePeriod: opts.UIGracePeriod,
		resultTTL:     opts.ResultTTL,
		onWakeUI:      opts.OnWakeUI,
		onPending:     opts.OnPending,
		onResolved:    opts.OnResolved,
		pending:       make(map[string]*entry),
		history:       make(map[string]*entry),
		subscribers:   make(map[chan Event]struct{}),
	}
}

// Subscribe 注册一个 Web UI SSE 客户端，返回事件通道与取消函数。
func (b *Broker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	waiters := b.uiWaiters
	b.uiWaiters = nil
	b.mu.Unlock()

	for _, w := range waiters {
		close(w)
	}

	unsub := func() {
		b.mu.Lock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
	return ch, unsub
}

// ActiveUIClients 返回当前活跃的 Web UI SSE 客户端数量。
func (b *Broker) ActiveUIClients() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subscribers)
}

func (b *Broker) broadcastLocked(ev Event) {
	for ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
			// 慢客户端丢弃单条事件，避免阻塞审批状态机
		}
	}
}

// ensureUIOnline 在无活跃 UI 时尝试唤起桌面窗口并等待宽限期；若仍无 UI 则 fail-closed。
func (b *Broker) ensureUIOnline(ctx context.Context) error {
	b.mu.Lock()
	if len(b.subscribers) > 0 {
		b.mu.Unlock()
		return nil
	}
	onWake := b.onWakeUI
	grace := b.uiGracePeriod
	if onWake == nil || grace <= 0 {
		b.mu.Unlock()
		return ErrNoUIClient
	}
	waitCh := make(chan struct{})
	b.uiWaiters = append(b.uiWaiters, waitCh)
	b.mu.Unlock()

	// 异步触发窗口唤起，避免阻塞锁
	go onWake()

	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case <-waitCh:
		return nil
	case <-timer.C:
		if b.ActiveUIClients() > 0 {
			return nil
		}
		return ErrNoUIClient
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Submit 提交一条高危操作审批请求并注册单次执行回调。
func (b *Broker) Submit(ctx context.Context, req Request, execFn func(context.Context) (any, error)) (*Request, error) {
	if err := b.ensureUIOnline(ctx); err != nil {
		req.Status = StatusNoUIClient
		if err == ErrNoUIClient {
			return &req, ErrNoUIClient
		}
		return &req, err
	}

	if req.ApprovalID == "" {
		req.ApprovalID = newRandomHex("apr", 8)
	}
	req.uiConfirmNonce = newRandomHex("", 16)
	now := time.Now()
	req.Status = StatusPending
	req.CreatedAt = now.UnixMilli()
	req.ExpiresAt = now.Add(b.timeout).UnixMilli()

	e := &entry{
		req:    req,
		execFn: execFn,
		doneCh: make(chan struct{}),
	}

	e.timer = time.AfterFunc(b.timeout, func() {
		b.expire(req.ApprovalID)
	})

	b.mu.Lock()
	b.cleanupHistoryLocked(now)
	b.pending[req.ApprovalID] = e
	uiReq := req.ToUIRequest()
	b.broadcastLocked(Event{
		Type:    "approval-required",
		Request: &uiReq,
	})
	onPending := b.onPending
	b.mu.Unlock()

	if onPending != nil {
		onPending(req)
	}

	cp := req
	return &cp, nil
}

func (b *Broker) expire(approvalID string) {
	b.mu.Lock()
	e, ok := b.pending[approvalID]
	if !ok {
		b.mu.Unlock()
		return
	}
	delete(b.pending, approvalID)
	now := time.Now()
	e.req.Status = StatusTimeout
	e.req.ResolvedAt = now.UnixMilli()
	e.req.DecisionReason = fmt.Sprintf("approval timed out after %s", b.timeout)
	e.expireAt = now.Add(b.resultTTL)
	b.history[approvalID] = e
	close(e.doneCh)
	b.broadcastLocked(Event{
		Type:       "approval-resolved",
		ApprovalID: approvalID,
		Status:     e.req.Status,
		Reason:     e.req.DecisionReason,
	})
	onResolved := b.onResolved
	reqCopy := e.req
	b.mu.Unlock()

	if onResolved != nil {
		onResolved(reqCopy)
	}
}

// Resolve 由 Web UI 提交审批决定；当 checkNonce 为 true 时强制校验 128-bit nonce。
func (b *Broker) Resolve(approvalID string, approved bool, nonce string, reason string, checkNonce bool) (*Request, error) {
	b.mu.Lock()
	e, ok := b.pending[approvalID]
	if !ok {
		_, inHist := b.history[approvalID]
		b.mu.Unlock()
		if inHist {
			return nil, ErrAlreadyResolved
		}
		return nil, ErrNotFound
	}
	if checkNonce {
		if nonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(e.req.uiConfirmNonce)) != 1 {
			b.mu.Unlock()
			return nil, ErrInvalidNonce
		}
	}

	delete(b.pending, approvalID)
	if e.timer != nil {
		e.timer.Stop()
	}
	now := time.Now()
	if approved {
		e.req.Status = StatusApproved
	} else {
		e.req.Status = StatusDenied
	}
	e.req.ResolvedAt = now.UnixMilli()
	e.req.DecisionReason = reason
	e.expireAt = now.Add(b.resultTTL)
	b.history[approvalID] = e
	b.broadcastLocked(Event{
		Type:       "approval-resolved",
		ApprovalID: approvalID,
		Status:     e.req.Status,
		Reason:     reason,
	})
	onResolved := b.onResolved
	reqCopy := e.req
	b.mu.Unlock()

	// 在锁外执行受保护的原操作快照（sync.Once 保证至多执行一次），完成后再关闭 doneCh 唤醒等待者
	if approved && e.execFn != nil {
		e.execOnce.Do(func() {
			res, err := e.execFn(context.Background())
			er := &ExecutionResult{
				Executed: true,
				Result:   res,
				Err:      err,
			}
			if err != nil {
				er.ErrText = err.Error()
			}
			e.execResult = er
		})
	}
	close(e.doneCh)

	if onResolved != nil {
		onResolved(reqCopy)
	}
	return &reqCopy, nil
}

// Cancel 由调用方撤销尚未决议的待批请求。
func (b *Broker) Cancel(approvalID string, reason string) (*Request, error) {
	b.mu.Lock()
	e, ok := b.pending[approvalID]
	if !ok {
		_, inHist := b.history[approvalID]
		b.mu.Unlock()
		if inHist {
			return nil, ErrAlreadyResolved
		}
		return nil, ErrNotFound
	}
	delete(b.pending, approvalID)
	if e.timer != nil {
		e.timer.Stop()
	}
	now := time.Now()
	e.req.Status = StatusCanceled
	e.req.ResolvedAt = now.UnixMilli()
	if reason == "" {
		reason = "canceled by caller"
	}
	e.req.DecisionReason = reason
	e.expireAt = now.Add(b.resultTTL)
	b.history[approvalID] = e
	close(e.doneCh)
	b.broadcastLocked(Event{
		Type:       "approval-resolved",
		ApprovalID: approvalID,
		Status:     e.req.Status,
		Reason:     reason,
	})
	onResolved := b.onResolved
	reqCopy := e.req
	b.mu.Unlock()

	if onResolved != nil {
		onResolved(reqCopy)
	}
	return &reqCopy, nil
}

// Wait 阻塞等待审批单进入终态，或达到 waitTimeout / ctx 取消。
func (b *Broker) Wait(ctx context.Context, approvalID string, waitTimeout time.Duration) (*Request, *ExecutionResult, error) {
	b.mu.Lock()
	e, ok := b.pending[approvalID]
	if !ok {
		e, ok = b.history[approvalID]
		b.mu.Unlock()
		if !ok {
			return nil, nil, ErrNotFound
		}
		cp := e.req
		return &cp, e.execResult, nil
	}
	doneCh := e.doneCh
	b.mu.Unlock()

	if waitTimeout <= 0 {
		waitTimeout = b.timeout
	}
	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case <-doneCh:
		b.mu.Lock()
		cp := e.req
		res := e.execResult
		b.mu.Unlock()
		return &cp, res, nil
	case <-timer.C:
		b.mu.Lock()
		cp := e.req
		res := e.execResult
		b.mu.Unlock()
		return &cp, res, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// Get 查询单条审批单状态与执行结果缓存（不含 uiConfirmNonce）。
func (b *Broker) Get(approvalID string) (*Request, *ExecutionResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleanupHistoryLocked(time.Now())
	if e, ok := b.pending[approvalID]; ok {
		cp := e.req
		return &cp, e.execResult, true
	}
	if e, ok := b.history[approvalID]; ok {
		cp := e.req
		return &cp, e.execResult, true
	}
	return nil, nil, false
}

// List 返回待批与近期已决审批单列表（按 CreatedAt 倒序，不含 uiConfirmNonce）。
func (b *Broker) List(limit int) []Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleanupHistoryLocked(time.Now())

	out := make([]Request, 0, len(b.pending)+len(b.history))
	for _, e := range b.pending {
		out = append(out, e.req)
	}
	for _, e := range b.history {
		out = append(out, e.req)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt > out[j].CreatedAt
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// PendingUI 返回当前所有待批请求（含 uiConfirmNonce，专供 Web UI 使用）。
func (b *Broker) PendingUI() []UIRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]UIRequest, 0, len(b.pending))
	for _, e := range b.pending {
		out = append(out, e.req.ToUIRequest())
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt < out[j].CreatedAt // FIFO
	})
	return out
}

func (b *Broker) cleanupHistoryLocked(now time.Time) {
	for id, e := range b.history {
		if !e.expireAt.IsZero() && now.After(e.expireAt) {
			delete(b.history, id)
		}
	}
}

func newRandomHex(prefix string, numBytes int) string {
	buf := make([]byte, numBytes)
	_, _ = rand.Read(buf)
	h := hex.EncodeToString(buf)
	if prefix == "" {
		return h
	}
	return prefix + "_" + h
}
