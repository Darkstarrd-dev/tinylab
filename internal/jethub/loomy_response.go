package jethub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// Loomy 响应侧拦截器（对齐 ref/src/loomy-adapter.ts）。
//
// Loomy 的业务失败常以 HTTP 200 + JSON 业务信封返回（如 `{"code":"100002","desc":"缺少 token"}`
// 或积分/额度耗尽 `14018`），若仅按 HTTP 状态码判断会被代理当成成功并透传给客户端。
// 本拦截器：
//   - 401/403：认证类绝不写冷却（防 2026-10-06 全池被封事故），原样透传给代理常规换号；
//   - 402 或非 2xx/200 JSON 信封命中积分/额度耗尽：返回 BillingLockError（锁至 UTC+8 当日 24:00）；
//   - HTTP 200 JSON 业务错误信封（code=="100002" 登录失效或其它非 "000000" 码）：转为错误触发换号/提示；
//   - 正常 JSON / SSE 流：不吞字节，完整还原透传。

// loomyLooksLikeQuotaError 与 raccoon 保持逐格同构（ref classifyLoomyFailure / classifyRaccoonFailure）：
// 仅认确定性的额度/积分耗尽信号，insufficient 必须与钱义词共现，避免误伤上下文超长等普通错误。
func loomyLooksLikeQuotaError(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "14018") || strings.Contains(lower, "credits exhausted") {
		return true
	}
	if strings.Contains(lower, "insufficient") {
		for _, w := range []string{"point", "credit", "balance", "quota", "token"} {
			if strings.Contains(lower, w) {
				return true
			}
		}
	}
	if (strings.Contains(lower, "积分") || strings.Contains(lower, "额度") || strings.Contains(lower, "余额")) &&
		(strings.Contains(lower, "不足") || strings.Contains(lower, "耗尽")) {
		return true
	}
	if strings.Contains(lower, "quota") &&
		(strings.Contains(lower, "exceeded") || strings.Contains(lower, "exhausted")) {
		return true
	}
	return false
}

// loomyEnvelopeErrorCode 从可能的 Loomy JSON 业务信封中提取字符串错误码（兼容 string 与非 0 number）。
func loomyEnvelopeErrorCode(payload map[string]any) (string, bool) {
	raw, exists := payload["code"]
	if !exists || raw == nil {
		return "", false
	}
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return "", false
		}
		return s, true
	case float64:
		if v == 0 {
			return "0", true
		}
		return strings.TrimSuffix(strings.TrimSuffix(jsonNumberStr(v), ".0"), "."), true
	}
	return "", false
}

// loomyInterceptResponse 拦截 Loomy 推理响应中的 HTTP 200 JSON 业务错误信封与额度耗尽错误；
// 正常响应还原 body 原样透传。
func (m *Manager) loomyInterceptResponse(resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil || resp.Body == nil {
		return nil, 0, nil
	}
	// 非 2xx 分支：401/403 优先判认证（绝不写 BillingLockError）；402 或额度文案锁至 UTC+8 24:00。
	if resp.StatusCode >= 400 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, 0, nil
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		text := string(raw)
		if resp.StatusCode == http.StatusPaymentRequired || loomyLooksLikeQuotaError(text) {
			_ = resp.Body.Close()
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: fmt.Sprintf("loomy: 账号额度已用尽（模型 %s，预计 UTC+8 当日 24:00 重置）：%.200s", upstreamModel, strings.TrimSpace(text)),
			}
		}
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	// HTTP 200：仅检查 JSON 响应体（SSE 流不得在此处读干）。
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return nil, 0, nil
	}
	if !strings.Contains(ct, "application/json") && isStream {
		return nil, 0, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return bytes.NewReader(raw), 0, nil
	}

	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) == nil && parsed != nil {
		// 正常 OpenAI 非流式响应包含 choices 字段，直接透传。
		if _, hasChoices := parsed["choices"]; !hasChoices {
			if code, hasCode := loomyEnvelopeErrorCode(parsed); hasCode && code != loomyOKCode && code != "0" {
				msg := firstNonEmpty(
					jsonStringField(parsed, "desc"),
					jsonStringField(parsed, "message"),
					jsonStringField(parsed, "msg"),
				)
				if code == loomyAuthCode {
					return nil, 0, fmt.Errorf("loomy: 登录已失效（code=%s: %s），请重新登录", code, firstNonEmpty(msg, "token 无效"))
				}
				if loomyLooksLikeQuotaError(code + " " + msg + " " + string(raw)) {
					return nil, 0, &upstreamerr.BillingLockError{
						Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
						Reason: fmt.Sprintf("loomy: 积分/额度不足（code=%s: %s，预计 UTC+8 当日 24:00 重置）", code, firstNonEmpty(msg, "credits exhausted")),
					}
				}
				return nil, 0, fmt.Errorf("loomy: 上游业务错误（code=%s）：%s", code, firstNonEmpty(msg, "unknown error"))
			}
		}
	}

	// 正常响应：还原 body 透传。
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return bytes.NewReader(raw), 0, nil
}
