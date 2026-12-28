package jethub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// cloneJSONMap deep-copies a JSON value tree (shared with jethub only).
func cloneJSONValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = cloneJSONValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = cloneJSONValue(item)
		}
		return out
	default:
		return v
	}
}

// OpenAI → SOLO body conversion (ref trae.ts transformToSOLOBody, aligned
// with Go bridge payload.go:PrepareBody):
//  1. messages.content string → [{type:"text",text:...}] (arrays pass
//     through — tool history keeps tool_calls);
//  2. stream forced true (non-streaming is aggregated server-side);
//  3. model → config_name + model (dual field), __dev suffix stripped;
//  4. function = the model's channel (a model is CALLABLE ONLY in a channel
//     that lists it — same account, different channel sets);
//  5. tool_choice normalized (none deletes tools; auto/required kept;
//     {type:function} extracts name);
//  6. assistant tool_calls function → function_call (SOLO field name), and
//     ⚠️ assistant messages with content=null but tool_calls must NOT be
//     dropped (the trae silent-failure trap);
//  7. tools[].function.parameters object → JSON string (SOLO requirement).
//  8. session_id 写入请求体（优先调用方已有 > 会话派生 id > 随机 UUID，
//     修复零费率促销模型恒回流内 2001 的问题，对齐 ref trae.ts GitHub #218 ①）。
func transformToSOLOBody(openaiBody map[string]any, channel string, sessionID ...string) (map[string]any, error) {
	if openaiBody == nil {
		return nil, fmt.Errorf("jethub: trae 空 body")
	}
	body := cloneJSONValue(openaiBody).(map[string]any)
	body["stream"] = true
	body["function"] = firstNonEmpty(channel, traeProduct.Function)

	// session_id 优先级：调用方 body 已有 > 传入 sessionID > 随机 UUID。
	// 上游对新用户促销模型校验 body.session_id（头里 Vscode-Sessionid 不起作用），
	// 缺省恒回流内 code=2001 missing new user promo request identity。
	supplied := ""
	if existing, ok := body["session_id"].(string); ok && strings.TrimSpace(existing) != "" {
		supplied = strings.TrimSpace(existing)
	} else if len(sessionID) > 0 && strings.TrimSpace(sessionID[0]) != "" {
		supplied = strings.TrimSpace(sessionID[0])
	}
	if supplied == "" {
		supplied = lobsteraiRandomID()
	}
	body["session_id"] = supplied

	// messages 转换。
	if msgs, ok := body["messages"].([]any); ok {
		out := make([]any, 0, len(msgs))
		for _, msg := range msgs {
			m, ok := msg.(map[string]any)
			if !ok {
				continue
			}
			out = append(out, transformSOLOMessage(m))
		}
		body["messages"] = out
	}

	// model → config_name + model（__dev 后缀剥除）。
	model, _ := body["model"].(string)
	base := model
	if idx := strings.Index(model, "__"); idx >= 0 {
		base = model[:idx]
	}
	configName := firstNonEmpty(base, traeDefaultModel)
	body["config_name"] = configName
	body["model"] = configName

	normalizeTraeToolChoice(body)
	normalizeTraeTools(body)
	return body, nil
}

var traeDefaultModel = "glm-5.2"

// transformSOLOMessage converts one message.
func transformSOLOMessage(msg map[string]any) map[string]any {
	result := cloneJSONValue(msg).(map[string]any)
	if role, _ := result["role"].(string); role == "assistant" {
		if tcs, ok := result["tool_calls"].([]any); ok {
			kept := make([]any, 0, len(tcs))
			for _, tc := range tcs {
				t, ok := tc.(map[string]any)
				if !ok {
					continue
				}
				// function → function_call (SOLO field name).
				if fn, ok := t["function"].(map[string]any); ok {
					t["function_call"] = fn
					delete(t, "function")
				}
				fc, _ := t["function_call"].(map[string]any)
				if fc == nil {
					continue
				}
				name, _ := fc["name"].(string)
				if trimSpaces(name) == "" {
					continue // nameless tool_calls are dropped
				}
				kept = append(kept, t)
			}
			if len(kept) > 0 {
				result["tool_calls"] = kept
			} else {
				delete(result, "tool_calls")
			}
		}
	}
	// content: string → [{type:"text",text}]; arrays pass through (multimodal);
	// null content (tool_calls-only assistant) is skipped — KEPT, not dropped:
	// dropping it makes the model blind to its own calls (trae trap).
	if content, has := result["content"]; has {
		if s, isStr := content.(string); isStr {
			result["content"] = []any{map[string]any{"type": "text", "text": s}}
		}
	}
	return result
}

// normalizeTraeToolChoice converts the OpenAI tool_choice shapes to SOLO.
func normalizeTraeToolChoice(body map[string]any) {
	tc, present := body["tool_choice"]
	if !present {
		return
	}
	suppress := func() {
		delete(body, "tools")
		delete(body, "functions")
	}
	switch v := tc.(type) {
	case string:
		if trimSpaces(strings.ToLower(v)) == "none" {
			delete(body, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ := trimSpaces(strings.ToLower(jsonStringField(v, "type")))
		switch typ {
		case "none":
			delete(body, "tool_choice")
			suppress()
		case "auto", "required":
			body["tool_choice"] = typ
		case "function":
			fn, _ := v["function"].(map[string]any)
			name := ""
			if fn != nil {
				name = jsonStringField(fn, "name")
			}
			if name == "" {
				name = jsonStringField(v, "name")
			}
			if trimSpaces(name) != "" {
				body["tool_choice"] = trimSpaces(name)
			} else {
				body["tool_choice"] = "auto"
			}
		default:
			delete(body, "tool_choice")
		}
	default:
		delete(body, "tool_choice")
	}
}

// normalizeTraeTools 清洗工具参数 JSON Schema 并序列化为 SOLO 要求的 JSON 字符串。
// 复用波次 1 的 sanitizeToolSchema + forceObjectSchema：
//   - 修复缺失 parameters / 缺 type / 非 object 根级触发的流内 4027；
//   - 修复 GitHub #221 根级 authoring 裸属性表被丢弃或拒收的问题。
func normalizeTraeTools(body map[string]any) {
	raw, ok := body["tools"].([]any)
	if !ok || len(raw) == 0 {
		return
	}
	out := make([]any, 0, len(raw))
	for _, item := range raw {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue
		}
		var rawParams map[string]any
		switch p := fn["parameters"].(type) {
		case map[string]any:
			rawParams = p
		case string:
			// 兼容调用方已经把 parameters 预序列化为 JSON 字符串的场景。
			var decoded map[string]any
			if err := json.Unmarshal([]byte(p), &decoded); err == nil && decoded != nil {
				rawParams = decoded
			}
		}
		if rawParams == nil {
			rawParams = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		cleaned, _ := sanitizeToolSchema(rawParams, true)
		cleanedMap, _ := cleaned.(map[string]any)
		forced := forceObjectSchema(cleanedMap)
		if data, err := json.Marshal(forced); err == nil {
			fn["parameters"] = string(data)
		}
		out = append(out, t)
	}
	if len(out) > 0 {
		body["tools"] = out
	} else {
		delete(body, "tools")
	}
}

// --- SOLO → OpenAI SSE 转换（ref parseTraeSSELine / aggregateTraeSSE） ---

// traeSSEEvent is one parsed SOLO event.
type traeSSEEvent struct {
	Event            string
	Response         string
	ReasoningContent string
	ToolCalls        []any
	Usage            map[string]any
	FinishReason     string
	ErrorCode        float64
	ErrorMessage     string
}

// parseTraeSSELine parses one SOLO event (event: X / data: {json}).
func parseTraeSSELine(eventName, dataLine string) *traeSSEEvent {
	event := trimSpaces(eventName)
	ev := &traeSSEEvent{Event: event}
	if dataLine == "" {
		return ev
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(dataLine), &raw); err != nil {
		return ev
	}
	switch event {
	case "output":
		// ⚠️ 模型正文与思考增量包含合法空格/换行/制表符，必须保留原始字符串，
		// 绝不可过 jsonStringField/stripControlChars（否则英文空格与代码换行被吞）。
		if s, ok := raw["response"].(string); ok {
			ev.Response = s
		}
		if s, ok := raw["reasoning_content"].(string); ok {
			ev.ReasoningContent = s
		}
		if calls, ok := raw["tool_calls"].([]any); ok && len(calls) > 0 {
			ev.ToolCalls = normalizeTraeToolCallsWire(calls)
		}
	case "token_usage":
		ev.Usage = raw
	case "done":
		ev.FinishReason = jsonStringField(raw, "finish_reason")
	case "error":
		ev.ErrorCode = jsonNumberField(raw, "code")
		ev.ErrorMessage = jsonStringField(raw, "message")
	}
	return ev
}

// normalizeTraeToolCallsWire maps function_call → function and strips SOLO
// exclusive fields (namespace/partial_arguments) — the reverse of the request
// transform (Go solosse.go:277-279).
func normalizeTraeToolCallsWire(calls []any) []any {
	out := make([]any, 0, len(calls))
	for _, call := range calls {
		c, ok := call.(map[string]any)
		if !ok {
			out = append(out, call)
			continue
		}
		c = cloneJSONValue(c).(map[string]any)
		if fc, ok := c["function_call"].(map[string]any); ok {
			c["function"] = fc
			delete(c, "function_call")
		}
		if fn, ok := c["function"].(map[string]any); ok {
			delete(fn, "namespace")
			delete(fn, "partial_arguments")
		}
		out = append(out, c)
	}
	return out
}

// traeAggregated aggregates a full SOLO SSE stream (non-streaming mode).
type traeAggregated struct {
	Content          string
	ReasoningContent string
	ToolCalls        []any
	FinishReason     string
	Usage            map[string]any
	ErrCode          float64
	ErrMsg           string
	HasError         bool
}

// aggregateTraeSSE parses an SSE line series into one OpenAI-shaped result.
func aggregateTraeSSE(lines []string) *traeAggregated {
	result := &traeAggregated{FinishReason: "stop"}
	var curEvent, curData string
	flush := func() {
		if curEvent == "" && curData == "" {
			return
		}
		ev := parseTraeSSELine(curEvent, curData)
		curEvent, curData = "", ""
		if ev == nil {
			return
		}
		switch ev.Event {
		case "output":
			result.Content += ev.Response
			result.ReasoningContent += ev.ReasoningContent
			result.ToolCalls = append(result.ToolCalls, ev.ToolCalls...)
		case "token_usage":
			result.Usage = ev.Usage
		case "done":
			if ev.FinishReason != "" {
				result.FinishReason = ev.FinishReason
			}
		case "error":
			result.ErrCode = ev.ErrorCode
			result.ErrMsg = ev.ErrorMessage
			result.HasError = true
		}
	}
	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r\n")
		switch {
		case line == "":
			flush()
			curEvent, curData = "", ""
		case strings.HasPrefix(line, "event:"):
			curEvent = trimSpaces(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			curData += strings.TrimSpace(line[len("data:"):])
		}
	}
	flush()
	return result
}

// --- TRAE 响应拦截器（SOLO SSE → OpenAI SSE / 非流式聚合 / 流内错误分类） ---

// traeRewriteAsClientError 将流内确定性业务错改写为 HTTP 400 OpenAI 错误信封，
// 令代理直接透传给客户端：不重试、不冷却 Key、不切号。
func traeRewriteAsClientError(resp *http.Response, message, errType string, code int) {
	resp.StatusCode = http.StatusBadRequest
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	})
	if err != nil {
		return
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
}

// traeClassifyStreamError 对 SOLO 流内 event:error 做结构化分类：
//   - 4001（通道/模型不匹配）与 4027（参数 schema 错）⇒ 确定性 400（不可重试）；
//   - 4006 / 1005 / 4008（额度/权益耗尽）⇒ BillingLockError（锁至 UTC+8 次日 00:00 并切号）；
//   - 其余 ⇒ 透出真实错误码与文案。
func traeClassifyStreamError(resp *http.Response, code float64, msg, upstreamModel string) (io.Reader, int64, error) {
	intCode := int(code)
	base := fmt.Sprintf("trae: %s (code=%d)", firstNonEmpty(strings.TrimSpace(msg), "上游流内错误"), intCode)
	switch intCode {
	case 4001:
		detail := fmt.Sprintf("%s —— 模型「%s」与通道不匹配或不可调用，请切换其它模型", base, firstNonEmpty(upstreamModel, "unknown"))
		traeRewriteAsClientError(resp, detail, "trae_model_error", intCode)
		return nil, 0, nil
	case 4027:
		detail := fmt.Sprintf("%s —— 请求参数或工具 Schema 不符合上游要求", base)
		traeRewriteAsClientError(resp, detail, "invalid_request_error", intCode)
		return nil, 0, nil
	case 4000105:
		// R14 (GitHub #298): 同一 session_id 第 4 轮起无状态轮次耗尽，属确定性错误，不可重试 5 次。
		detail := fmt.Sprintf("%s —— 会话轮次已达上限，请重试以自动分配新 session_id", base)
		traeRewriteAsClientError(resp, detail, "invalid_request_error", intCode)
		return nil, 0, nil
	case 4006, 1005, 4008:
		_ = resp.Body.Close()
		return nil, 0, &upstreamerr.BillingLockError{
			Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
			Reason: fmt.Sprintf("%s —— 额度/权益受限（锁至 UTC+8 次日 00:00 后切号）", base),
		}
	default:
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("%s", base)
	}
}

// traeUsageToOpenAI 将 SOLO token_usage 字段转换为标准 OpenAI usage 对象。
func traeUsageToOpenAI(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	prompt := firstNonEmptyFloat(jsonNumberField(raw, "prompt_tokens"), jsonNumberField(raw, "input_tokens"))
	completion := firstNonEmptyFloat(jsonNumberField(raw, "completion_tokens"), jsonNumberField(raw, "output_tokens"))
	total := jsonNumberField(raw, "total_tokens")
	if total <= 0 {
		total = prompt + completion
	}
	if prompt == 0 && completion == 0 && total == 0 {
		return nil
	}
	return map[string]any{
		"prompt_tokens":     int64(prompt),
		"completion_tokens": int64(completion),
		"total_tokens":      int64(total),
	}
}

// traeIsHTTPQuotaError 判断 HTTP >= 400 响应体是否命中 TRAE 额度/权益耗尽。
func traeIsHTTPQuotaError(body string) bool {
	if body == "" {
		return false
	}
	lower := strings.ToLower(body)
	if (strings.Contains(body, `"code":1005`) || strings.Contains(body, "1005")) && strings.Contains(lower, "plan") {
		return true
	}
	for _, marker := range []string{`"code":4008`, "4008", "exceeded the quota"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// traeIsPlanLimitBody 判断 HTTP >= 400 响应体是否为**结构化 1005 套餐拒绝**
// （ref 0e27657）。
//
// ⚠️ 只认 JSON 顶层数值 `code === 1005`，**不碰** traeIsHTTPQuotaError 的
// 文案表——那张表刻意要求「1005 + plan 关键词」（裸文本 1005 可能是正文里
// 偶然出现的数字），已有用例锁死。这里的响应体是上游 JSON，`code` 明确是
// 枚举码，与流内 event:error 的 code 同源，故不受文案表限制。
//
// 识别意义：套餐拒绝是**账号×模型**级事实（该账号的套餐不含该模型），
// 必须走 BillingLockError（锁账号×模型至 UTC+8 次日 + 换号）；若漏识别而
// 落进通用 4xx/429 分类，会把整池账号逐个误标冷却（「误标全池故障」）。
func traeIsPlanLimitBody(body string) bool {
	if body == "" {
		return false
	}
	var parsed any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return false
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return false // 数组 / 标量不算
	}
	code, ok := obj["code"].(float64)
	return ok && code == 1005
}

// traePeekFirstMeaningfulEvent 读取 SOLO SSE 流直到遇到首条有意义事件
// （error / output / token_usage / done），返回全部已消费字节以便回放。
func traePeekFirstMeaningfulEvent(src io.Reader) (peeked []byte, first *traeSSEEvent, err error) {
	var acc []byte
	scanned := 0
	var curEvent, curData string
	buf := make([]byte, 8192)

	checkFlush := func() *traeSSEEvent {
		if curEvent == "" && curData == "" {
			return nil
		}
		ev := parseTraeSSELine(curEvent, curData)
		curEvent, curData = "", ""
		if ev == nil {
			return nil
		}
		switch ev.Event {
		case "error", "output", "thought", "message", "tool_call", "token_usage", "done", "turn_completion", "chat_done":
			return ev
		}
		return nil
	}

	for {
		for {
			idx := bytes.IndexByte(acc[scanned:], '\n')
			if idx < 0 {
				break
			}
			end := scanned + idx
			line := strings.TrimSuffix(string(acc[scanned:end]), "\r")
			scanned = end + 1
			switch {
			case line == "":
				if ev := checkFlush(); ev != nil {
					return acc, ev, nil
				}
			case strings.HasPrefix(line, "event:"):
				curEvent = trimSpaces(line[len("event:"):])
			case strings.HasPrefix(line, "data:"):
				curData += strings.TrimSpace(line[len("data:"):])
			}
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			if len(acc) > 1<<20 {
				return acc, nil, nil
			}
			continue
		}
		if readErr != nil {
			if ev := checkFlush(); ev != nil {
				return acc, ev, nil
			}
			return acc, nil, readErr
		}
	}
}

// traeInterceptResponse 是 TRAE 响应侧拦截器（供 Manager.InterceptResponse 分发）：
//   - HTTP >= 400：识别额度/权益耗尽返回 BillingLockError，其余归还 resp.Body 交通用分类；
//   - HTTP 200 流式：peek 首帧拦截流内 event:error，正常流转换 SOLO SSE → 标准 OpenAI SSE chunk + [DONE]；
//   - HTTP 200 非流式：调用 aggregateTraeSSE 聚合为标准 chat.completion JSON（清 Content-Length）。
func (m *Manager) traeInterceptResponse(resp *http.Response, upstreamModel string, isStream bool) (io.Reader, int64, error) {
	if resp == nil {
		return nil, 0, nil
	}
	if resp.StatusCode >= 400 {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, 0, nil
		}
		rawBody := string(raw)
		// R14 (GitHub #292 / #303 / #329): HTTP 403 JSON access_rejected 端点准入拒绝优先拦截：
		// 快速失败、不刷新 token、不换号、不写冷却；改写为 422（或 [U001] 上下文超限 413）直接返回客户端。
		if isTraeEndpointRejection(resp.StatusCode, rawBody) {
			_ = resp.Body.Close()
			if strings.Contains(rawBody, "[U001]") {
				est := 0
				if resp.Request != nil {
					est = traeMessageTokensFromCtx(resp.Request.Context())
				}
				if est >= traeU001ContextThreshold {
					detail := fmt.Sprintf("trae: 请求输入可能超过端点上下文窗口（估算 %d token，HTTP 403 %s），请压缩对话或开启新会话", est, strings.TrimSpace(rawBody))
					traeRewriteAsClientError(resp, detail, "context_length_exceeded", 413)
					resp.StatusCode = http.StatusRequestEntityTooLarge
					return nil, 0, nil
				}
			}
			detail := fmt.Sprintf("trae: 上游端点准入拒绝（模型 %s，HTTP 403 %s），与凭据无关，请更换账号或稍后重试", firstNonEmpty(upstreamModel, "unknown"), strings.TrimSpace(rawBody))
			traeRewriteAsClientError(resp, detail, "trae_access_rejected", 403)
			resp.StatusCode = http.StatusUnprocessableEntity
			return nil, 0, nil
		}
		// 结构化 1005（套餐拒绝）优先于文案表：{"code":1005} 不带 plan 关键词
		// 也算（ref 0e27657）；两者都命中时行为一致（同一 BillingLockError）。
		if traeIsPlanLimitBody(rawBody) || traeIsHTTPQuotaError(rawBody) {
			_ = resp.Body.Close()
			reason := fmt.Sprintf("trae: 模型 %s 额度/权益不足（HTTP %d）→ 标记至 UTC+8 次日 00:00 并切号", firstNonEmpty(upstreamModel, "unknown"), resp.StatusCode)
			if traeIsPlanLimitBody(rawBody) {
				reason = fmt.Sprintf("trae: 账号套餐不含模型 %s（1005，HTTP %d）→ 标记至 UTC+8 次日 00:00 并切号", firstNonEmpty(upstreamModel, "unknown"), resp.StatusCode)
			}
			return nil, 0, &upstreamerr.BillingLockError{
				Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
				Reason: reason,
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return nil, 0, nil
	}

	model := firstNonEmpty(upstreamModel, traeDefaultModel)
	if !isStream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if err != nil {
			return nil, 0, fmt.Errorf("trae: 读取上游非流式响应失败：%w", err)
		}
		lines := strings.Split(string(raw), "\n")
		agg := aggregateTraeSSE(lines)
		if agg.HasError {
			return traeClassifyStreamError(resp, agg.ErrCode, agg.ErrMsg, model)
		}
		msg := map[string]any{
			"role":    "assistant",
			"content": agg.Content,
		}
		if agg.Content == "" && len(agg.ToolCalls) > 0 {
			msg["content"] = nil
		}
		if agg.ReasoningContent != "" {
			msg["reasoning_content"] = agg.ReasoningContent
		}
		if len(agg.ToolCalls) > 0 {
			msg["tool_calls"] = agg.ToolCalls
		}
		finishReason := firstNonEmpty(agg.FinishReason, "stop")
		if len(agg.ToolCalls) > 0 && finishReason == "stop" {
			finishReason = "tool_calls"
		}
		payload := map[string]any{
			"id":      "chatcmpl-" + lobsteraiRandomID(),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   model,
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       msg,
					"finish_reason": finishReason,
				},
			},
		}
		if usage := traeUsageToOpenAI(agg.Usage); usage != nil {
			payload["usage"] = usage
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, fmt.Errorf("trae: 组装非流式响应失败：%w", err)
		}
		resp.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		return bytes.NewReader(encoded), 0, nil
	}

	// 流式模式：先 peek 首条有意义事件，在尚未向客户端发字前拦截流内 event:error。
	peeked, first, perr := traePeekFirstMeaningfulEvent(resp.Body)
	if first != nil && first.Event == "error" {
		return traeClassifyStreamError(resp, first.ErrorCode, first.ErrorMessage, model)
	}
	_ = perr // EOF 交由转换 reader 自然收尾
	src := io.MultiReader(bytes.NewReader(peeked), resp.Body)
	resp.Header.Set("Content-Type", "text/event-stream; charset=utf-8")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	if traeIsAgentTaskEnabled() {
		return newTraeAgentTaskSSEReader(src, model), 0, nil
	}
	return newTraeOpenAISSEReader(src, model), 0, nil
}

// traeOpenAISSEReader 将 SOLO 自定义 SSE 事件流实时转换为标准 OpenAI SSE chunk 流。
type traeOpenAISSEReader struct {
	scanner     *bufio.Scanner
	id          string
	model       string
	created     int64
	buf         bytes.Buffer
	curEvent    string
	curData     string
	sentRole    bool
	sawToolCall bool
	doneEmitted bool
	usage       map[string]any
	eof         bool
}

func newTraeOpenAISSEReader(src io.Reader, model string) *traeOpenAISSEReader {
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	return &traeOpenAISSEReader{
		scanner: sc,
		id:      "chatcmpl-" + lobsteraiRandomID(),
		model:   model,
		created: time.Now().Unix(),
	}
}

func (r *traeOpenAISSEReader) Read(p []byte) (int, error) {
	for r.buf.Len() == 0 {
		if r.eof {
			return 0, io.EOF
		}
		if !r.scanner.Scan() {
			r.flushEvent()
			if !r.doneEmitted {
				r.emitDone("stop")
			}
			r.eof = true
			if r.buf.Len() == 0 {
				if err := r.scanner.Err(); err != nil {
					return 0, err
				}
				return 0, io.EOF
			}
			break
		}
		line := strings.TrimRight(r.scanner.Text(), "\r\n")
		switch {
		case line == "":
			r.flushEvent()
		case strings.HasPrefix(line, "event:"):
			r.curEvent = trimSpaces(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			r.curData += strings.TrimSpace(line[len("data:"):])
		}
	}
	return r.buf.Read(p)
}

func (r *traeOpenAISSEReader) flushEvent() {
	if r.curEvent == "" && r.curData == "" {
		return
	}
	ev := parseTraeSSELine(r.curEvent, r.curData)
	r.curEvent, r.curData = "", ""
	if ev == nil {
		return
	}
	switch ev.Event {
	case "output":
		delta := map[string]any{}
		if !r.sentRole {
			delta["role"] = "assistant"
			r.sentRole = true
		}
		if ev.Response != "" {
			delta["content"] = ev.Response
		}
		if ev.ReasoningContent != "" {
			delta["reasoning_content"] = ev.ReasoningContent
		}
		if len(ev.ToolCalls) > 0 {
			r.sawToolCall = true
			delta["tool_calls"] = ev.ToolCalls
		}
		if len(delta) == 0 {
			return
		}
		r.writeChunk(delta, nil, nil)
	case "token_usage":
		if u := traeUsageToOpenAI(ev.Usage); u != nil {
			r.usage = u
		}
	case "done":
		if !r.doneEmitted {
			finish := firstNonEmpty(ev.FinishReason, "stop")
			if r.sawToolCall && finish == "stop" {
				finish = "tool_calls"
			}
			r.emitDone(finish)
		}
	case "error":
		// 流中途报错（极少数情况未在首帧触发）：透出错误信息并收尾，不静默吞掉。
		if !r.doneEmitted {
			errChunk := map[string]any{
				"error": map[string]any{
					"message": fmt.Sprintf("trae: %s (code=%d)", firstNonEmpty(ev.ErrorMessage, "流内错误"), int(ev.ErrorCode)),
					"type":    "trae_stream_error",
					"code":    int(ev.ErrorCode),
				},
			}
			if raw, err := json.Marshal(errChunk); err == nil {
				r.buf.WriteString("data: ")
				r.buf.Write(raw)
				r.buf.WriteString("\n\n")
			}
			r.buf.WriteString("data: [DONE]\n\n")
			r.doneEmitted = true
		}
	}
}

func (r *traeOpenAISSEReader) emitDone(finishReason string) {
	r.doneEmitted = true
	r.writeChunk(map[string]any{}, finishReason, r.usage)
	r.buf.WriteString("data: [DONE]\n\n")
}

func (r *traeOpenAISSEReader) writeChunk(delta map[string]any, finishReason any, usage map[string]any) {
	chunk := map[string]any{
		"id":      r.id,
		"object":  "chat.completion.chunk",
		"created": r.created,
		"model":   r.model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finishReason,
			},
		},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	if raw, err := json.Marshal(chunk); err == nil {
		r.buf.WriteString("data: ")
		r.buf.Write(raw)
		r.buf.WriteString("\n\n")
	}
}
