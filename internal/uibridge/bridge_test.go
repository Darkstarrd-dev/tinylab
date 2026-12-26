package uibridge

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBridge_PriorityUnicast_WebViewOverBrowser(t *testing.T) {
	b := NewBridge(WithAckTimeout(2 * time.Second))

	browserID, browserCh, browserUnsub := b.Subscribe(ClientInfo{Kind: ClientKindBrowser})
	defer browserUnsub()
	time.Sleep(15 * time.Millisecond)
	webviewID, webviewCh, webviewUnsub := b.Subscribe(ClientInfo{Kind: ClientKindWebView})
	defer webviewUnsub()

	// 即便 browser 之后再次更新 LastActiveAt，webview 仍然优先作为主控端。
	time.Sleep(15 * time.Millisecond)
	b.UpdateState(browserID, UIState{Page: "combos"})

	snap := b.Snapshot()
	if snap.ActiveClients != 2 || snap.Primary == nil || snap.Primary.ClientID != webviewID {
		t.Fatalf("expected webview %s as primary, got %+v", webviewID, snap.Primary)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case cmd := <-webviewCh:
			if err := b.AckCommand(webviewID, Ack{
				CommandID: cmd.ID,
				OK:        true,
				State:     &UIState{Page: "endpoint"},
			}); err != nil {
				t.Errorf("AckCommand failed: %v", err)
			}
		case <-ctx.Done():
			t.Errorf("webview did not receive command")
		}
	}()

	ack, err := b.Dispatch(ctx, Command{Type: "navigate", Target: "endpoint"})
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if !ack.OK || ack.ClientID != webviewID {
		t.Fatalf("unexpected ack: %+v", ack)
	}
	select {
	case cmd := <-browserCh:
		t.Fatalf("browser should not receive unicast command when webview is active, got %+v", cmd)
	default:
	}
	wg.Wait()
}

func TestBridge_WakeGrace_SuccessAndTimeout(t *testing.T) {
	// 成功路径：无活跃客户端时触发 WakeUI，宽限期内连入后自动派发。
	b := NewBridge(WithWakeGracePeriod(500*time.Millisecond), WithAckTimeout(time.Second))
	var woke atomic.Int32
	var unsub func()
	b.SetWakeUI(func() {
		woke.Add(1)
		go func() {
			time.Sleep(40 * time.Millisecond)
			cid, ch, u := b.Subscribe(ClientInfo{Kind: ClientKindWebView})
			unsub = u
			cmd := <-ch
			_ = b.AckCommand(cid, Ack{CommandID: cmd.ID, OK: true, State: &UIState{Page: cmd.Target}})
		}()
	})

	ack, err := b.Dispatch(context.Background(), Command{
		Type:         "navigate",
		Target:       "monitor",
		WakeIfClosed: true,
	})
	if unsub != nil {
		defer unsub()
	}
	if err != nil || !ack.OK || woke.Load() != 1 {
		t.Fatalf("expected wake+dispatch success, got ack=%+v err=%v woke=%d", ack, err, woke.Load())
	}

	// 超时路径：WakeUI 未拉起任何客户端时返回 ErrNoClient。
	b2 := NewBridge(WithWakeGracePeriod(60*time.Millisecond), WithAckTimeout(100*time.Millisecond))
	b2.SetWakeUI(func() {})
	_, err = b2.Dispatch(context.Background(), Command{
		Type:         "navigate",
		Target:       "monitor",
		WakeIfClosed: true,
	})
	if !errors.Is(err, ErrNoClient) {
		t.Fatalf("expected ErrNoClient on wake timeout, got %v", err)
	}

	// WakeIfClosed=false 时不调用 WakeUI，直接返回 ErrNoClient。
	b3 := NewBridge(WithWakeGracePeriod(200 * time.Millisecond))
	var called atomic.Bool
	b3.SetWakeUI(func() { called.Store(true) })
	_, err = b3.Dispatch(context.Background(), Command{Type: "navigate", Target: "monitor", WakeIfClosed: false})
	if !errors.Is(err, ErrNoClient) || called.Load() {
		t.Fatalf("expected immediate ErrNoClient without wake, got err=%v called=%v", err, called.Load())
	}
}

func TestBridge_DisconnectCleansPendingAndAckTimeout(t *testing.T) {
	b := NewBridge(WithAckTimeout(80 * time.Millisecond))
	cid, ch, unsub := b.Subscribe(ClientInfo{Kind: ClientKindBrowser})

	// 1. 断线清理 pending ack
	errCh := make(chan error, 1)
	go func() {
		_, err := b.Dispatch(context.Background(), Command{Type: "navigate", Target: "combos"})
		errCh <- err
	}()
	// 等待指令入队
	<-ch
	unsub()
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrNoClient) {
			t.Fatalf("expected ErrNoClient after disconnect, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending dispatch leaked after client disconnect")
	}

	// 2. ack 超时
	cid2, ch2, unsub2 := b.Subscribe(ClientInfo{Kind: ClientKindBrowser})
	defer unsub2()
	_ = cid2
	_, err := b.Dispatch(context.Background(), Command{Type: "navigate", Target: "monitor"})
	if !errors.Is(err, ErrCommandTimeout) {
		t.Fatalf("expected ErrCommandTimeout, got %v", err)
	}
	// 清空队列防阻塞
	select {
	case <-ch2:
	default:
	}

	// 3. 禁止伪造其他客户端或未知客户端 ack
	if err := b.AckCommand(cid, Ack{CommandID: "missing", OK: true}); !errors.Is(err, ErrInvalidClient) {
		t.Fatalf("expected ErrInvalidClient for disconnected client %s, got %v", cid, err)
	}
}

func TestBridge_ConcurrentRaceSafety(t *testing.T) {
	b := NewBridge(WithAckTimeout(500 * time.Millisecond))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			kind := ClientKindBrowser
			if idx%2 == 0 {
				kind = ClientKindWebView
			}
			cid, ch, unsub := b.Subscribe(ClientInfo{Kind: kind})
			defer unsub()
			for j := 0; j < 10; j++ {
				b.UpdateState(cid, UIState{Page: "monitor", OpenModals: []string{}})
				_ = b.Snapshot()
				select {
				case cmd := <-ch:
					_ = b.AckCommand(cid, Ack{CommandID: cmd.ID, OK: true})
				default:
				}
			}
		}(i)
	}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			_, _ = b.Dispatch(ctx, Command{Type: "navigate", Target: "endpoint"})
		}()
	}
	wg.Wait()
}
