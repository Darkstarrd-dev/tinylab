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

// Raccoon 响应侧拦截器（对齐 ref/src/raccoon-adapter.ts）。
//
// Raccoon 网关除标准 4xx/5xx 外，还会以 HTTP 200 + SSE 流内业务错误帧（或非流式 JSON 信封）
// 返回额度耗尽（14018 / 积分不足）、认证失败（200003 / 200901）或其它业务错误；
// 若不拦截首帧，客户端会收到空回复且无法触发自动换号或配额锁。
//
// 纪律（与 loomy 逐格同构）：
//   - HTTP 401/403：认证类绝不写 BillingLockError（防全池误封 24h）；
//   - HTTP 402 或正文命中确定性额度耗尽信号：返回 BillingLockError（锁至 UTC+8 当日 24:00）；
//   - HTTP 200 SSE：使用 peekFirstSSEDataLine 仅探视首帧，正常流原样还原全部已读字节透传。

// raccoonExtractFrameError 从单帧 JSON 中检测业务错误（无 choices 且含非 0 code / error_code / error）。
func raccoonExtractFrameError(payload string) (code string, msg string, isErr bool) {
	payload = strings.TrimSpace(payload)
	if payload == "" || payload == "[DONE]" || !strings.HasPrefix(payload, "{") {
		return "", "", false
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(payload), &doc); err != nil || doc == nil {
		return "", "", false
	}
	// 正常 OpenAI chunk / completion 含 choices，绝不误判。
	if _, hasChoices := doc["choices"]; hasChoices {
		return "", "", false
	}
	// 形态 1：标准业务信封 {"code": 14018 / 200003 / "14018", "message": "...", "details": "..."}
	if c, hasCode := loomyEnvelopeErrorCode(doc); hasCode && c != "0" && strings.ToUpper(c) != "OK" {
		m := firstNonEmpty(
			jsonStringField(doc, "message"),
			jsonStringField(doc, "details"),
			jsonStringField(doc, "error_msg"),
			jsonStringField(doc, "desc"),
		)
		return c, m, true
	}
	// 形态 2：{"error_code": "...", "error_msg": "..."}
	if ec := strings.TrimSpace(jsonStringField(doc, "error_code")); ec != "" && ec != "0" && ec != "200" {
		m := firstNonEmpty(jsonStringField(doc, "error_msg"), jsonStringField(doc, "message"))
		return ec, m, true
	}
	// 形态 3：OpenAI 风格错误体 {"error": {"code": ..., "message": ..., "type": ...}} 或 {"error": "..."}
	if rawErr, exists := doc["error"]; exists && rawErr != nil {
		switch e := rawErr.(type) {
		case string:
			if strings.TrimSpace(e) != "" {
				return "", strings.TrimSpace(e), true
			}
		case map[string]any:
			c, _ := loomyEnvelopeErrorCode(e)
			m := firstNonEmpty(jsonStringField(e, "message"), jsonStringField(e, "type"), jsonStringField(e, "details"))
			if c != "" || m != "" {
				return c, m, true
			}
		}
	}
	return "", "", false
}

// isRaccoonAccountPolicyBlock 判断是否为商汤账号级「异常调用行为 / 临时限制使用」
// 封禁（R14, ref be1ac74，结构化码 200109 或两段强措辞共现，排除否定句）。
// 与 buddy 11140 同型：绝不写逐模型冷却。
func isRaccoonAccountPolicyBlock(body string) bool {
	if body == "" {
		return false
	}
	if strings.Contains(body, "[200109]") ||
		strings.Contains(body, `"code":200109`) ||
		strings.Contains(body, `"code": 200109`) ||
		strings.Contains(body, `"code":"200109"`) ||
		strings.Contains(body, `"code": "200109"`) {
		return true
	}
	for _, neg := range []string{"未检测到异常调用行为", "没有检测到异常调用行为", "没有异常调用行为", "不存在异常调用行为", "未被限制", "未被临时限制"} {
		if strings.Contains(body, neg) {
			return false
		}
	}
	return strings.Contains(body, "检测到异常调用行为") &&
		(strings.Contains(body, "已被临时限制使用") || strings.Contains(body, "已被限制使用") || strings.Contains(body, "已临时限制使用"))
}

// raccoonInterceptResponse 拦截 Raccoon HTTP 200 SSE 流内错误帧、非流式业务错误与额度耗尽错误；
// 正常响应完整还原已 peek 字节透传。
func (m *Manager) raccoonInterceptResponse(resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil || resp.Body == nil {
		return nil, 0, nil
	}
	// ① 非 2xx 分支：优先识别 200109 账号级异常封禁（绝不写逐模型冷却）；
	//    401/403 优先按认证放行（不写冷却）；402 或额度文案返回 BillingLockError。
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		text := string(raw)
		if isRaccoonAccountPolicyBlock(text) {
			_ = resp.Body.Close()
			return nil, 0, fmt.Errorf("raccoon: 账号触发异常调用限制（200109，请切换账号或等待官方解除）：%.200s", strings.TrimSpace(text))
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			return nil, 0, nil
		}
		if resp.StatusCode == http.StatusPaymentRequired || loomyLooksLikeQuotaError(text) {
			_ = resp.Body.Close()
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: fmt.Sprintf("raccoon: 账号额度已用尽（模型 %s，预计 UTC+8 当日 24:00 重置）：%.200s", upstreamModel, strings.TrimSpace(text)),
			}
		}
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	// ② HTTP 200：SSE 路径仅 peek 首帧；非流式或明确 application/json 路径检查 JSON 体。
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if isStream || strings.Contains(ct, "text/event-stream") {
		peeked, firstLine, _ := peekFirstSSEDataLine(resp.Body)
		payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(firstLine), "data:"))
		if payload == "" && len(peeked) > 0 {
			// 上游可能以 HTTP 200 + 裸 JSON 错误体代替 SSE。
			payload = strings.TrimSpace(string(peeked))
		}
		if code, msg, isErr := raccoonExtractFrameError(payload); isErr {
			_ = resp.Body.Close()
			return nil, 0, raccoonClassifyInStreamError(code, msg, payload, upstreamModel)
		}
		// 正常流：还原全部已 peek 字节，绝不丢字节。
		return io.MultiReader(bytes.NewReader(peeked), resp.Body), 0, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return bytes.NewReader(raw), 0, nil
	}
	if code, msg, isErr := raccoonExtractFrameError(string(raw)); isErr {
		return nil, 0, raccoonClassifyInStreamError(code, msg, string(raw), upstreamModel)
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return bytes.NewReader(raw), 0, nil
}

// raccoonClassifyInStreamError 将 200 流内/信封错误归类为 BillingLockError 或普通错误。
func raccoonClassifyInStreamError(code, msg, raw, upstreamModel string) error {
	combined := code + " " + msg + " " + raw
	if code == "200109" || isRaccoonAccountPolicyBlock(combined) {
		return fmt.Errorf("raccoon: 账号触发异常调用限制（code=200109）：%s", firstNonEmpty(msg, "account temporarily restricted"))
	}
	if code == "200003" || code == "200901" {
		return fmt.Errorf("raccoon: 认证/会话错误（code=%s）: %s", code, firstNonEmpty(msg, "authorization error"))
	}
	if code == "14018" || loomyLooksLikeQuotaError(combined) {
		return &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("raccoon: 积分/额度已耗尽（模型 %s，code=%s: %s，预计 UTC+8 当日 24:00 重置）", upstreamModel, code, firstNonEmpty(msg, "credits exhausted")),
		}
	}
	if code != "" {
		return fmt.Errorf("raccoon: 流内业务错误（code=%s）：%s", code, firstNonEmpty(msg, "unknown error"))
	}
	return fmt.Errorf("raccoon: 流内业务错误：%s", firstNonEmpty(msg, "unknown error"))
}
