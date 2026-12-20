package jethub

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// Qoder queue/billing error parsing — 1:1 from ref model-queue.ts. Shared by
// the HTTP 403 branch and the SSE in-stream frame branch (ONE implementation,
// two call sites — forking them is how the SSE channel got missed the first
// time).

// QueueBusinessCode = 10605 (client mRA) → model_queued; 110 = billing
// daily count exceeded → NOT retryable.
const (
	QueueBusinessCode   = "10605"
	BillingBusinessCode = "110"
	// QueueMinDelayMS 为服务端返回 0ms 排队延迟时的最小安全退避间隔，避免 0ms 忙重试烧光配额。
	QueueMinDelayMS = 500
	// QueueFallbackDelayMS 是上游**一个延迟字段都没给**时的兜底单次等待（ms）。
	//
	// ⚠️ 这里曾经是「单次等待封顶 QueueMaxDelayMS = 10s」—— 已删除
	// （ref dd297ab，用户原话「排队不能马上失败，要等」）：上游 10605 报文
	// 建议等 60s 时被切成 6 轮 10s 重发，而每轮重发在服务端眼里都是
	// **重新排队** ⇒ 越等越排不上。现在单次等待 = 上游说的值（只受代理侧
	// 排队总预算 maxQueueWaitMS 约束），本常量只在报文里连延迟字段都没有
	// 时兜底（10s：既不像 1s 那样把机会烧成忙重试，也不至于一次吃掉大半预算）。
	QueueFallbackDelayMS = 10_000
	// QueueMaxAttempts: 180 × 10s = 30 minutes (CodeArts convention).
	QueueMaxAttempts = 180
	// QoderBillingUTCOffset: billing day boundary is FIXED UTC+8 (the server
	// settles daily counts in UTC+8 — the daily campaign description says so
	// verbatim). Local timezone would compute a wrong unlock moment.
	QoderBillingUTCOffsetMS = 8 * 3_600_000
	// Day length.
	qoderDayMS = 86_400_000
)

// QueueInfo is the parsed queue error payload (client PJa trimmed).
type QueueInfo struct {
	IsQueued          *bool
	ModelKey          string
	QueueType         string
	ServiceAvailable  *bool
	QueueCount        int64
	RetryAfterSeconds int64
	WaitTime          int64
	RetryAfterMs      int64 // retry_after_ms / retryAfterMs (ms-first priority)
	HasDelay          bool
	// HasRetryAfterSeconds 区分「显式 0」与「字段缺失」（Go int64 零值无法
	// 自辨）：显式 0 → 抬到 QueueMinDelayMS；缺失 → 调用方走
	// QueueFallbackDelayMS。
	HasRetryAfterSeconds bool
}

// IsBillingBusinessCode: string or number encoding (110 / 112).
func IsBillingBusinessCode(code any) bool {
	if s, ok := code.(string); ok {
		return s == BillingBusinessCode || s == "112"
	}
	if f, ok := code.(float64); ok {
		return f == 110 || f == 112
	}
	return false
}

// LooksLikeBillingError: TEXT fallback for the billing code (the code value
// is NOT hardcoded client-side — the server can change it). ⚠️ Keywords are
// deliberately NARROW: balance/quota catch-alls would misfire on ordinary
// model prose discussing balances.
var billingErrorRe = regexp.MustCompile(`(?i)billing\s+daily\s+count\s+exceeded|daily\s+count\s+exceeded|billing_error|"pricingUrl"\s*:`)

func LooksLikeBillingError(text string) bool { return billingErrorRe.MatchString(text) }

// NextUtc8DayStartMs computes "UTC+8 today 24:00" as a UTC ms timestamp
// (strictly > nowMs). Arithmetic only — Date.setHours operates in the LOCAL
// timezone and is wrong on non-UTC+8 machines.
func NextUtc8DayStartMs(nowMs int64) int64 {
	shifted := nowMs + QoderBillingUTCOffsetMS
	msIntoDay := ((shifted % qoderDayMS) + qoderDayMS) % qoderDayMS
	return nowMs + (qoderDayMS - msIntoDay)
}

// isQueueBusinessCode: string or number.
func isQueueBusinessCode(code any) bool {
	if s, ok := code.(string); ok {
		return s == QueueBusinessCode
	}
	if f, ok := code.(float64); ok {
		return f == 10605
	}
	return false
}

// ParseQueueError extracts queue info from a response body / error-frame
// message. ⚠️ BOTH input shapes must be supported:
//  1. outer envelope {"code":"10605","message":"{…}"} — HTTP 403 branch;
//  2. inner message {"isQueued":true,…} — SSE frame data.message (NO code!).
//
// Requiring the code would silently disable shape 2 (the first fix's
// regression — the sleep probe showed 0 waits). Judgement: code hit OR
// queue-marker fields present. ⚠️ isQueued===true must NOT be required:
// transient queueing measures isQueued:false, serviceAvailable:true,
// retryAfterSeconds:2 (the "one retry suffices" report) — requiring true
// falls back to the 1s default instead of the server's 2s.
func ParseQueueError(body any) *QueueInfo {
	var root any = body
	if s, ok := body.(string); ok {
		if err := json.Unmarshal([]byte(s), &root); err != nil {
			return nil
		}
	}
	// Breadth-first expansion over data/result/message/body (client lFc keys);
	// STRING values get a JSON.parse retry (the message-is-a-JSON-string trap).
	// ⚠️ No cycle dedupe needed: every node came from json.Unmarshal (acyclic
	// by construction); a depth cap alone bounds the walk.
	var queue []any
	queue = append(queue, root)
	var nodes []map[string]any
	for len(queue) > 0 && len(nodes) < 64 {
		node := queue[0]
		queue = queue[1:]
		if node == nil {
			continue
		}
		record, ok := node.(map[string]any)
		if !ok {
			continue
		}
		nodes = append(nodes, record)
		for _, key := range []string{"data", "result", "message", "body"} {
			value, present := record[key]
			if !present || value == nil {
				continue
			}
			switch v := value.(type) {
			case map[string]any, []any:
				queue = append(queue, v)
			case string:
				if v != "" {
					var inner any
					if json.Unmarshal([]byte(v), &inner) == nil {
						queue = append(queue, inner)
					}
				}
			}
		}
	}
	// First node carrying a queue marker.
	var info map[string]any
	for _, n := range nodes {
		if _, has := n["isQueued"]; has {
			info = n
			break
		}
		if _, has := n["serviceAvailable"]; has {
			info = n
			break
		}
	}
	if info == nil {
		return nil
	}
	codeHit := false
	for _, n := range nodes {
		if isQueueBusinessCode(n["code"]) {
			codeHit = true
			break
		}
	}
	if !codeHit {
		if _, has := info["isQueued"]; !has {
			return nil
		}
	}
	out := &QueueInfo{}
	if b, ok := info["isQueued"].(bool); ok {
		out.IsQueued = &b
	}
	out.ModelKey = jsonStringField(info, "modelKey")
	out.QueueType = jsonStringField(info, "queueType")
	if b, ok := info["serviceAvailable"].(bool); ok {
		out.ServiceAvailable = &b
	}
	for _, key := range []string{"queueCount", "retryAfterSeconds", "waitTime", "retry_after_ms", "retryAfterMs"} {
		if f, ok := info[key].(float64); ok && !isInf(f) {
			v := int64(f)
			switch key {
			case "queueCount":
				out.QueueCount = v
			case "retryAfterSeconds":
				out.RetryAfterSeconds = v
				out.HasRetryAfterSeconds = true
			case "waitTime":
				out.WaitTime = v
			case "retry_after_ms", "retryAfterMs":
				if !out.HasDelay {
					out.RetryAfterMs = v
					out.HasDelay = true
				}
			}
		}
	}
	return out
}

func isInf(f float64) bool { return f != f || f > 1e308 || f < -1e308 }

// QueueDelayMS computes the wait for one queue round (ms); nil ⇒ caller
// fallback. Priority: retry_after_ms → retryAfterMs → retryAfterSeconds×1000.
//
// ⚠️ **原样返回，不封顶**（ref dd297ab）：旧实现在这里 clamp 到 10s，把上游
// 「等 60 秒」压成 10 秒 ⇒ 一个队列被切成 6 次重发，每次重发都可能重新排到
// 队尾。**封顶必须留给「总预算」去管**（proxy 侧 maxQueueWaitMS），不能在
// 这里把上游的建议改小。
//
// ⚠️ **非法值一律忽略而不是当 0**：当 0 会变成「立即重试」的忙循环，把机会
// 瞬间烧掉。服务端**明确**返回 0 时抬升至 QueueMinDelayMS（500ms）避免 0ms
// 忙重试；**字段缺失**（ok=false）由调用方走 QueueFallbackDelayMS。
func QueueDelayMS(info *QueueInfo) (int64, bool) {
	if info == nil {
		return 0, false
	}
	var raw int64 = -1
	if info.HasDelay && info.RetryAfterMs >= 0 {
		raw = info.RetryAfterMs
	} else if info.HasRetryAfterSeconds && info.RetryAfterSeconds >= 0 {
		raw = info.RetryAfterSeconds * 1000
	}
	if raw < 0 {
		return 0, false
	}
	if raw == 0 {
		raw = QueueMinDelayMS
	}
	return raw, true
}

// fmtQueueCode renders a business code for error suffixes.
func fmtQueueCode(code any) string {
	switch v := code.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

// unused guard.
var _ = fmt.Sprintf
