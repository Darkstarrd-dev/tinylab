package jethub

// LobsterAI 响应侧拦截器（ref src/lobsterai-errors.ts / lobsterai-adapter.ts）。
//
// 为什么必须拦截：
//   1. 上游常用 HTTP 400 + 中文文案（「免费额度已用完」「积分不足」「余额不足」）
//      表达额度耗尽，通用分类会把 400 当成不可重试客户端错误直接报错，绝不切号；
//   2. 上游还会用 HTTP 200 + SSE 首帧错误对象（`{"error":{...}}` 或非零 `code`）
//      下发额度/认证/业务错，直接透传会让客户端收到空回复且不换号。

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

// lobsteraiHardCreditMarkers 对齐 ref LOBSTERAI_HARD_CREDIT_MARKERS（中英双通道）。
var lobsteraiHardCreditMarkers = []string{
	"insufficient credit", "no credit", "credit exhausted", "out of credit",
	"quota exceeded", "quota exhaust", "payment required", "credit not enough",
	"not enough credit", "freecreditsused", "free credits used",
	"free quota", "quota used up", "upgrade your plan", "upgrade to continue",
	"免费额度已用完", "额度已用完", "积分不足", "额度不足", "余额不足",
	"积分用完", "额度用尽", "没有积分", "积分耗尽", "升级套餐",
}

// lobsteraiSessionDeadMarkers 对齐 ref LOBSTERAI_SESSION_DEAD_MARKERS。
var lobsteraiSessionDeadMarkers = []string{
	"40100", "40101", "token rejected", "refresh token was rejected", "unauthorized",
}

// lobsteraiIsHardCredit 判断响应体/错误文案是否属于额度/积分耗尽。
func lobsteraiIsHardCredit(status int, text string) bool {
	if status == http.StatusPaymentRequired {
		return true
	}
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for _, marker := range lobsteraiHardCreditMarkers {
		if strings.Contains(lower, strings.ToLower(marker)) || strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// lobsteraiIsSessionDead 判断错误文本是否指向认证/会话失效。
func lobsteraiIsSessionDead(text string) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for _, marker := range lobsteraiSessionDeadMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// lobsteraiExtractErrorPayload 检查单帧 JSON 是否为流内错误帧，返回 (错误文案, 原始片段, 是否错误)。
func lobsteraiExtractErrorPayload(payload string) (string, bool) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return "", false
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc == nil {
		return "", false
	}
	// 形态 1：`{"error": {"message": "...", "code": ...}}` 或 `{"error": "..."}`
	if errVal, exists := doc["error"]; exists && errVal != nil {
		switch e := errVal.(type) {
		case string:
			if s := strings.TrimSpace(e); s != "" {
				return s, true
			}
		case map[string]any:
			msg := firstNonEmpty(
				jsonStringField(e, "message"),
				jsonStringField(e, "msg"),
				jsonStringField(e, "code"),
			)
			if codeNum := jsonNumberField(e, "code"); codeNum != 0 {
				if msg != "" {
					return fmt.Sprintf("%s (code=%d)", msg, int64(codeNum)), true
				}
				return fmt.Sprintf("code=%d", int64(codeNum)), true
			}
			if msg != "" {
				return msg, true
			}
			return trimmed, true
		}
	}
	// 形态 2：统一信封非零业务码且无正常 choices（`{"code":40100,"msg":"..."}`）。
	if _, hasChoices := doc["choices"]; !hasChoices {
		if code := bodyCode(doc); code != 0 {
			msg := firstNonEmpty(bodyMessage(doc), fmt.Sprintf("code=%d", code))
			return fmt.Sprintf("%s (code=%d)", msg, code), true
		}
	}
	return "", false
}

// peekFirstMeaningfulSSEData 读取 SSE 流直到首条非空、非心跳的 data: 行，保留全部已消费字节。
// （lobsterai 首版实现；loomy 的模型改写守卫共用——比 minimax 版 peekFirstSSEDataLine
// 多跳过空行/心跳/[DONE]，并返回去掉 data: 前缀的 payload。）
func peekFirstMeaningfulSSEData(src io.Reader) (peeked []byte, payload string, err error) {
	var acc []byte
	scanned := 0
	buf := make([]byte, 8192)
	for {
		for {
			idx := bytes.IndexByte(acc[scanned:], '\n')
			if idx < 0 {
				break
			}
			end := scanned + idx
			raw := strings.TrimSuffix(string(acc[scanned:end]), "\r")
			scanned = end + 1
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || strings.HasPrefix(trimmed, ":") {
				continue
			}
			if strings.HasPrefix(trimmed, "data:") {
				p := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if p == "" || p == "[DONE]" {
					continue
				}
				return acc, p, nil
			}
			// 兼容上游在 200 响应里直接回裸 JSON 错误对象（不带 data: 前缀）。
			if strings.HasPrefix(trimmed, "{") {
				return acc, trimmed, nil
			}
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			if len(acc) > 1<<20 {
				return acc, "", nil
			}
			continue
		}
		if readErr != nil {
			// 无换行尾行兜底（例如单行 JSON 错误体）。
			tail := strings.TrimSpace(string(acc[scanned:]))
			if strings.HasPrefix(tail, "data:") {
				p := strings.TrimSpace(strings.TrimPrefix(tail, "data:"))
				if p != "" && p != "[DONE]" {
					return acc, p, readErr
				}
			} else if strings.HasPrefix(tail, "{") {
				return acc, tail, readErr
			}
			return acc, "", readErr
		}
	}
}

// lobsteraiClassifyInStreamError 对 HTTP 200 流内/正文错误做三分类（额度 / 认证 / 业务错）。
func lobsteraiClassifyInStreamError(resp *http.Response, upstreamModel, msg string) (io.Reader, int64, error) {
	_ = resp.Body.Close()
	if lobsteraiIsHardCredit(http.StatusOK, msg) {
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("lobsterai: 模型 %s 额度已用完（%s）→ 锁至 UTC+8 次日 00:00 并切号", firstNonEmpty(upstreamModel, "unknown"), msg),
		}
	}
	if lobsteraiIsSessionDead(msg) {
		return nil, 0, fmt.Errorf("lobsterai: 账号认证失效（请重新登录）：%s", msg)
	}
	// 错误文案脱敏后才可外显（ref a47852c：token/cookie/email/phone 等正则打码）。
	return nil, 0, fmt.Errorf("lobsterai: 上游流内错误：%s", lobsteraiSafeMessage(msg, "上游返回未知错误", 160))
}

// lobsteraiInterceptResponse 是 LobsterAI 响应侧拦截器（供 Manager.InterceptResponse 分发）：
//   - HTTP >= 400（含 400/402）：识别中文/英文额度耗尽返回 BillingLockError，其余归还 resp.Body；
//   - HTTP 200 SSE：peek 首帧识别流内错误帧（额度/认证/业务错），正常流还原字节透传；
//   - HTTP 200 非流式：检查非流式 JSON 错误信封，正常响应原样还原透传。
func (m *Manager) lobsteraiInterceptResponse(resp *http.Response, accountID, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil {
		return nil, 0, nil
	}
	if resp.StatusCode >= 400 {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, 0, nil
		}
		text := string(raw)
		// 账号级限制识别（40302 / accountAccess.state / 受限话术；ref
		// 1710a0c/c86d0dd）：标 policyBlockedAtMs（绝不改写 enabled）并透出
		// 安全文案——该账号已被移出选号池，其它账号不受影响。
		var body map[string]any
		if json.Unmarshal(raw, &body) == nil {
			if reason := lobsteraiRestrictionReason(body); reason != "" {
				_ = resp.Body.Close()
				m.markLobsteraiPolicyBlocked(accountID, reason)
				return nil, 0, fmt.Errorf("%s", reason)
			}
		}
		if lobsteraiIsHardCredit(resp.StatusCode, text) {
			_ = resp.Body.Close()
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: fmt.Sprintf("lobsterai: 模型 %s 额度耗尽（HTTP %d）→ 锁至 UTC+8 次日 00:00 并切号", firstNonEmpty(upstreamModel, "unknown"), resp.StatusCode),
			}
		}
		// 非目标错误：把正文原样还回 resp.Body，交给代理通用分类。
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if isStream || strings.Contains(ct, "text/event-stream") {
		peeked, firstPayload, _ := peekFirstMeaningfulSSEData(resp.Body)
		if firstPayload != "" {
			if errMsg, isErr := lobsteraiExtractErrorPayload(firstPayload); isErr {
				if reason := lobsteraiRestrictionReasonFromText(firstPayload); reason != "" {
					_ = resp.Body.Close()
					m.markLobsteraiPolicyBlocked(accountID, reason)
					return nil, 0, fmt.Errorf("%s", reason)
				}
				return lobsteraiClassifyInStreamError(resp, upstreamModel, errMsg)
			}
		}
		return io.MultiReader(bytes.NewReader(peeked), resp.Body), 0, nil
	}

	// 非流式 200：读出正文检查是否包裹了错误帧；正常响应完整归还。
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, 0, nil
	}
	if errMsg, isErr := lobsteraiExtractErrorPayload(string(raw)); isErr {
		if reason := lobsteraiRestrictionReasonFromText(string(raw)); reason != "" {
			m.markLobsteraiPolicyBlocked(accountID, reason)
			return nil, 0, fmt.Errorf("%s", reason)
		}
		return lobsteraiClassifyInStreamError(resp, upstreamModel, errMsg)
	}
	return bytes.NewReader(raw), 0, nil
}
