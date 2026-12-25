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
		OnWakeUI: func() {
			woke.Store(true)
			time.Sleep(20 * time.Millisecond)
			_, unsub := b.Subscribe()
			// 保持连接直到测试结束
			t.Cleanup(unsub)
		},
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
	if execCount.Load() != 1 {
		t.Fatalf("expected ExecuteFn to run exactly once, ran %d times", execCount.Load())
	}

	gotReq, gotRes, ok := b.Get(req.ApprovalID)
	if !ok || gotReq.Status != StatusApproved || gotRes == nil || !gotRes.Executed {
		t.Fatalf("unexpected Get result: ok=%v req=%+v res=%+v", ok, gotReq, gotRes)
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
