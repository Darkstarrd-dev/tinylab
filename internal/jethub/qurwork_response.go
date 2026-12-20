package jethub

// QuWork 请求/响应侧（ref qurwork-adapter.ts 错误分类表 + b3b86c1
// Content-Type 修正）。
//
// ## 请求侧
//
// 标准 OpenAI 网关：body 原样透传（**不改体**），只替换出站头——Bearer
// llm_token + Content-Type application/json（⚠️ b3b86c1：Content-Type 写错
// 会让网关把 model 读成空串）+ Accept 按客户端请求形态（SSE / JSON）。
//
// ## 响应侧
//
// 上游错误几乎全用 HTTP 状态码表达（与 deveco 相反）：
//
//	401/403 → auth（换号，绝不写限流标记）
//	402     → quota（换号 + 锁到 UTC+8 次日零点）
//	429     → rate_limit（退避 + 换号，代理原生处理）
//	400/422 → invalid_request（**不换号**）
//	5xx     → server（代理原生退避+换号）
//
// 本地落点：只有 **402** 需要拦截（积分预算耗尽 ⇒ BillingLockError 锁到
// UTC+8 次日 24:00，与 codely/loomy 同款）；其余状态原样还原透传，交给
// 代理的原生分类（401/403/429/5xx 的退避+换号是代理既有语义；400/422
// 本就不换号）。**认证类绝不写限流/计费标记**（2026-10-06 全池事故形态）。

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// qurworkAugment 实现 RequestAugmenterFunc：只替换头，不改体。
func (m *Manager) qurworkAugment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	acc, ok := m.FindAccount(keyID)
	if !ok || acc.Provider != "qurwork" {
		return nil, errAccountNotFound(keyID)
	}
	cred, err := m.qurworkCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	// Accept 跟随客户端请求形态（SSE / JSON）；Content-Type 恒 application/json。
	accept := "application/json"
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") {
		accept = "text/event-stream"
	}
	r.Header = http.Header{}
	for k, v := range qurworkHeaders(cred.LLMToken, accept) {
		r.Header.Set(k, v)
	}
	return body, nil
}

// qurworkInterceptResponse 响应侧拦截：只有 402 需要特殊处理（锁到 UTC+8
// 次日零点）；其余状态还原 body 透传（代理原生分类）。
func (m *Manager) qurworkInterceptResponse(resp *http.Response, upstreamModel string) (io.Reader, int64, error) {
	if resp == nil || resp.Body == nil {
		return nil, 0, nil
	}
	if resp.StatusCode == http.StatusPaymentRequired {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		reason := fmt.Sprintf("qurwork: 模型 %s 的积分预算已耗尽（上游 HTTP 402：%s），积分需充值或等待发放，预计 UTC+8 当日 24:00 重置；可改用其它模型或切换账号",
			upstreamModel, qurworkErrorText(raw))
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: reason,
		}
	}
	// 其余状态：原样透传（代理按状态码原生分类/退避/换号）。
	return nil, 0, nil
}
