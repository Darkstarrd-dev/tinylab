package anysearch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSearchAndExtractContextCancel(t *testing.T) {
	started := make(chan struct{}, 4)
	released := make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 先刷出响应头以进入流式响应阶段，使 Go HTTP/1.1 服务端在客户端 cancel 断连时立即可见 EOF/Done。
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		started <- struct{}{}
		select {
		case <-r.Context().Done():
			released <- struct{}{}
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()

	client := New("test-key")
	client.baseURL = srv.URL

	// 1. SearchContext 取消立即返回错误且服务端感知断开
	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := client.SearchContext(ctx1, "tinylab", "", "", nil, 3)
		errCh1 <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("search request did not reach test server")
	}
	cancel1()
	select {
	case err := <-errCh1:
		if err == nil {
			t.Fatal("expected cancel error from SearchContext")
		}
		if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SearchContext did not return promptly after cancel")
	}
	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("server handler did not observe client cancellation for SearchContext")
	}

	// 2. ExtractContext 取消立即返回错误且服务端感知断开
	ctx2, cancel2 := context.WithCancel(context.Background())
	errCh2 := make(chan error, 1)
	go func() {
		_, err := client.ExtractContext(ctx2, "https://example.com")
		errCh2 <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("extract request did not reach test server")
	}
	cancel2()
	select {
	case err := <-errCh2:
		if err == nil {
			t.Fatal("expected cancel error from ExtractContext")
		}
		if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ExtractContext did not return promptly after cancel")
	}
	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("server handler did not observe client cancellation for ExtractContext")
	}
}

func TestSearchContextCancelBeforeHeaders(t *testing.T) {
	started := make(chan struct{}, 1)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-done:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer func() {
		close(done)
		srv.Close()
	}()

	client := New("test-key")
	client.baseURL = srv.URL

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := client.SearchContext(ctx, "slow-ttfb", "", "", nil, 2)
		errCh <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("request did not reach test server")
	}
	cancel()
	select {
	case err := <-errCh:
		if err == nil || (!errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled")) {
			t.Fatalf("expected cancel error before headers, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SearchContext hung before headers after cancel")
	}
}

func TestSearchContextSuccessAndAuthHeader(t *testing.T) {
	var gotAuth string
	var gotMaxResults float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			if params, ok := req["params"].(map[string]any); ok {
				if args, ok := params["arguments"].(map[string]any); ok {
					gotMaxResults, _ = args["max_results"].(float64)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok-result"}]}}`))
	}))
	defer srv.Close()

	client := New("secret-abc")
	client.baseURL = srv.URL
	out, err := client.SearchContext(context.Background(), "hello", "tech", "", nil, 15)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "ok-result" {
		t.Fatalf("unexpected output: %q", out)
	}
	if gotAuth != "Bearer secret-abc" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if gotMaxResults != 10 {
		t.Fatalf("expected max_results clamped to 10, got %v", gotMaxResults)
	}
}
