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

const maxUISessions = 256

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

// Broker 协调高危操作审批、活跃 UI 感知、防自批 nonce/UI 会话/窗口令牌校验与单次执行结果缓存。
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

	// WebView2 原生窗口进程内 256-bit 隔离令牌（绝不通过 HTTP 响应下发）。
	windowToken string

	// 主控制台首页下发的内存有效 UI session 集合（FIFO 淘汰防泄露）。
	uiSessions     map[string]struct{}
	uiSessionOrder []string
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
	winTok, err := newRandomHex("", 32)
	if err != nil {
		// 遵循 AGENTS.md 约定：crypto/rand 失败属不可恢复安全契约违背
		panic("approval: crypto/rand failed: " + err.Error())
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
		windowToken:   winTok,
		uiSessions:    make(map[string]struct{}),
	}
}

// SetWakeUI 线程安全地注册或替换无活跃 UI 时的窗口唤起回调。
func (b *Broker) SetWakeUI(fn func()) {
	b.mu.Lock()
	b.onWakeUI = fn
	b.mu.Unlock()
}

// WindowToken 返回进程内 256-bit 原生窗口隔离令牌（专供 WebView2 原生脚本注入）。
func (b *Broker) WindowToken() string {
	return b.windowToken
}

// ValidateWindowToken 使用常量时间比对校验原生窗口令牌。
func (b *Broker) ValidateWindowToken(tok string) bool {
	if tok == "" || b.windowToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(b.windowToken)) == 1
}

// IssueUISession 签发一个新的 256-bit Web UI 会话令牌并登记到内存集合。
func (b *Broker) IssueUISession() (string, error) {
	sid, err := newRandomHex("", 32)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.uiSessions == nil {
		b.uiSessions = make(map[string]struct{})
	}
	b.uiSessions[sid] = struct{}{}
	b.uiSessionOrder = append(b.uiSessionOrder, sid)
	for len(b.uiSessionOrder) > maxUISessions {
		oldest := b.uiSessionOrder[0]
		b.uiSessionOrder = b.uiSessionOrder[1:]
		delete(b.uiSessions, oldest)
	}
	return sid, nil
}

// ValidateUISession 校验传入的 Web UI 会话 Cookie 值是否有效。
func (b *Broker) ValidateUISession(sid string) bool {
	if sid == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.uiSessions) == 0 {
		return false
	}
	matched := false
	for k := range b.uiSessions {
		if subtle.ConstantTimeCompare([]byte(sid), []byte(k)) == 1 {
			matched = true
		}
	}
	return matched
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

func (b *Broker) removeUIWaiter(waitCh chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, w := range b.uiWaiters {
		if w == waitCh {
			b.uiWaiters = append(b.uiWaiters[:i], b.uiWaiters[i+1:]...)
			return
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
		b.removeUIWaiter(waitCh)
		if b.ActiveUIClients() > 0 {
			return nil
		}
		return ErrNoUIClient
	case <-ctx.Done():
		b.removeUIWaiter(waitCh)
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
		id, err := newRandomHex("apr", 8)
		if err != nil {
			return nil, err
		}
		req.ApprovalID = id
	}
	nonce, err := newRandomHex("", 16)
	if err != nil {
		return nil, err
	}
	req.uiConfirmNonce = nonce
	now := time.Now()
	req.Status = StatusPending
	req.CreatedAt = now.UnixMilli()
	req.ExpiresAt = now.Add(b.timeout).UnixMilli()

	e := &entry{
		req:    req,
		execFn: execFn,
		doneCh: make(chan struct{}),
	}

	b.mu.Lock()
	b.cleanupHistoryLocked(now)
	b.pending[req.ApprovalID] = e
	// 在写入 b.pending 后再启动超时计时器，避免极短超时下 timer 先于入队触发而漏过期
	e.timer = time.AfterFunc(b.timeout, func() {
		b.expire(req.ApprovalID)
	})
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
// 批准且存在 execFn 时，释放锁后在受控 goroutine 中异步执行原操作快照，完成后持锁写入
// execResult 并关闭 doneCh，从而使 POST /api/approvals/{id}/resolve 立即返回而不阻塞弹窗。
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
	runAsync := approved && e.execFn != nil
	if !runAsync {
		close(e.doneCh)
	}
	b.mu.Unlock()

	if runAsync {
		go func() {
			defer close(e.doneCh)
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
				b.mu.Lock()
				e.execResult = er
				b.mu.Unlock()
			})
		}()
	}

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

// Wait 阻塞等待审批单进入终态且受保护操作执行完成，或达到 waitTimeout / ctx 取消。
// 无论记录在 pending 还是已迁入 history，只要 doneCh 尚未关闭都会严格等待，避免提前返回空结果。
func (b *Broker) Wait(ctx context.Context, approvalID string, waitTimeout time.Duration) (*Request, *ExecutionResult, error) {
	b.mu.Lock()
	e, ok := b.pending[approvalID]
	if !ok {
		e, ok = b.history[approvalID]
	}
	if !ok {
		b.mu.Unlock()
		return nil, nil, ErrNotFound
	}
	doneCh := e.doneCh
	b.mu.Unlock()

	// 快路径：若 doneCh 已关闭，直接持锁读取最终结果
	select {
	case <-doneCh:
		return b.snapshotEntry(e)
	default:
	}

	if waitTimeout <= 0 {
		waitTimeout = b.timeout
	}
	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case <-doneCh:
		return b.snapshotEntry(e)
	case <-timer.C:
		return b.snapshotEntry(e)
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (b *Broker) snapshotEntry(e *entry) (*Request, *ExecutionResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp, res := snapshotEntryLocked(e)
	return cp, res, nil
}

func snapshotEntryLocked(e *entry) (*Request, *ExecutionResult) {
	cp := e.req
	if e.execResult != nil {
		resCopy := *e.execResult
		return &cp, &resCopy
	}
	// 已批准且存在执行回调但尚未执行完成：明确返回 Executed=false 的执行中状态
	if e.req.Status == StatusApproved && e.execFn != nil {
		return &cp, &ExecutionResult{Executed: false}
	}
	return &cp, nil
}

// Get 持锁安全查询单条审批单状态与执行结果副本（不含 uiConfirmNonce）。
func (b *Broker) Get(approvalID string) (*Request, *ExecutionResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleanupHistoryLocked(time.Now())
	if e, ok := b.pending[approvalID]; ok {
		cp, res := snapshotEntryLocked(e)
		return cp, res, true
	}
	if e, ok := b.history[approvalID]; ok {
		cp, res := snapshotEntryLocked(e)
		return cp, res, true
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

func newRandomHex(prefix string, numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("approval: crypto/rand failed: %w", err)
	}
	h := hex.EncodeToString(buf)
	if prefix == "" {
		return h, nil
	}
	return prefix + "_" + h, nil
}
