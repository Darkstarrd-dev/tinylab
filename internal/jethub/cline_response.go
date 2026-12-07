package jethub

// Cline 响应侧拦截器（ref src/cline-rate-limit.ts）。
//
// 真实背景：Cline 免费模型日额度用尽时返回 HTTP 429 但**不带 Retry-After 头**，
// 等待时长藏在英文文案里（如 `Try again in 19h 39m`，业务码 `INFERENCE_CAP_ERROR`）。
// 通用 429 处理看不懂该句式，只能按短退避反复撞墙；此处解析精确解禁时刻并
// 返回 `upstreamerr.BillingLockError{Until}`，让轮询器精准锁定该 key+model 并切号。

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

var (
	// clineWaitPatternRe 提取 `Try again in <duration>` 子句（截断到句号/分号/换行）。
	clineWaitPatternRe = regexp.MustCompile(`(?i)try again in\s+([^.;\n]*)`)
	// clineDurationTokenRe 匹配 19h / 39m / 45s / 1 hour / 5 minutes 等时长片段；
	// 末尾词边界 \b 防止 `minutes` 中的 `m` 重复匹配。
	clineDurationTokenRe = regexp.MustCompile(`(?i)(\d+)\s*(hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b`)
)

var clineDailyFreeMarkers = []string{
	"daily free limit",
	"free daily limit",
	"daily limit reached",
}

type clineRateLimitHint struct {
	HasWait   bool
	WaitMs    int64
	DailyFree bool
	Code      string
	Message   string
}

// readClineErrorBody 兼容三种外壳：{error:{code,message}}、{error:"..."}、
// {message/msg:"..."} 与纯文本/HTML。
func readClineErrorBody(body string) (message, code string) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", ""
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc == nil {
		return trimmed, ""
	}
	if rawErr, exists := doc["error"]; exists && rawErr != nil {
		switch e := rawErr.(type) {
		case string:
			if s := strings.TrimSpace(e); s != "" {
				return s, ""
			}
		case map[string]any:
			msg := strings.TrimSpace(jsonStringField(e, "message"))
			c := strings.TrimSpace(jsonStringField(e, "code"))
			if msg != "" || c != "" {
				return msg, c
			}
		}
	}
	for _, k := range []string{"message", "msg"} {
		if s := strings.TrimSpace(jsonStringField(doc, k)); s != "" {
			return s, ""
		}
	}
	return "", ""
}

// parseClineWaitMs 将 `19h 39m 10s` 等时长文本累加为毫秒；无匹配时返回 (0, false)。
func parseClineWaitMs(text string) (int64, bool) {
	matches := clineDurationTokenRe.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return 0, false
	}
	var totalMs int64
	matched := false
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		val, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || val < 0 {
			continue
		}
		unit := strings.ToLower(m[2])
		var scale int64
		switch {
		case strings.HasPrefix(unit, "h"):
			scale = 3_600_000
		case strings.HasPrefix(unit, "m"):
			scale = 60_000
		default:
			scale = 1_000
		}
		totalMs += val * scale
		matched = true
	}
	return totalMs, matched
}

// parseClineRateLimitHint 解析 429 响应体的等待时长、业务码与日限额语义。
func parseClineRateLimitHint(body string) clineRateLimitHint {
	msg, code := readClineErrorBody(body)
	var waitMs int64
	hasWait := false
	if sub := clineWaitPatternRe.FindStringSubmatch(msg); len(sub) >= 2 {
		waitMs, hasWait = parseClineWaitMs(sub[1])
	}
	lower := strings.ToLower(msg)
	dailyFree := false
	for _, marker := range clineDailyFreeMarkers {
		if strings.Contains(lower, marker) {
			dailyFree = true
			break
		}
	}
	return clineRateLimitHint{
		HasWait:   hasWait,
		WaitMs:    waitMs,
		DailyFree: dailyFree,
		Code:      code,
		Message:   msg,
	}
}

// parseRetryAfterUntil 解析标准 Retry-After 响应头（秒数或 HTTP 日期）。
func parseRetryAfterUntil(headerVal string, now time.Time) (time.Time, bool) {
	val := strings.TrimSpace(headerVal)
	if val == "" {
		return time.Time{}, false
	}
	if secs, err := strconv.ParseInt(val, 10, 64); err == nil && secs >= 0 {
		return now.Add(time.Duration(secs) * time.Second), true
	}
	if t, err := http.ParseTime(val); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// clineInterceptResponse 是 Cline 响应侧拦截器（供 Manager.InterceptResponse 分发）：
// 仅在 HTTP 429 时解析 `Try again in Xh Ym` / `INFERENCE_CAP_ERROR` / 日免费额度耗尽，
// 精确计算解禁时刻返回 BillingLockError；未命中时把正文还回 resp.Body 交给通用分类。
func (m *Manager) clineInterceptResponse(resp *http.Response, upstreamModel string) (io.Reader, int64, error) {
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		return nil, 0, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, 0, nil
	}
	hint := parseClineRateLimitHint(string(raw))
	matched := hint.HasWait || strings.EqualFold(hint.Code, "INFERENCE_CAP_ERROR") || hint.DailyFree
	if !matched {
		// 非 Cline 专属限额报文：把正文还回 resp.Body，交给代理通用 429 处理。
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	now := time.Now()
	var until time.Time
	if ra, ok := parseRetryAfterUntil(resp.Header.Get("Retry-After"), now); ok {
		until = ra
	} else if hint.HasWait {
		until = now.Add(time.Duration(hint.WaitMs) * time.Millisecond)
	} else {
		until = time.UnixMilli(NextUtc8DayStartMs(now.UnixMilli()))
	}

	_ = resp.Body.Close()
	model := firstNonEmpty(upstreamModel, "cline")
	reason := fmt.Sprintf("cline: 模型 %s 触发免费/推理上限（429 %s），预计 %s 解禁",
		model, firstNonEmpty(hint.Code, "RATE_LIMIT"), until.Format(time.RFC3339))
	if hint.Message != "" {
		reason = fmt.Sprintf("cline: %s（预计 %s 解禁）", hint.Message, until.Format(time.RFC3339))
	}
	return nil, 0, &upstreamerr.BillingLockError{
		Until:  until,
		Reason: reason,
	}
}
