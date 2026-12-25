package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBroker_NoUIClientFailClosed(t *testing.T) {
	b := NewBroker(BrokerOptions{
		Timeout:       2 * time.Second,
		UIGracePeriod: 20 * time.Millisecond,
	})
	req, err := b.Submit(context.Background(), Request{
		Source:   "mcp",
		ToolName: "provider_delete",
		Risk:     RiskHigh,
	}, nil)
	if !errors.Is(err, ErrNoUIClient) {
		t.Fatalf("expected ErrNoUIClient, got %v", err)
	}
	if req.Status != StatusNoUIClient {
		t.Fatalf("expected status %s, got %s", StatusNoUIClient, req.Status)
	}
}

func TestBroker_WakeUISuccessDuringGrace(t *testing.T) {
	woke := atomic.Bool{}
	var b *Broker
	b = NewBroker(BrokerOptions{
		Timeout:       2 * time.Second,
		UIGracePeriod: 500 * time.Millisecond,
	})
	b.SetWakeUI(func() {
		woke.Store(true)
		time.Sleep(20 * time.Millisecond)
		_, unsub := b.Subscribe()
		// 保持连接直到测试结束
		t.Cleanup(unsub)
	})

	req, err := b.Submit(context.Background(), Request{
		Source:   "rest",
		ToolName: "engine_delete",
		Risk:     RiskHigh,
	}, nil)
	if err != nil {
		t.Fatalf("expected nil err after wake, got %v", err)
	}
	if !woke.Load() {
		t.Fatal("expected OnWakeUI to be called")
	}
	if req.Status != StatusPending {
		t.Fatalf("expected pending status, got %s", req.Status)
	}
}

func TestBroker_EnsureUIOnlineNoWaiterLeak(t *testing.T) {
	b := NewBroker(BrokerOptions{
		Timeout:       time.Second,
		UIGracePeriod: 15 * time.Millisecond,
		OnWakeUI:      func() {},
	})
	for i := 0; i < 5; i++ {
		_, err := b.Submit(context.Background(), Request{Source: "mcp", ToolName: "engine_delete", Risk: RiskHigh}, nil)
		if !errors.Is(err, ErrNoUIClient) {
			t.Fatalf("expected ErrNoUIClient, got %v", err)
		}
	}
	b.mu.Lock()
	remaining := len(b.uiWaiters)
	b.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected uiWaiters to be cleaned up, got %d leaked waiters", remaining)
	}
}

func TestBroker_NonceAndConcurrentResolve(t *testing.T) {
	b := NewBroker(BrokerOptions{Timeout: 5 * time.Second})
	ch, unsub := b.Subscribe()
	defer unsub()

	var execCount atomic.Int32
	req, err := b.Submit(context.Background(), Request{
		Source:   "mcp",
		ToolName: "engine_upsert",
		Risk:     RiskCritical,
	}, func(ctx context.Context) (any, error) {
		execCount.Add(1)
		return map[string]any{"done": true}, nil
	})
	if err != nil {
		t.Fatalf("submit failed: %v", err)
	}

	// 验证对外 Request JSON 绝不含 uiConfirmNonce
	raw, _ := json.Marshal(req)
	if strings.Contains(string(raw), "uiConfirmNonce") {
		t.Fatalf("Request JSON must not contain uiConfirmNonce: %s", string(raw))
	}

	// 从 SSE 事件获取 nonce
	var nonce string
	select {
	case ev := <-ch:
		if ev.Type != "approval-required" || ev.Request == nil {
			t.Fatalf("unexpected event: %+v", ev)
		}
		nonce = ev.Request.UIConfirmNonce
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for SSE event")
	}
	if nonce == "" {
		t.Fatal("expected non-empty uiConfirmNonce in UIRequest")
	}

	// 空 nonce 与错误 nonce 必须被拒绝
	if _, err := b.Resolve(req.ApprovalID, true, "", "", true); !errors.Is(err, ErrInvalidNonce) {
		t.Fatalf("expected ErrInvalidNonce for empty nonce, got %v", err)
	}
	if _, err := b.Resolve(req.ApprovalID, true, "wrong-nonce", "", true); !errors.Is(err, ErrInvalidNonce) {
		t.Fatalf("expected ErrInvalidNonce for wrong nonce, got %v", err)
	}

	// 并发 10 个协程同时 resolve，仅首个生效，ExecuteFn 仅执行 1 次
	var wg sync.WaitGroup
	var okCount atomic.Int32
	var alreadyCount atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := b.Resolve(req.ApprovalID, true, nonce, "ok", true)
			if err == nil {
				okCount.Add(1)
			} else if errors.Is(err, ErrAlreadyResolved) {
				alreadyCount.Add(1)
			}
		}()
	}
	wg.Wait()

	if okCount.Load() != 1 || alreadyCount.Load() != 9 {
		t.Fatalf("expected 1 ok and 9 already resolved, got ok=%d already=%d", okCount.Load(), alreadyCount.Load())
	}

	waitedReq, waitedRes, err := b.Wait(context.Background(), req.ApprovalID, 2*time.Second)
	if err != nil {
		t.Fatalf("Wait failed: %v", err)
	}
	if waitedReq.Status != StatusApproved || waitedRes == nil || !waitedRes.Executed {
		t.Fatalf("unexpected Wait result: req=%+v res=%+v", waitedReq, waitedRes)
	}
	if execCount.Load() != 1 {
		t.Fatalf("expected ExecuteFn to run exactly once, ran %d times", execCount.Load())
	}

	gotReq, gotRes, ok := b.Get(req.ApprovalID)
	if !ok || gotReq.Status != StatusApproved || gotRes == nil || !gotRes.Executed {
		t.Fatalf("unexpected Get result: ok=%v req=%+v res=%+v", ok, gotReq, gotRes)
	}
}

// TestBroker_SlowExecConcurrentGetWaitResolveRace 验证 P0-3：
// Resolve 立即返回而不被慢速 execFn 阻塞；执行期间并发调用 Get/Wait/Resolve
// 在 -race 下零竞态，且所有 Wait 都必须拿到非 nil 的完整执行结果。
func TestBroker_SlowExecConcurrentGetWaitResolveRace(t *testing.T) {
	b := NewBroker(BrokerOptions{Timeout: 5 * time.Second})
	ch, unsub := b.Subscribe()
	defer unsub()

	var execCount atomic.Int32
	req, err := b.Submit(context.Background(), Request{
		Source:   "rest",
		ToolName: "engine_start",
		Risk:     RiskHigh,
	}, func(ctx context.Context) (any, error) {
		execCount.Add(1)
		time.Sleep(60 * time.Millisecond)
		return map[string]any{"engineId": "llama", "state": "ready"}, nil
	})
	if err != nil {
		t.Fatalf("submit failed: %v", err)
	}

	var nonce string
	select {
	case ev := <-ch:
		nonce = ev.Request.UIConfirmNonce
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for event")
	}

	start := time.Now()
	resolvedReq, err := b.Resolve(req.ApprovalID, true, nonce, "approved", true)
	resolveElapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if resolvedReq.Status != StatusApproved {
		t.Fatalf("expected approved status, got %s", resolvedReq.Status)
	}
	// Resolve 必须异步执行 execFn，不能阻塞满 60ms
	if resolveElapsed >= 50*time.Millisecond {
		t.Fatalf("expected Resolve to return promptly without waiting for slow execFn, took %v", resolveElapsed)
	}

	// 立即并发调用 Get、Wait、二次 Resolve
	var wg sync.WaitGroup
	waitErrCh := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, res, err := b.Wait(context.Background(), req.ApprovalID, 2*time.Second)
			if err != nil {
				waitErrCh <- err
				return
			}
			if r == nil || r.Status != StatusApproved {
				waitErrCh <- errors.New("unexpected status from Wait")
				return
			}
			if res == nil || !res.Executed || res.Result == nil {
				waitErrCh <- errors.New("Wait returned before slow execFn finished (nil or unexecuted result)")
				return
			}
		}()
	}
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				gotReq, gotRes, ok := b.Get(req.ApprovalID)
				if !ok || gotReq == nil || gotReq.Status != StatusApproved || gotRes == nil {
					waitErrCh <- errors.New("unexpected Get state during slow execution")
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Resolve(req.ApprovalID, true, nonce, "dup", true); !errors.Is(err, ErrAlreadyResolved) {
				waitErrCh <- errors.New("expected ErrAlreadyResolved on duplicate Resolve")
			}
		}()
	}
	wg.Wait()
	close(waitErrCh)
	for e := range waitErrCh {
		t.Fatal(e)
	}
	if execCount.Load() != 1 {
		t.Fatalf("expected execFn once, got %d", execCount.Load())
	}
}

func TestBroker_UISessionAndWindowToken(t *testing.T) {
	b := NewBroker(BrokerOptions{Timeout: time.Second})
	if len(b.WindowToken()) != 64 {
		t.Fatalf("expected 64-char hex window token, got len=%d", len(b.WindowToken()))
	}
	if !b.ValidateWindowToken(b.WindowToken()) {
		t.Fatal("expected valid window token")
	}
	if b.ValidateWindowToken("") || b.ValidateWindowToken("wrong") {
		t.Fatal("expected invalid window token to be rejected")
	}

	sid, err := b.IssueUISession()
	if err != nil || len(sid) != 64 {
		t.Fatalf("IssueUISession failed: sid=%q err=%v", sid, err)
	}
	if !b.ValidateUISession(sid) {
		t.Fatal("expected issued UI session to be valid")
	}
	if b.ValidateUISession("") || b.ValidateUISession("forged") {
		t.Fatal("expected forged UI session to be rejected")
	}
}

func TestBroker_TimeoutAndCancel(t *testing.T) {
	b := NewBroker(BrokerOptions{Timeout: 40 * time.Millisecond})
	_, unsub := b.Subscribe()
	defer unsub()

	req1, err := b.Submit(context.Background(), Request{Source: "rest", ToolName: "key_delete", Risk: RiskHigh}, nil)
	if err != nil {
		t.Fatalf("submit1 failed: %v", err)
	}
	got1, _, err := b.Wait(context.Background(), req1.ApprovalID, time.Second)
	if err != nil {
		t.Fatalf("wait1 failed: %v", err)
	}
	if got1.Status != StatusTimeout {
		t.Fatalf("expected timeout status, got %s", got1.Status)
	}

	req2, err := b.Submit(context.Background(), Request{Source: "mcp", ToolName: "key_delete", Risk: RiskHigh}, nil)
	if err != nil {
		t.Fatalf("submit2 failed: %v", err)
	}
	canceled, err := b.Cancel(req2.ApprovalID, "caller aborted")
	if err != nil {
		t.Fatalf("cancel failed: %v", err)
	}
	if canceled.Status != StatusCanceled {
		t.Fatalf("expected canceled status, got %s", canceled.Status)
	}
}

func TestBypassApprovalContext(t *testing.T) {
	ctx := context.Background()
	if ShouldBypassApproval(ctx) {
		t.Fatal("expected false for plain context")
	}
	ctx2 := WithBypassApproval(ctx)
	if !ShouldBypassApproval(ctx2) {
		t.Fatal("expected true for bypassed context")
	}
}
