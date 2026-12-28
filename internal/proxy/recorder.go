package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/tinylab/tinylab/internal/logredact"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

var (
	dataURLImageRegex = regexp.MustCompile(`data:image/[a-zA-Z0-9+.-]+;base64,[A-Za-z0-9+/=]{100,}`)
	b64JSONRegex      = regexp.MustCompile(`"b64_json"\s*:\s*"[A-Za-z0-9+/=]{100,}"`)
)

func maskBase64Images(data []byte) []byte {
	if len(data) < 120 {
		return data
	}
	if !bytes.Contains(data, []byte("base64")) && !bytes.Contains(data, []byte("b64_json")) {
		return data
	}
	data = dataURLImageRegex.ReplaceAllFunc(data, func(m []byte) []byte {
		idx := bytes.Index(m, []byte(";base64,"))
		if idx == -1 {
			return m
		}
		prefix := m[:idx+8]
		return []byte(fmt.Sprintf("%s[image omitted: %d bytes]", prefix, len(m)))
	})
	data = b64JSONRegex.ReplaceAllFunc(data, func(m []byte) []byte {
		return []byte(fmt.Sprintf(`"b64_json":"[image omitted: %d bytes]"`, len(m)))
	})
	return data
}

// recordUsage records a completed (or errored) request into the usage ring
// buffer, broadcasts a request-done event for the live UI, and signals the
// usage broadcaster. Payloads and headers are captured for every source so
// Recent Requests remains a complete local diagnostic surface; the playground
// source is routed to a dedicated ring.
// recordUsage persists one usage entry and broadcasts request-done. The
// trailing variadic split carries the RES/CT segregated estimates:
// split[0]=reasoning tokens, split[1]=content tokens. Variadic so the ~20
// existing error/retry/pass-through call sites stay untouched (split unset
// = aggregate-only entry).
func cloneHeaderMap(headers http.Header) http.Header {
	if headers == nil {
		return nil
	}
	out := make(http.Header, len(headers))
	for k, vs := range headers {
		cp := make([]string, len(vs))
		copy(cp, vs)
		out[k] = cp
	}
	return out
}

// redactEntryForHarness returns a copy of entry with API keys, Cookie/Set-Cookie,
// and CSRF tokens strictly redacted so Harness TraceCache never retains raw
// credentials even when local trace.redactSensitive is disabled for debugging.
func (h *Handler) redactEntryForHarness(entry usage.Entry, credential string) usage.Entry {
	cp := entry
	cp.Error = logredact.MaskString(cp.Error, credential)
	cp.Decision = logredact.MaskString(cp.Decision, credential)
	cp.Provenance = logredact.MaskString(cp.Provenance, credential)
	cp.UpstreamURL = redactURL(cp.UpstreamURL, credential)
	if len(cp.ReqHeaders) > 0 {
		cp.ReqHeaders = http.Header(h.maskHeaderMap(cp.ReqHeaders, credential))
	}
	if len(cp.RespHeaders) > 0 {
		cp.RespHeaders = http.Header(h.maskHeaderMap(cp.RespHeaders, credential))
	}
	if len(cp.ReqPayload) > 0 && credential != "" {
		cp.ReqPayload = json.RawMessage(logredact.MaskString(string(cp.ReqPayload), credential))
	}
	if len(cp.RespPayload) > 0 && credential != "" {
		cp.RespPayload = json.RawMessage(logredact.MaskString(string(cp.RespPayload), credential))
	}
	return cp
}

func (h *Handler) recordUsage(id string, provider, model string, sel *rotation.SelectedKey, status string, latencyMs int64, ttftMs int64, inputTokens, outputTokens int, errMsg string, reqBody []byte, respBody []byte, respHeaders http.Header, respStatus int, reqHeaders http.Header, upstreamURL string, originalModel string, sessionKey string, decision string, provenance string, split ...int) {
	credential := sel.Key.Key
	if provenance == "" && reqHeaders != nil {
		provenance = reqHeaders.Get("X-TinyLab-Provenance")
	}
	redact := h.redactSensitive()
	if redact {
		errMsg = logredact.MaskString(errMsg, credential)
		decision = logredact.MaskString(decision, credential)
		provenance = logredact.MaskString(provenance, credential)
		upstreamURL = redactURL(upstreamURL, credential)
		reqBody = []byte(logredact.MaskString(string(reqBody), credential))
		respBody = []byte(logredact.MaskString(string(respBody), credential))
	}
	// 统一媒体净化（防 OOM/JSONL 爆掉）：多模态/图像/视频/multipart/二进制
	// 内容在进入 usage ring、TraceCache 与落盘之前替换为定长占位符并截断。
	// （凭据脱敏受 redactSensitive 控制；媒体大载荷净化始终生效。）
	reqCT, respCT := "", ""
	if reqHeaders != nil {
		reqCT = reqHeaders.Get("Content-Type")
	}
	if respHeaders != nil {
		respCT = respHeaders.Get("Content-Type")
	}
	reqBody = RedactBodyForTrace(reqBody, reqCT)
	respBody = RedactBodyForTrace(respBody, respCT)
	var reasoningTokens, contentTokens int
	if len(split) > 0 {
		reasoningTokens = split[0]
	}
	if len(split) > 1 {
		contentTokens = split[1]
	}
	entryTS := time.Now()
	if h.EntryTracker != nil && id != "" {
		if inflight, ok := h.EntryTracker.Get(id); ok && !inflight.Timestamp.IsZero() {
			entryTS = inflight.Timestamp
		}
	}
	entry := usage.Entry{
		ID:              id,
		Timestamp:       entryTS,
		Provider:        sel.Provider.Name,
		ProviderID:      sel.Provider.ID,
		Model:           model,
		OriginalModel:   originalModel,
		KeyID:           sel.Key.ID,
		KeyName:         sel.KeyName,
		Status:          status,
		LatencyMs:       latencyMs,
		TTFTMs:          ttftMs,
		InputTokens:     inputTokens,
		OutputTokens:    outputTokens,
		ReasoningTokens: reasoningTokens,
		ContentTokens:   contentTokens,
		Error:           errMsg,
		Decision:        decision,
		Provenance:      provenance,
	}
	if reqHeaders != nil {
		entry.Source = reqHeaders.Get("X-TinyLab-Source")
	}
	entry.SessionKey = sessionKey

	// Per-request trace log file (gated by trace.enabled / logRequests()).
	// Uses already-redacted bodies to avoid redundant double RedactBodyForTrace.
	if h.logRequests() {
		h.writeRequestLogPrepared(id, sel.Provider.ID, sel.Provider.Name, model, sel, status, latencyMs, ttftMs, inputTokens, outputTokens, reasoningTokens, contentTokens, errMsg, reqBody, respBody, respHeaders, respStatus, reqHeaders, upstreamURL, originalModel, sessionKey, decision, provenance, true)
	}

	isPlayground := entry.Source == "playground" || entry.Source == "assistant"
	if len(reqBody) > 0 {
		entry.ReqPayload = captureBodyPrepared(reqBody, true)
	}
	if len(respBody) > 0 {
		entry.RespPayload = captureBodyPrepared(respBody, true)
	}
	if len(respHeaders) > 0 {
		if redact {
			entry.RespHeaders = http.Header(h.maskHeaderMap(respHeaders, credential))
		} else {
			entry.RespHeaders = cloneHeaderMap(respHeaders)
		}
	}
	entry.RespStatus = respStatus
	if len(reqHeaders) > 0 {
		if redact {
			entry.ReqHeaders = http.Header(h.maskHeaderMap(reqHeaders, credential))
		} else {
			entry.ReqHeaders = cloneHeaderMap(reqHeaders)
		}
	}
	entry.UpstreamURL = upstreamURL

	// 按 source 分流写入 ring
	if isPlayground && h.pgUsage != nil {
		h.pgUsage.Add(entry)
	} else {
		h.usage.Add(entry)
	}

	// 内存 Trace 消费面（harness.TraceCache）：无论本地调试脱敏开关是否关闭，
	// 投递给 Harness 的副本始终强制执行凭据与 Cookie/CSRF 脱敏（安全红线 1）。
	harnessEntry := entry
	if !redact {
		harnessEntry = h.redactEntryForHarness(entry, credential)
	}
	h.notifyTraceSink(harnessEntry, callIDFromHeaders(reqHeaders))

	raw := MarshalEntryJSONLight(entry)
	if raw != nil {
		h.RequestUpdates.Broadcast(RequestEvent{
			Type:   "request-done",
			ID:     id,
			Status: status,
			Entry:  raw,
		})
	}
	h.UsageUpdates.Signal()
	if h.hardLimit != nil {
		h.hardLimit.Reconcile(sel.Provider.ID, id, inputTokens+outputTokens)
	}
}

// recordNoKeyFailure records a terminal proxy-local failure where no key could
// be selected (all keys cooling down / exhausted / inactive). recordUsage
// cannot serve this path — it dereferences the selected key — so this writes
// the same ring entry + request-done broadcast + disk trace + TraceSink shape
// with no key identity, keeping the request visible in Monitor, Playground,
// Log Reader, and Harness.
func (h *Handler) recordNoKeyFailure(id, providerID, providerName, model, originalModel, errMsg string, reqHeaders http.Header, reqBody []byte, sessionKey string) {
	if originalModel == "" {
		originalModel = model
	}
	provenance := ""
	source := ""
	reqCT := ""
	if reqHeaders != nil {
		source = reqHeaders.Get("X-TinyLab-Source")
		provenance = reqHeaders.Get("X-TinyLab-Provenance")
		reqCT = reqHeaders.Get("Content-Type")
	}
	redact := h.redactSensitive()
	if redact {
		errMsg = logredact.MaskString(errMsg, "")
		provenance = logredact.MaskString(provenance, "")
		if len(reqBody) > 0 {
			reqBody = []byte(logredact.MaskString(string(reqBody), ""))
		}
	}
	if len(reqBody) > 0 {
		reqBody = RedactBodyForTrace(reqBody, reqCT)
	}
	var hdrs http.Header
	if len(reqHeaders) > 0 {
		if redact {
			hdrs = http.Header(h.maskHeaderMap(reqHeaders, ""))
		} else {
			hdrs = cloneHeaderMap(reqHeaders)
		}
	}
	entry := usage.Entry{
		ID:            id,
		Timestamp:     time.Now(),
		Provider:      providerName,
		ProviderID:    providerID,
		Model:         model,
		OriginalModel: originalModel,
		Status:        "error",
		Error:         errMsg,
		Decision:      "no available keys",
		Provenance:    provenance,
		Source:        source,
		SessionKey:    sessionKey,
		ReqHeaders:    hdrs,
	}
	if len(reqBody) > 0 {
		entry.ReqPayload = captureBodyPrepared(reqBody, true)
	}
	if h.logRequests() {
		h.writeRequestLogPrepared(id, providerID, providerName, model, nil, "error", 0, 0, 0, 0, 0, 0, errMsg, reqBody, nil, nil, 0, reqHeaders, "", originalModel, sessionKey, entry.Decision, provenance, true)
	}
	if (entry.Source == "playground" || entry.Source == "assistant") && h.pgUsage != nil {
		h.pgUsage.Add(entry)
	} else {
		h.usage.Add(entry)
	}
	if raw := MarshalEntryJSONLight(entry); raw != nil {
		h.RequestUpdates.Broadcast(RequestEvent{
			Type:   "request-done",
			ID:     id,
			Status: "error",
			Entry:  raw,
		})
	}
	h.UsageUpdates.Signal()
	// 内存 Trace 消费面：无 key 终态失败同样入缓存（始终脱敏）。
	harnessEntry := entry
	if !redact {
		harnessEntry = h.redactEntryForHarness(entry, "")
	}
	h.notifyTraceSink(harnessEntry, callIDFromHeaders(reqHeaders))
}

// parseAndUpdateQuota extracts rate-limit info from upstream response headers
// and stores it in the key's runtime state.
func (h *Handler) parseAndUpdateQuota(sel *rotation.SelectedKey, providerID, model string, headers http.Header) {
	adapter := rotation.GetAdapter(sel.Provider)
	snap := adapter.ParseHeaders(headers)
	if snap == nil {
		return
	}
	state := h.keyState.GetKeyState(providerID, sel.Key.ID)
	if state == nil {
		return
	}
	state.UpdateQuota(model, snap.ModelLimit, snap.ModelRemaining, snap.GlobalLimit, snap.GlobalRemaining)
	// Count active keys for total capacity estimation
	activeKeyCount := 0
	for _, k := range sel.Provider.Keys {
		if k.IsActive {
			activeKeyCount++
		}
	}

	// Update the quota tracker for UI display
	h.quotaTracker.Update(sel.Provider.Name, model, sel.Key.ID, sel.Key.Name, snap.ModelLimit, snap.ModelRemaining, activeKeyCount)
}

// maxCapturedBodyBytes caps how much of a request/response body is retained
// in the in-memory observability surfaces (usage rings, EntryTracker). Larger
// bodies are truncated to this prefix and wrapped by marshalTruncatedBody so
// the retained payload stays valid, self-describing JSON (F-06). Full
// untruncated bodies remain available in the JSONL traces when request
// logging is enabled: recordUsage invokes writeRequestLog before captureBody.
const maxCapturedBodyBytes = 256 << 10

func captureBody(body []byte) json.RawMessage {
	return captureBodyPrepared(body, false)
}

// captureBodyPrepared 在 alreadyRedacted=true 时跳过冗余的 base64 正则扫描
// （调用方已先经过 RedactBodyForTrace），并保证截断不腰斩 UTF-8 字符。
func captureBodyPrepared(body []byte, alreadyRedacted bool) json.RawMessage {
	if !alreadyRedacted {
		body = maskBase64Images(body)
	}
	if len(body) > maxCapturedBodyBytes {
		if isTruncationEnvelope(body) {
			return append(json.RawMessage(nil), body...)
		}
		head := truncateUTF8Prefix(body, maxCapturedBodyBytes)
		return json.RawMessage(marshalTruncatedBody(head, int64(len(body))))
	}
	if json.Valid(body) {
		return append(json.RawMessage(nil), body...)
	}
	wrapped, err := json.Marshal(map[string]string{"raw": string(body)})
	if err != nil {
		return nil
	}
	return wrapped
}

// isTruncationEnvelope reports whether body is already a marshalTruncatedBody
// envelope. The streaming paths pre-wrap their capped capture buffer before
// recordUsage runs; without this check captureBody would nest a second
// truncation around the envelope and corrupt its totalBytes marker.
func isTruncationEnvelope(body []byte) bool {
	var probe struct {
		Truncated  bool    `json:"truncated"`
		Raw        *string `json:"raw"`
		TotalBytes *int64  `json:"totalBytes"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Truncated && probe.Raw != nil && probe.TotalBytes != nil
}

// marshalTruncatedBody wraps the retained head of an over-budget body in a
// small valid-JSON envelope carrying the truncation marker. Shared by
// captureBody (non-stream paths, total == observed length) and the streaming
// capture buffer (total == true upstream byte count, head == retained
// prefix). The "raw" field keeps the existing non-JSON wrapper shape so the
// monitor modal renders truncated payloads like any other raw body.
func marshalTruncatedBody(head []byte, total int64) []byte {
	head = trimIncompleteUTF8Tail(head)
	kept := int64(len(head))
	dropped := total - kept
	if dropped < 0 {
		dropped = 0
	}
	wrapped, err := json.Marshal(map[string]any{
		"raw":            string(head),
		"truncated":      true,
		"keptBytes":      kept,
		"truncatedBytes": dropped,
		"totalBytes":     total,
	})
	if err != nil {
		return nil
	}
	return wrapped
}
