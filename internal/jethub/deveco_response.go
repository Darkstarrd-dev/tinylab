package jethub

// DevEco 响应侧拦截（ref deveco-adapter.ts 的四种错误形态 + consumeSse 逐帧规则）。
//
// DevEco **几乎不用 HTTP 状态码表达业务失败**，实测形态：
//  1. HTTP 4xx/5xx + {error:{message,type,code,param:{originalMessage}}}；
//  2. HTTP 200 + 裸 {errorCode, errorMsg}（access 失效，errorCode 4016，
//     content-type 是 application/json）；
//  3. HTTP 200 + SSE 帧内 {error:{…}}（新会话限流 / 未知模型 / 参数校验 /
//     多模态不匹配；没有 [DONE]）；
//  4. HTTP 4xx + 顶层 {message}（Java 反序列化报错）。
//
// 形态 3 是「HTTP 200 + 空回复」陷阱的本渠道版本：不拦截就会被当成功空流吞掉
// （用户只看到空回复，没有任何报错）。
//
// ⚠️ 只探视**首帧**：错误帧实测都在流首（内容帧之前）；流中错误（罕见）原样
// 透传给客户端（标准 SSE 透传语义）。
//
// 分类纪律（与代理的轮转语义对齐）：
//   - 认证类（4016 / invalid accessToken / auth 类型）⇒ 错误上抛（代理按凭据
//     失效处理：换号/重登）；
//   - UserSessionLimitExceeded / InvalidModel / 其它 ⇒ 错误上抛（代理通用
//     退避+换号；⚠️ 不按 code "403" 判认证——本上游用 403 承载限流与未知模型）；
//   - 正常 SSE / 正常 JSON ⇒ 字节级还原透传（peek 掉的部分必须还回去）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

var devecoQuotaResetRe = regexp.MustCompile(`(?i)reset\s+at\s+(\d{4})-(\d{1,2})-(\d{1,2})[ T](\d{1,2}):(\d{2})(?::(\d{2}))?`)

// devecoQuotaResetAtMs 从 QuotaExhausted 文案解析 UTC+8 重置时刻（ref d2235d1 / #295）；
// 缺失、非法日期或已过去时兜底到下一个 UTC+8 当日 24:00。
func devecoQuotaResetAtMs(msg string, nowMs int64) int64 {
	fallback := NextUtc8DayStartMs(nowMs)
	m := devecoQuotaResetRe.FindStringSubmatch(msg)
	if len(m) < 6 {
		return fallback
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	sec := 0
	if len(m) >= 7 && m[6] != "" {
		sec, _ = strconv.Atoi(m[6])
	}
	loc := time.FixedZone("UTC+8", 8*3600)
	t := time.Date(year, time.Month(month), day, hour, minute, sec, 0, loc)
	// 防止越界日期滚动（如 2026-02-30 → 2026-03-02）。
	if t.Year() != year || int(t.Month()) != month || t.Day() != day ||
		t.Hour() != hour || t.Minute() != minute || t.Second() != sec {
		return fallback
	}
	utcMs := t.UnixMilli()
	if utcMs <= nowMs {
		return fallback
	}
	return utcMs
}

// devecoInterceptResponse 实现 proxy.ResponseInterceptor 的 DevEco 分支。
func (m *Manager) devecoInterceptResponse(resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil || resp.Body == nil {
		return nil, 0, nil
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isSSE := strings.Contains(ct, "text/event-stream")
	isJSON := strings.Contains(ct, "application/json")

	// 形态 1/2/4：HTTP 错误，或 200 + JSON 业务错误信封。
	if resp.StatusCode >= 400 || (!isSSE && isJSON) {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err == nil && payload != nil {
			if e := devecoClassifyPayload(payload, resp.StatusCode); e != nil {
				_ = resp.Body.Close()
				return nil, 0, m.devecoErrorToProxy(e, upstreamModel)
			}
		}
		// 无错误形态（正常非流式响应等）：还原 body 透传。
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}
	if !isSSE {
		// 其它内容类型：不碰（交给代理常规处理）。
		return nil, 0, nil
	}

	// 形态 3：SSE 首帧探视（跳过空 data 帧/心跳/[DONE]——限流场景实测有空帧）。
	peeked, firstPayload, _ := peekFirstMeaningfulSSEData(resp.Body)
	if firstPayload != "" {
		var frame map[string]any
		if err := json.Unmarshal([]byte(firstPayload), &frame); err == nil && frame != nil {
			if e := devecoClassifyPayload(frame, resp.StatusCode); e != nil {
				_ = resp.Body.Close()
				return nil, 0, m.devecoErrorToProxy(e, upstreamModel)
			}
		}
	}
	// 正常流：peek 掉的字节必须原样还回去（一字节不差）。
	return io.MultiReader(bytes.NewReader(peeked), resp.Body), 0, nil
}

// devecoClassifyPayload 判断报文是否携带 deveco 错误形态并归一。
//
// ⚠️ 200 + JSON 只在带 error / errorCode 键时才算错误（形态 1/2）；顶层
// {message}（形态 4）只在 HTTP >= 400 时才认——正常成功响应可能带 message
// 字段，不能误判。
func devecoClassifyPayload(payload map[string]any, httpStatus int) *DevecoUpstreamError {
	_, hasError := payload["error"]
	_, hasErrorCode := payload["errorCode"]
	if hasError || hasErrorCode || httpStatus >= 400 {
		return devecoNormalizeError(payload, httpStatus)
	}
	return nil
}

// devecoErrorToProxy 把归一错误转成代理可处理的错误（可读文案；认证类补重登
// 提示）。⚠️ 原文经 devecoDescribeBody 合并 originalMessage，用户看到的不是
// 「Request failed. Please switch models and retry」这种无信息量通用话术。
//
// 两型 QUOTA_EXCEEDED 分流（R14, ref d2235d1 / #295）：
//   - QuotaExhausted：账号×模型 free quota 用尽 ⇒ 返回 BillingLockError 写
//     modelRateLimits 并换号；
//   - UserSessionLimitExceeded：新建会话闸 ⇒ 不写 BillingLockError。
func (m *Manager) devecoErrorToProxy(e *DevecoUpstreamError, upstreamModel string) error {
	if e == nil {
		return nil
	}
	msg := e.Message
	if e.Type == "QuotaExhausted" {
		resetAt := devecoQuotaResetAtMs(msg, nowMillis())
		return &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(resetAt),
			Reason: fmt.Sprintf("deveco: 账号免费配额已用尽（模型 %s）：%s", upstreamModel, msg),
		}
	}
	if devecoIsAuthError(e) {
		return fmt.Errorf("deveco: 凭据已失效（%s），请重新登录该账号（模型 %s）", msg, upstreamModel)
	}
	if e.Type == "UserSessionLimitExceeded" {
		// 新会话限流（≈5 次/分钟）：会话池已按 12s 最小间隔节流；仍撞上限时
		// 交给代理通用退避+换号（换到另一账号 = 另一份新会话额度）。
		return fmt.Errorf("deveco: 上游新建会话限流（%s），请稍后重试或切换账号（模型 %s）", msg, upstreamModel)
	}
	if e.Type == "InvalidModel" {
		return fmt.Errorf("deveco: 模型不在当前可用目录（%s）。请检查模型 id 拼写，或在 Free Hub 的 DevEco 面板刷新模型目录后再选", msg)
	}
	return fmt.Errorf("deveco: %s", msg)
}
