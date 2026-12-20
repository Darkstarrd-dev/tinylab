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
		// 429 集群提示（ref af17c9a）：「模型服务当前繁忙」属**上游集群繁忙**，
		// 不是账号额度问题、也不是账号被罚（报文 metadata.provider_name 自证）。
		// 把上游集群名与原话带进文案，避免用户误判。⚠️ 提示经净化（只留
		// token 安全字符/压平控制字符/限长），且措辞刻意避开代理分类器触发词
		// （rate limit / quota exceeded / capacity / overloaded / 14018 …），
		// 正文以「还原 + 追加」形态交给代理，429 退避/换号语义不变。
		//
		// ⚠️ 冷却时长说明：上游把 429 冷却从 1h 降到 5min（issue #249 实测
		// ~2min 恢复）；本端**没有**对应的 loomy 专属长冷却可降——429 走代理
		// 通用 ActionBackoff（指数退避封顶 240s）+ 换号，天然短于 5min。
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			var body map[string]any
			if json.Unmarshal(raw, &body) == nil {
				if hint := loomyRateLimitHint(loomyParseUpstreamError(body)); hint != "" {
					raw = append(raw, []byte("\n["+hint+"]")...)
				}
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	// HTTP 200：仅检查 JSON 响应体（SSE 流不得在此处读干）。
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		// ⚠️ 模型改写守卫（ref 571c819，issue #249 问题 2）：上游会**静默
		// 改写**模型——HTTP 200 但响应 model ≠ 请求 model，积分按降级后的
		// 模型扣。只 warning：不换号（换号也绕不开，同一模型在别的号上可能
		// 同样不在目录里）、不报错、不拦截流；先把事实变成可观测的。
		// 帧里没有 model / 非字符串 ⇒ 静默跳过（拿不到就不报，不猜字段）。
		peeked, firstPayload, _ := peekFirstMeaningfulSSEData(resp.Body)
		if firstPayload != "" {
			var frame map[string]any
			if json.Unmarshal([]byte(firstPayload), &frame) == nil {
				if pm, ok := frame["model"].(string); ok {
					m.loomyModelMismatchGuard(pm, upstreamModel)
				}
			}
		}
		return io.MultiReader(bytes.NewReader(peeked), resp.Body), 0, nil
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
		// 模型改写守卫（非流式响应同样校验）。
		if pm, ok := parsed["model"].(string); ok {
			m.loomyModelMismatchGuard(pm, upstreamModel)
		}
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

// loomyUpstreamErrorInfo 从上游错误报文里摘出的可读信息。两个字段**都可能
// 为空**（拿不到就不编）。
type loomyUpstreamErrorInfo struct {
	// Message 上游原始 message（error.message → 顶层 message → desc）。
	Message string
	// ProviderName 上游集群名（error.metadata.provider_name）。⚠️ 非字符串
	// 一律当「没拿到」（绝不输出 [object Object]），且只保留 token 安全字符。
	ProviderName string
}

// loomyParseUpstreamError 逐层容错解析上游错误报文：error 可为对象/字符串/
// 缺失，metadata 可缺失，provider_name 可为嵌套对象——任何形态都不崩、
// 不抛错（ref af17c9a parseLoomyUpstreamError 同款）。
func loomyParseUpstreamError(payload map[string]any) loomyUpstreamErrorInfo {
	var info loomyUpstreamErrorInfo
	if payload == nil {
		return info
	}
	switch e := payload["error"].(type) {
	case map[string]any:
		info.Message = strings.TrimSpace(jsonStringField(e, "message"))
		if md, ok := e["metadata"].(map[string]any); ok {
			if pn, ok2 := md["provider_name"].(string); ok2 {
				info.ProviderName = sanitizeLoomyHintToken(pn)
			}
		}
	case string:
		info.Message = strings.TrimSpace(e)
	}
	if info.Message == "" {
		info.Message = firstNonEmpty(
			strings.TrimSpace(jsonStringField(payload, "message")),
			strings.TrimSpace(jsonStringField(payload, "desc")),
		)
	}
	// message 净化：压平控制字符/空白 + 限长（上游原文不可信）。
	info.Message = sanitizeLoomyHintText(info.Message, 120)
	return info
}

// sanitizeLoomyHintToken 只保留 token 安全字符（[A-Za-z0-9._-]）并限长 64。
func sanitizeLoomyHintToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

// sanitizeLoomyHintText 压平控制字符与空白、限长（上游原文不可信）。
func sanitizeLoomyHintText(s string, maxRunes int) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' || r < 0x20 || r == 0x7f {
			if !lastSpace && b.Len() > 0 {
				b.WriteRune(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	out := strings.TrimSpace(b.String())
	if runes := []rune(out); len(runes) > maxRunes {
		out = string(runes[:maxRunes])
	}
	return out
}

// loomyRateLimitHint 把上游集群信息翻成可读提示。⚠️ 措辞刻意避开代理
// 分类器触发词（rate limit / too many requests / quota exceeded / capacity /
// overloaded / insufficient balance / 14018 / credits exhausted）。
func loomyRateLimitHint(info loomyUpstreamErrorInfo) string {
	const base = "属上游集群繁忙，非本账号额度问题"
	var parts []string
	if info.ProviderName != "" {
		parts = append(parts, "上游集群 "+info.ProviderName)
	}
	if info.Message != "" {
		parts = append(parts, "上游原话 "+info.Message)
	}
	if len(parts) == 0 {
		return base
	}
	return base + "（" + strings.Join(parts, "；") + "）"
}

// loomyModelMismatchGuard 上游静默改写模型时记 warning（ref 571c819）：
// 每次响应最多一条（拦截器每响应只跑一次）；只读不改、不拦截流。
func (m *Manager) loomyModelMismatchGuard(payloadModel, requested string) {
	if m.logger == nil || payloadModel == "" || requested == "" || payloadModel == requested {
		return
	}
	m.logger.Warn("[jethub] loomy 上游静默改写模型：请求 %s，响应 %s（积分可能按响应模型扣费）", requested, payloadModel)
}
