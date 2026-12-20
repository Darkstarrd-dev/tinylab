package jethub

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

func TestLoomyInterceptResponseHTTP200Auth100002(t *testing.T) {
	m := newTestManager(t).m
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":"100002","desc":"缺少 token"}`)),
	}
	r, delay, err := m.loomyInterceptResponse(resp, "DeepSeek-V4.1-Flash", true)
	if err == nil {
		t.Fatal("HTTP 200 code=100002 must return error")
	}
	if r != nil || delay != 0 {
		t.Fatalf("unexpected reader/delay on error: r=%v delay=%d", r, delay)
	}
	var ble *upstreamerr.BillingLockError
	if errors.As(err, &ble) {
		t.Fatalf("auth code 100002 must NOT trigger BillingLockError: %v", err)
	}
	if !strings.Contains(err.Error(), "100002") {
		t.Fatalf("error should mention 100002, got %v", err)
	}
}

func TestLoomyInterceptResponseHTTP200QuotaBillingLock(t *testing.T) {
	m := newTestManager(t).m
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"code":"14018","desc":"积分不足，请充值"}`)),
	}
	_, _, err := m.loomyInterceptResponse(resp, "MiniMax-M3", false)
	var ble *upstreamerr.BillingLockError
	if !errors.As(err, &ble) {
		t.Fatalf("quota error must return BillingLockError, got %T (%v)", err, err)
	}
	if ble.Until.UnixMilli() <= nowMillis() {
		t.Fatalf("BillingLockError.Until must be in future: %v", ble.Until)
	}
}

func TestLoomyInterceptResponseNormalJSONPassthrough(t *testing.T) {
	m := newTestManager(t).m
	raw := `{"id":"cmpl-1","choices":[{"message":{"role":"assistant","content":"hi"}}]}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(raw)),
	}
	r, delay, err := m.loomyInterceptResponse(resp, "MiniMax-M3", false)
	if err != nil || delay != 0 || r == nil {
		t.Fatalf("normal JSON should pass through: r=%v delay=%d err=%v", r, delay, err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != raw {
		t.Fatalf("passthrough body mutated: got %q want %q", string(got), raw)
	}
}

func TestLoomyInterceptResponse401DoesNotBillingLock(t *testing.T) {
	m := newTestManager(t).m
	resp := &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"message":"14018 Credits exhausted"}`)),
	}
	_, _, err := m.loomyInterceptResponse(resp, "MiniMax-M3", true)
	if err != nil {
		t.Fatalf("401 must defer to proxy auth handling without BillingLockError, got %v", err)
	}
}

func TestLoomyInterceptResponseSSEUntouched(t *testing.T) {
	m := newTestManager(t).m
	sse := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}
	r, delay, err := m.loomyInterceptResponse(resp, "MiniMax-M3", true)
	// 契约（ref 571c819 模型改写守卫接入后）：拦截器 peek 首帧比对 model 后
	// 以 MultiReader 还原**全部**已读字节——客户端读到的流必须与上游逐字节
	// 一致（一字节不差，含 peek 掉的部分）。
	if err != nil || delay != 0 || r == nil {
		t.Fatalf("SSE stream must pass through untouched: r=%v delay=%d err=%v", r, delay, err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != sse {
		t.Fatalf("SSE body should remain byte-identical, got %q", string(got))
	}
}
