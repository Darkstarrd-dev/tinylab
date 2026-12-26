// Package uibridge 提供并发安全的 Web UI 控制桥接协调器：
// 维护活跃浏览器/WebView2 客户端注册表、优先级单播派发、窗口唤醒宽限期等待、
// 命令 Ack 回执配对及断线清理，供 Harness UI 工具与内部模块（如桌面宠物对话弹窗）共用。
package uibridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

// 客户端类型常量（优先级：webview > browser）。
const (
	ClientKindWebView  = "webview"
	ClientKindBrowser  = "browser"
	DefaultWakeGrace   = 12 * time.Second
	DefaultAckTimeout  = 5 * time.Second
	clientQueueBufSize = 16
)

// 哨兵错误。
var (
	ErrNoClient          = errors.New("no active UI client connected")
	ErrCommandTimeout    = errors.New("timed out waiting for UI command acknowledgement")
	ErrForbiddenTarget   = errors.New("forbidden UI target")
	ErrTargetUnavailable = errors.New("UI target is unavailable")
	ErrInvalidClient     = errors.New("unknown or disconnected UI client")
)

// UIState 描述单个前端客户端当前的受控页面/弹窗快照（绝不含表单内容、审批详情或凭据）。
type UIState struct {
	Page          string   `json:"page"`
	SubPage       string   `json:"subPage,omitempty"`
	OpenModals    []string `json:"openModals"`
	HasPlayground bool     `json:"hasPlayground"`
}

// ClientInfo 是活跃客户端的公开元信息。
type ClientInfo struct {
	ClientID     string  `json:"clientId"`
	Kind         string  `json:"kind"`
	ConnectedAt  int64   `json:"connectedAt"`
	LastActiveAt int64   `json:"lastActiveAt"`
	State        UIState `json:"state"`
}

// Command 是下发给前端 UI 执行器的单播控制指令。
type Command struct {
	ID           string         `json:"id"`
	Type         string         `json:"type"`             // "navigate" | "modal" | 内部扩展类型
	Action       string         `json:"action,omitempty"` // 例如 "open" | "close"
	Target       string         `json:"target,omitempty"` // 页面 ID 或弹窗 ID
	Params       map[string]any `json:"params,omitempty"`
	WakeIfClosed bool           `json:"wakeIfClosed,omitempty"`
}

// Ack 是前端执行完指令后回传的结果回执。
type Ack struct {
	CommandID string         `json:"commandId"`
	ClientID  string         `json:"clientId"`
	OK        bool           `json:"ok"`
	ErrorCode string         `json:"errorCode,omitempty"`
	Error     string         `json:"error,omitempty"`
	State     *UIState       `json:"state,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Snapshot 是对外暴露的桥接状态快照。
type Snapshot struct {
	ActiveClients int          `json:"activeClients"`
	Primary       *ClientInfo  `json:"primary,omitempty"`
	Clients       []ClientInfo `json:"clients"`
}

// Option 配置 Bridge 可选参数。
type Option func(*Bridge)

// WithWakeGracePeriod 设置无客户端时的窗口唤醒等待宽限期。
func WithWakeGracePeriod(d time.Duration) Option {
	return func(b *Bridge) {
		if d > 0 {
			b.wakeGracePeriod = d
		}
	}
}

// WithAckTimeout 设置等待前端回传 Ack 的超时时间。
func WithAckTimeout(d time.Duration) Option {
	return func(b *Bridge) {
		if d > 0 {
			b.ackTimeout = d
		}
	}
}

type clientEntry struct {
	info ClientInfo
	ch   chan Command
	done chan struct{}
	once sync.Once
}

func (c *clientEntry) close() {
	c.once.Do(func() {
		close(c.done)
		close(c.ch)
	})
}

type pendingAck struct {
	clientID string
	ch       chan Ack
}

// Bridge 管理所有活跃 UI SSE 客户端及指令派发回路。
type Bridge struct {
	mu              sync.RWMutex
	clients         map[string]*clientEntry
	pending         map[string]*pendingAck
	wakeWaiters     []chan struct{}
	wakeUI          func()
	wakeGracePeriod time.Duration
	ackTimeout      time.Duration
}

// NewBridge 创建并发安全的 Bridge 实例。
func NewBridge(opts ...Option) *Bridge {
	b := &Bridge{
		clients:         make(map[string]*clientEntry),
		pending:         make(map[string]*pendingAck),
		wakeGracePeriod: DefaultWakeGrace,
		ackTimeout:      DefaultAckTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	return b
}

// SetWakeUI 注册桌面端窗口唤醒回调（例如唤起 WebView2 控制台）。
func (b *Bridge) SetWakeUI(fn func()) {
	b.mu.Lock()
	b.wakeUI = fn
	b.mu.Unlock()
}

// SetWakeGracePeriod 热更新唤醒等待宽限期（供测试或配置使用）。
func (b *Bridge) SetWakeGracePeriod(d time.Duration) {
	if d <= 0 {
		return
	}
	b.mu.Lock()
	b.wakeGracePeriod = d
	b.mu.Unlock()
}

// SetAckTimeout 热更新 Ack 超时时长（供测试或配置使用）。
func (b *Bridge) SetAckTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	b.mu.Lock()
	b.ackTimeout = d
	b.mu.Unlock()
}

// normalizeClientKind 归一化客户端类型，仅允许 webview / browser。
func normalizeClientKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case ClientKindWebView:
		return ClientKindWebView
	default:
		return ClientKindBrowser
	}
}

func cloneUIState(st UIState) UIState {
	cp := UIState{
		Page:          st.Page,
		SubPage:       st.SubPage,
		HasPlayground: st.HasPlayground,
	}
	if len(st.OpenModals) > 0 {
		cp.OpenModals = append([]string(nil), st.OpenModals...)
	} else {
		cp.OpenModals = []string{}
	}
	return cp
}

func cloneClientInfo(ci ClientInfo) ClientInfo {
	ci.State = cloneUIState(ci.State)
	return ci
}

func randomHexID(prefix string) string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// 退回时间戳拼接（不应发生）
		return prefix + "_" + hex.EncodeToString([]byte(time.Now().Format(time.RFC3339Nano)))
	}
	return prefix + "_" + hex.EncodeToString(raw[:])
}

// Subscribe 注册一个新的活跃 UI 客户端并返回分配的 clientId、命令通道及幂等退订函数。
func (b *Bridge) Subscribe(info ClientInfo) (string, <-chan Command, func()) {
	now := time.Now().UnixMilli()
	id := strings.TrimSpace(info.ClientID)
	if id == "" {
		id = randomHexID("uicl")
	}
	entry := &clientEntry{
		info: ClientInfo{
			ClientID:     id,
			Kind:         normalizeClientKind(info.Kind),
			ConnectedAt:  now,
			LastActiveAt: now,
			State:        cloneUIState(info.State),
		},
		ch:   make(chan Command, clientQueueBufSize),
		done: make(chan struct{}),
	}

	b.mu.Lock()
	// 若同 ID 旧连接尚未退订，先安全下线并清理其等待中的 pending ack。
	if old, exists := b.clients[id]; exists {
		delete(b.clients, id)
		old.close()
		b.abortClientPendingLocked(id)
	}
	b.clients[id] = entry
	waiters := b.wakeWaiters
	b.wakeWaiters = nil
	b.mu.Unlock()

	for _, w := range waiters {
		close(w)
	}

	var unsubOnce sync.Once
	unsub := func() {
		unsubOnce.Do(func() {
			b.mu.Lock()
			if cur, ok := b.clients[id]; ok && cur == entry {
				delete(b.clients, id)
				entry.close()
				b.abortClientPendingLocked(id)
			}
			b.mu.Unlock()
		})
	}
	return id, entry.ch, unsub
}

// abortClientPendingLocked 仅在持有 b.mu 写锁时调用，移除并关闭指定客户端挂起的 pending ack。
func (b *Bridge) abortClientPendingLocked(clientID string) {
	for cmdID, pa := range b.pending {
		if pa.clientID == clientID {
			delete(b.pending, cmdID)
			close(pa.ch)
		}
	}
}

// HasClient 校验 clientID 是否属于当前活跃连接。
func (b *Bridge) HasClient(clientID string) bool {
	if strings.TrimSpace(clientID) == "" {
		return false
	}
	b.mu.RLock()
	_, ok := b.clients[clientID]
	b.mu.RUnlock()
	return ok
}

// ActiveClients 返回当前活跃客户端总数。
func (b *Bridge) ActiveClients() int {
	b.mu.RLock()
	n := len(b.clients)
	b.mu.RUnlock()
	return n
}

// UpdateState 更新指定活跃客户端的 UI 状态快照并刷新 LastActiveAt。
func (b *Bridge) UpdateState(clientID string, state UIState) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.clients[clientID]
	if !ok {
		return false
	}
	entry.info.State = cloneUIState(state)
	entry.info.LastActiveAt = time.Now().UnixMilli()
	return true
}

// Snapshot 返回活跃客户端列表与按优先级选出的主控客户端（webview > browser，同级最新 LastActiveAt）。
func (b *Bridge) Snapshot() Snapshot {
	b.mu.RLock()
	list := make([]ClientInfo, 0, len(b.clients))
	for _, entry := range b.clients {
		list = append(list, cloneClientInfo(entry.info))
	}
	b.mu.RUnlock()

	sortClientsByPriority(list)
	snap := Snapshot{
		ActiveClients: len(list),
		Clients:       list,
	}
	if len(list) > 0 {
		primary := cloneClientInfo(list[0])
		snap.Primary = &primary
	}
	return snap
}

func sortClientsByPriority(list []ClientInfo) {
	sort.Slice(list, func(i, j int) bool {
		pi := clientPriority(list[i].Kind)
		pj := clientPriority(list[j].Kind)
		if pi != pj {
			return pi > pj
		}
		if list[i].LastActiveAt != list[j].LastActiveAt {
			return list[i].LastActiveAt > list[j].LastActiveAt
		}
		return list[i].ConnectedAt > list[j].ConnectedAt
	})
}

func clientPriority(kind string) int {
	if kind == ClientKindWebView {
		return 2
	}
	return 1
}

// selectPrimaryLocked 在持有读锁或写锁时选出优先级最高的单个活跃客户端。
func (b *Bridge) selectPrimaryLocked() *clientEntry {
	var best *clientEntry
	for _, entry := range b.clients {
		if best == nil {
			best = entry
			continue
		}
		ep := clientPriority(entry.info.Kind)
		bp := clientPriority(best.info.Kind)
		if ep > bp {
			best = entry
			continue
		}
		if ep == bp {
			if entry.info.LastActiveAt > best.info.LastActiveAt {
				best = entry
			} else if entry.info.LastActiveAt == best.info.LastActiveAt && entry.info.ConnectedAt > best.info.ConnectedAt {
				best = entry
			}
		}
	}
	return best
}

// AckCommand 处理前端回传的指令回执。严格校验 clientID 活跃且与指令目标客户端一致。
func (b *Bridge) AckCommand(clientID string, ack Ack) error {
	b.mu.Lock()
	entry, ok := b.clients[clientID]
	if !ok {
		b.mu.Unlock()
		return ErrInvalidClient
	}
	entry.info.LastActiveAt = time.Now().UnixMilli()
	if ack.State != nil {
		entry.info.State = cloneUIState(*ack.State)
	}
	pa, exists := b.pending[ack.CommandID]
	if !exists {
		b.mu.Unlock()
		return nil
	}
	if pa.clientID != clientID {
		b.mu.Unlock()
		return ErrInvalidClient
	}
	delete(b.pending, ack.CommandID)
	ack.ClientID = clientID
	ch := pa.ch
	b.mu.Unlock()

	select {
	case ch <- ack:
	default:
	}
	return nil
}

// Dispatch 向主控客户端单播一条控制指令并等待 Ack。
// 若无活跃客户端且 cmd.WakeIfClosed=true 且注册了 WakeUI，则在宽限期内唤醒并等待首个客户端接入。
func (b *Bridge) Dispatch(ctx context.Context, cmd Command) (Ack, error) {
	if strings.TrimSpace(cmd.ID) == "" {
		cmd.ID = randomHexID("uicmd")
	}

	b.mu.Lock()
	target := b.selectPrimaryLocked()
	wakeFn := b.wakeUI
	wakeGrace := b.wakeGracePeriod
	ackTimeout := b.ackTimeout

	if target == nil {
		if !cmd.WakeIfClosed || wakeFn == nil {
			b.mu.Unlock()
			return Ack{}, ErrNoClient
		}
		waitCh := make(chan struct{})
		b.wakeWaiters = append(b.wakeWaiters, waitCh)
		b.mu.Unlock()

		// 锁外调用唤醒回调，避免桌面端回调同步重入死锁。
		wakeFn()

		timer := time.NewTimer(wakeGrace)
		defer timer.Stop()
		select {
		case <-waitCh:
		case <-ctx.Done():
			b.removeWakeWaiter(waitCh)
			return Ack{}, ctx.Err()
		case <-timer.C:
			b.removeWakeWaiter(waitCh)
			return Ack{}, ErrNoClient
		}

		b.mu.Lock()
		target = b.selectPrimaryLocked()
		if target == nil {
			b.mu.Unlock()
			return Ack{}, ErrNoClient
		}
	}

	ackCh := make(chan Ack, 1)
	b.pending[cmd.ID] = &pendingAck{
		clientID: target.info.ClientID,
		ch:       ackCh,
	}
	targetID := target.info.ClientID
	// 防止并发 unsub 关闭 ch 时 send panic：在持有写锁下非阻塞投递。
	select {
	case target.ch <- cmd:
	default:
		delete(b.pending, cmd.ID)
		b.mu.Unlock()
		return Ack{}, ErrCommandTimeout
	}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		if cur, ok := b.pending[cmd.ID]; ok && cur.ch == ackCh {
			delete(b.pending, cmd.ID)
		}
		b.mu.Unlock()
	}()

	ackTimer := time.NewTimer(ackTimeout)
	defer ackTimer.Stop()

	select {
	case ack, open := <-ackCh:
		if !open {
			return Ack{}, ErrNoClient
		}
		if ack.ClientID == "" {
			ack.ClientID = targetID
		}
		return ack, nil
	case <-ctx.Done():
		return Ack{}, ctx.Err()
	case <-ackTimer.C:
		return Ack{}, ErrCommandTimeout
	}
}

func (b *Bridge) removeWakeWaiter(target chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, ch := range b.wakeWaiters {
		if ch == target {
			b.wakeWaiters = append(b.wakeWaiters[:i], b.wakeWaiters[i+1:]...)
			return
		}
	}
}
