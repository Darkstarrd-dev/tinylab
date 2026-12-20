package jethub

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// Baizhi 400/422 额度文案优先（ref eac699b + 0481f4c）的回归。

func TestBaizhiQuotaTextNarrow(t *testing.T) {
	yes := []string{
		`{"type":"error","error":{"type":"invalid_request_error","message":"余额不足"}}`,
		"insufficient balance",
		"insufficient credit",
		"insufficient points",
		"insufficient quota",
		"credits exhausted",
		"balance is too low",
		"not enough balance",
		"out of credits",
		"quota exceeded",
		"quota exhausted",
		"额度不足",
		"积分耗尽",
		"余额 不足",
	}
	for _, s := range yes {
		if !baizhiQuotaText(strings.ToLower(s)) {
			t.Fatalf("must hit quota: %q", s)
		}
	}
	no := []string{
		// ⚠️ tokens? 特意不算钱义词（0481f4c 复审实测：上下文话术误判额度
		// ⇒ 全池该模型封到次日）。反向验证：把 tokens 加回钱义词 ⇒ 前两条变红。
		"insufficient tokens for model x",
		"insufficient tokens to complete the request",
		"max_tokens exceeded",
		"invalid max_tokens",
		// 裸 insufficient（无钱义词共现）不算。
		"insufficient context window",
		// 上下文超限话术。
		"maximum context length is 128000",
		"context window exceeded",
		"上下文长度超限",
		// 裸「余额」不算（必须与 不足/耗尽 组合）。
		"余额查询成功",
		// 其它请求错。
		"invalid api key",
		"model not found",
	}
	for _, s := range no {
		if baizhiQuotaText(strings.ToLower(s)) {
			t.Fatalf("must NOT hit quota: %q", s)
		}
	}
}

func TestBaizhiIsContextOverflow(t *testing.T) {
	for _, s := range []string{
		"maximum context length is 128000",
		"Context window exceeded",
		"context_length_exceeded",
		"上下文长度超限",
		"上下文窗口不足",
		"context_window_exceeded",
	} {
		if !baizhiIsContextOverflow(s) {
			t.Fatalf("must detect overflow: %q", s)
		}
	}
	for _, s := range []string{"余额不足", "rate limit", ""} {
		if baizhiIsContextOverflow(s) {
			t.Fatalf("must NOT detect overflow: %q", s)
		}
	}
}

func TestBaizhiIntercept400422QuotaFirst(t *testing.T) {
	m := &Manager{}
	cases := []struct {
		name   string
		status int
		body   string
		lock   bool
	}{
		{"400 余额不足（真实报障形态）", http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"余额不足"}}`, true},
		{"422 insufficient balance", http.StatusUnprocessableEntity, `{"error":{"message":"insufficient balance"}}`, true},
		{"400 insufficient tokens 不是额度", http.StatusBadRequest, `{"error":{"message":"insufficient tokens for model x"}}`, false},
		{"400 上下文超限不被额度抢走", http.StatusBadRequest, `{"error":{"message":"maximum context length … insufficient quota …"}}`, false},
		{"400 普通坏请求透传", http.StatusBadRequest, `{"error":{"message":"invalid model"}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: tc.status,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			_, _, err := m.baizhiInterceptResponse(nil, resp, "qwen3.6-plus", true)
			var ble *upstreamerr.BillingLockError
			gotLock := errors.As(err, &ble)
			if gotLock != tc.lock {
				t.Fatalf("lock=%v want=%v err=%v", gotLock, tc.lock, err)
			}
			if !tc.lock {
				// 非额度命中：正文必须还回（通用分类还要读）。
				if resp.Body == nil {
					t.Fatal("body must be restored for generic classification")
				}
				raw, _ := io.ReadAll(resp.Body)
				if string(raw) != tc.body {
					t.Fatalf("body not restored: %s", raw)
				}
			}
		})
	}
}
