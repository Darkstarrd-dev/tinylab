package jethub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// CodeArts 响应侧：**HTTP 200 + 流内 `error_code` 也是失败**，以及并发排队
// 的等待重试。
//
// ⚠️ 用户实测（trace r28I5xUHpjJs-2 / r28I5xdd3XRo-3）：codearts 请求返回
// `respStatus=200`、`decision=success`，但响应体是
//
//	data:{"text":"[DONE]","error_code":"InferHub.ModelArts.81114.429","error_msg":"Too many requests, the rate limit is 500000 tokens per minute."}
//	data:{"error_code":"InferHub.4004.200","error_msg":"benefit not found", …}
//
// 客户端于是**只看到空回复**（正文为空、finish 帧也没了），而真正的错误被静默
// 吞掉 —— 与 Qoder 那次「干净地停止、无任何报错」同型。CodeArts 用 200 + 流内
// error_code 表达限流/排队/权益错误，故必须有响应侧判据。
//
// 判据/延迟/上限 1:1 对齐 ref llm-adapter.ts：
//   - `isQueueError(400, body)`：`TM.00001041`（"并发会话数已达上限"）或
//     peak usage / try again after / high demand / too many requests；
//   - `isSseQueueErrorCode(code)`：`TM.00001041` 或 `81111|TPM|429|rate limit|
//     too many requests|排队|限流`（实测还见到 `81114.429`）；
//   - 处理方式：**等 QUEUE_RETRY_DELAY_MS (10s) 后用同一个 Key 重发整个请求**
//     （不冷却、不换号、不等待 `working`），上限由代理的 `maxQueueAttempts`
//     （180 次 ≈ 30 分钟）兜底。
//
// ⚠️ `InferHub.4004.200 benefit not found` 的处置（ref 3bf2be7，2026-10-01）：
// 积分制账号（没有 benefit 免费额度包）带 `maas_type: benefit` 会被 200 + 该码
// 拒绝，而**同一模型不带该头可以正常出流** ⇒ 去掉该头**同 Key 重试一次**
// （`upstreamerr.SameKeyRetryError` + 回环标记，见 augmenter）。标记已在却仍是
// 该码 ⇒ 不是「缺 benefit 包」这一种情形，按真实失败处理（避免与真实失败互相
// 掩盖）。

// codeartsQueueErrorDelay mirrors ref QUEUE_RETRY_DELAY_MS.
const codeartsQueueErrorDelay = 10 * time.Second

// codeartsBenefitNotFoundCode is the stable failure code for "this account has
// no benefit package" (ref BENEFIT_NOT_FOUND_CODE / CODEARTS_BENEFIT_NOT_FOUND_ERROR_CODE).
const codeartsBenefitNotFoundCode = "InferHub.4004.200"

// 四个明确单列的 CodeArts 业务码（对齐 ref llm-adapter.ts）：
//   - TM.00000001：华为 WAF 按 User-Agent 拒发（非凭据问题）；
//   - TM.00001041：账号级并发上限（400 走排队重试，403 单列明确文案）；
//   - TM.000010051：模型未在本租户开通（换模型/换号，不可归为积分耗尽）；
//   - TM.00001050：账号积分已耗尽（BillingLockError 锁至次日 UTC+8 00:00 并换号）。
const (
	codeartsGatewayBusyCode      = "TM.00000001"
	codeartsConcurrencyLimitCode = "TM.00001041"
	codeartsTenantNotEnabledCode = "TM.000010051"
	codeartsCreditExhaustedCode  = "TM.00001050"
)

// codeartsHasBusinessCode 精确匹配业务码并强制右侧数字边界（对齐 ref hasBusinessCode）：
// 防止纯数字后缀前缀误匹配（如 TM.00001050 误中 TM.000010501、TM.00000001 误中 TM.000000011、
// 或共享 9 字符词干的 TM.00001050 vs TM.000010051）。大小写敏感。
func codeartsHasBusinessCode(body, code string) bool {
	if body == "" || code == "" {
		return false
	}
	search := body
	for {
		idx := strings.Index(search, code)
		if idx < 0 {
			return false
		}
		after := idx + len(code)
		if after >= len(search) || search[after] < '0' || search[after] > '9' {
			return true
		}
		search = search[idx+1:]
	}
}

// retryDropHeaderOf reads the loopback retry marker the proxy retry loop sets
// on the client request when it resends because of a SameKeyRetryError; ""
// when absent (nil-safe for tests).
func retryDropHeaderOf(r *http.Request) string {
	if r == nil {
		return ""
	}
	return r.Header.Get(upstreamerr.RetryDropHeaderMarker)
}

// codeartsQueueBodyRe mirrors the non-TM.00001041 half of the reference
// isQueueError predicate.
var codeartsQueueBodyRe = regexp.MustCompile(`(?i)peak\s+usage|try\s+again\s+after|peak\s+hours|high\s+demand|too\s+many\s+requests`)

// codeartsSSEQueueCodeRe mirrors the reference isSseQueueErrorCode pattern.
// ⚠️ `429` must be anchored as a STANDALONE number — `(^|[^0-9])429([^0-9]|$)`
// (ref 784210d, 2026-10-02 real-user incident): the quota-exhausted code
// `InferHub.4291.200` has `4291` which a bare `429` substring matches, sending
// a deterministic daily-quota failure into the 10s×180 retry loop (30 minutes
// of silent retries, zero output). `…81114.429` (trailing) and `429 Too Many
// Requests` (space) still match; `4291` does not.
var codeartsSSEQueueCodeRe = regexp.MustCompile(`(?i)81111|81114|TPM|(^|[^0-9])429([^0-9]|$)|rate.?limit|too many requests|排队|限流`)

// codeartsQuotaExhaustedCodeRe / codeartsQuotaExhaustedMsgRe 覆盖 benefit 通道（4291 / insufficient quota），
// codeartsCreditExhaustedMsgRe 覆盖账号积分耗尽中文/英文文案（TM.00001050 / 积分已耗尽 / 额度用尽 / 余额不足）。
// ⚠️ 必须排在 isCodeArtsSSEQueueCode 之前检查。
var (
	codeartsQuotaExhaustedCodeRe = regexp.MustCompile(`4291`)
	codeartsQuotaExhaustedMsgRe  = regexp.MustCompile(`(?i)insufficient[\s_-]+quota`)
	codeartsCreditExhaustedMsgRe = regexp.MustCompile(`(?i)credits?\s+exhausted|quota\s+exhausted|积分.{0,4}(?:不足|耗尽|用尽)|额度.{0,4}(?:不足|耗尽|用尽)|余额.{0,4}(?:不足|耗尽|用尽)`)
	codeartsNotQuotaRelatedRe    = regexp.MustCompile(`实名认证|实名验证|身份认证`)
)

// isCodeArtsBenefitQuotaExhausted 判断是否为 benefit 免费额度用尽（4291 / insufficient quota）。
func isCodeArtsBenefitQuotaExhausted(code, msg string) bool {
	return codeartsQuotaExhaustedCodeRe.MatchString(code) ||
		codeartsQuotaExhaustedMsgRe.MatchString(msg)
}

// isCodeArtsCreditExhausted 判断是否为账号积分耗尽（TM.00001050 或中文/英文额度耗尽文案）。
// 排除 benefit 码（优先按 benefit 分类）、4004.200 benefit 缺失及实名认证等非额度文案。
func isCodeArtsCreditExhausted(code, msg string) bool {
	if isCodeArtsBenefitQuotaExhausted(code, msg) {
		return false
	}
	if codeartsHasBusinessCode(code, codeartsCreditExhaustedCode) ||
		codeartsHasBusinessCode(msg, codeartsCreditExhaustedCode) {
		return true
	}
	if strings.Contains(code, codeartsBenefitNotFoundCode) || strings.Contains(msg, codeartsBenefitNotFoundCode) {
		return false
	}
	if codeartsNotQuotaRelatedRe.MatchString(msg) {
		return false
	}
	return codeartsCreditExhaustedMsgRe.MatchString(msg)
}

// isCodeArtsSSEQuotaExhausted reports whether an error code/message means
// "quota exhausted" (either benefit daily quota or account credit exhausted) —
// a DETERMINISTIC failure that should billing-lock key+model until UTC+8
// midnight and rotate accounts.
func isCodeArtsSSEQuotaExhausted(code, msg string) bool {
	return isCodeArtsBenefitQuotaExhausted(code, msg) || isCodeArtsCreditExhausted(code, msg)
}

// codeartsRequestIDSuffix 从响应头提取 x-request-id 并格式化为错误文案尾巴。
func codeartsRequestIDSuffix(resp *http.Response) string {
	if resp == nil || resp.Header == nil {
		return ""
	}
	reqID := strings.TrimSpace(resp.Header.Get("X-Request-Id"))
	if reqID == "" {
		return ""
	}
	return fmt.Sprintf("（x-request-id: %s）", reqID)
}

func codeartsGatewayBusyErr(model, reqIDSuffix string) error {
	return fmt.Errorf("codearts: 上游网关 WAF 拒绝了客户端请求（%s「网络繁忙」，非凭据问题；已发送官方 CodeArts UA，若为瞬时抖动可手动重试，连续失败说明上游策略已变，模型：%s）%s",
		codeartsGatewayBusyCode, model, reqIDSuffix)
}

func codeartsConcurrencyLimitErr(model, reqIDSuffix string) error {
	return fmt.Errorf("codearts: 账号级并发上限已达（%s，单账号最多 3 路并发，非凭据问题；请等 1~2 分钟或切换账号，模型：%s）%s",
		codeartsConcurrencyLimitCode, model, reqIDSuffix)
}

func codeartsTenantNotEnabledErr(model, reqIDSuffix string) error {
	return fmt.Errorf("codearts: 模型未在本租户开通（%s，非凭据问题，重试无效；请改用其它模型或切换已开通账号，模型：%s）%s",
		codeartsTenantNotEnabledCode, model, reqIDSuffix)
}

// isCodeArtsQueueError reports whether an HTTP error body means "queued /
// concurrency limit" (⚠️ 400 only, same as the reference).
func isCodeArtsQueueError(status int, body string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	return strings.Contains(body, "TM.00001041") || codeartsQueueBodyRe.MatchString(body)
}

// isCodeArtsSSEQueueCode reports whether an in-stream error_code means
// "queued / rate limited" (retryable with the same key).
func isCodeArtsSSEQueueCode(code string) bool {
	if code == "TM.00001041" {
		return true
	}
	return codeartsSSEQueueCodeRe.MatchString(code)
}

// codeartsErrorFrame extracts (code, msg) from a CodeArts error frame. A frame
// counts as an error only when `error_code` is non-empty (normal frames carry
// just `{"text": …}`; the terminal frame is `{"text":"[DONE]"}` WITHOUT an
// error_code).
func codeartsErrorFrame(payload string) (code, msg string, ok bool) {
	payload = strings.TrimSpace(payload)
	if payload == "" || !strings.HasPrefix(payload, "{") {
		return "", "", false
	}
	var frame struct {
		ErrorCode string `json:"error_code"`
		ErrorMsg  string `json:"error_msg"`
	}
	if err := json.Unmarshal([]byte(payload), &frame); err != nil {
		return "", "", false
	}
	if frame.ErrorCode == "" {
		return "", "", false
	}
	return frame.ErrorCode, frame.ErrorMsg, true
}

// codeartsInterceptResponse implements proxy.ResponseInterceptor for codearts.
//
// Streaming is the norm here, but the same body shape can arrive on the
// non-stream path, so both are inspected.
func (m *Manager) codeartsInterceptResponse(clientReq *http.Request, resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	queueRetryMs := int64(codeartsQueueErrorDelay / time.Millisecond)
	reqIDSuffix := codeartsRequestIDSuffix(resp)

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		body := string(raw)
		// 额度/积分用尽（不可重试，ref 784210d / TM.00001050）：必须排在排队判据之前。
		if isCodeArtsSSEQuotaExhausted(body, body) {
			_ = resp.Body.Close()
			reason := fmt.Sprintf("codearts: 模型 %s 的免费额度（benefit）已用尽（预计 UTC+8 当日 24:00 重置），可改用其它模型或切换账号%s", upstreamModel, reqIDSuffix)
			if isCodeArtsCreditExhausted(body, body) {
				reason = fmt.Sprintf("codearts: 模型 %s 的账号积分已耗尽（上游 %s），积分需充值或领取活动积分，不会按日自动恢复；可改用其它模型或切换账号%s",
					upstreamModel, codeartsCreditExhaustedCode, reqIDSuffix)
			}
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: reason,
			}
		}
		if isCodeArtsQueueError(resp.StatusCode, body) {
			// 400 形态的排队/并发上限：等 10s 后用同一个 Key 重发（ref 同款；由代理的
			// maxQueueAttempts 兜 30 分钟上限）。
			_ = resp.Body.Close()
			return nil, queueRetryMs, nil
		}
		// 单列三个非凭据业务码（ref llm-adapter.ts 2026-11-05/28）：避免 403 被通用分类当成凭据失效。
		if codeartsHasBusinessCode(body, codeartsGatewayBusyCode) {
			_ = resp.Body.Close()
			return nil, 0, codeartsGatewayBusyErr(upstreamModel, reqIDSuffix)
		}
		if codeartsHasBusinessCode(body, codeartsConcurrencyLimitCode) {
			_ = resp.Body.Close()
			return nil, 0, codeartsConcurrencyLimitErr(upstreamModel, reqIDSuffix)
		}
		if codeartsHasBusinessCode(body, codeartsTenantNotEnabledCode) {
			_ = resp.Body.Close()
			return nil, 0, codeartsTenantNotEnabledErr(upstreamModel, reqIDSuffix)
		}
		// 其它错误原样透传（代理统一分类/展示）—— 必须把已读走的 body 还回去。
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	// 2xx：peek 首个 `data:` 帧（或非 SSE 的整个 JSON 体），检查 error_code。
	peeked, firstLine, _ := peekFirstSSEDataLine(resp.Body)
	payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(firstLine), "data:"))
	if payload == "" && len(peeked) > 0 {
		// 非 SSE（没有 data: 行）：把已读部分当 JSON 体检查。
		payload = strings.TrimSpace(string(peeked))
	}
	if code, msg, ok := codeartsErrorFrame(payload); ok {
		_ = resp.Body.Close()
		// 额度/积分用尽（InferHub.4291.200 / TM.00001050，不可重试）：必须排在排队判据之前。
		if isCodeArtsSSEQuotaExhausted(code, msg) {
			if msg == "" {
				msg = "insufficient quota"
			}
			reason := fmt.Sprintf("codearts: %s %s（模型 %s 免费额度已用尽，预计 UTC+8 当日 24:00 重置）%s", code, msg, upstreamModel, reqIDSuffix)
			if isCodeArtsCreditExhausted(code, msg) {
				reason = fmt.Sprintf("codearts: %s %s（模型 %s 账号积分已耗尽，请充值/领积分或切换账号）%s", code, msg, upstreamModel, reqIDSuffix)
			}
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: reason,
			}
		}
		if isCodeArtsSSEQueueCode(code) {
			return nil, queueRetryMs, nil
		}
		// 该账号没有 benefit 包（积分制账户）：去掉 `maas_type: benefit` 后
		// 同一 Key 重试一次（ref 3bf2be7）。重试循环把「丢弃该头」写进回环标记，
		// augmenter 在下次尝试时跳过它；标记已在 ⇒ 已经试过，按真实失败处理。
		if code == codeartsBenefitNotFoundCode && isCodeArtsBenefitModel(upstreamModel) && retryDropHeaderOf(clientReq) != "maas_type" {
			if msg == "" {
				msg = "no error_msg"
			}
			return nil, 0, &upstreamerr.SameKeyRetryError{
				Header: "maas_type",
				Reason: fmt.Sprintf("codearts: %s %s (retrying without maas_type)%s", code, msg, reqIDSuffix),
			}
		}
		if codeartsHasBusinessCode(code, codeartsGatewayBusyCode) {
			return nil, 0, codeartsGatewayBusyErr(upstreamModel, reqIDSuffix)
		}
		if codeartsHasBusinessCode(code, codeartsTenantNotEnabledCode) {
			return nil, 0, codeartsTenantNotEnabledErr(upstreamModel, reqIDSuffix)
		}
		// 非排队错误（如 `InferHub.4004.200 benefit not found`）：让本次尝试失败，
		// 由代理按错误分类处理（换号/重试/把真实原因报给客户端），而不是返回
		// 一个空回复。
		if msg == "" {
			msg = "no error_msg"
		}
		return nil, 0, fmt.Errorf("codearts: %s %s%s", code, msg, reqIDSuffix)
	}
	// 正常流：把 peek 到的字节原样接回去（一个字节都不能丢）。
	return io.MultiReader(bytes.NewReader(peeked), resp.Body), 0, nil
}
