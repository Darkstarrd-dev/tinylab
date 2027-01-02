package proxy

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"
)

var (
	needleContent          = []byte(`"content"`)
	needleText             = []byte(`"text"`)
	needleDelta            = []byte(`"delta"`)
	needleArguments        = []byte(`"arguments"`)
	needlePartialJSON      = []byte(`"partial_json"`)
	needleReasoningContent = []byte(`"reasoning_content"`)
	needleReasoning        = []byte(`"reasoning"`)
	needleReasoningText    = []byte(`"reasoning_text"`)
	needleThinking         = []byte(`"thinking"`)
	needleThought          = []byte(`"thought"`)
	needleType             = []byte(`"type"`)
	needleEncryptedContent = []byte(`"encrypted_content"`)
	needleChoices          = []byte(`"choices"`)
	needleRespPrefix       = []byte("response.")
	needleRespReasoning    = []byte("response.reasoning")
	needleDeltaSuffix      = []byte(".delta")
	needleDotDeltaQuote    = []byte(`.delta"`)
	needleTrue             = []byte("true")

	sseContentNeedles   = [][]byte{needleContent, needleText, needleDelta, needleArguments, needlePartialJSON}
	sseReasoningNeedles = [][]byte{needleReasoningContent, needleReasoning, needleReasoningText, needleThinking, needleThought}
)

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// sseJSONStringFieldLen finds all JSON object properties matching key whose
// value is a string (allowing arbitrary JSON whitespace around ':'), and
// returns the maximum unescaped character length among them. Byte scanning
// keeps per-chunk overhead minimal while supporting both compact JSON
// (`"key":"..."`) and spaced/pretty JSON (`"key": "..."`, e.g. Python
// json.dumps used by local inference servers).
func sseJSONStringFieldLen(payload, needle []byte) int {
	maxLen := 0
	offset := 0
	for offset < len(payload) {
		rel := bytes.Index(payload[offset:], needle)
		if rel < 0 {
			break
		}
		keyStart := offset + rel
		i := keyStart + len(needle)
		offset = i
		// Ensure this match is a JSON object key (preceded by '{' or ',' ignoring whitespace).
		p := keyStart - 1
		for p >= 0 && isJSONSpace(payload[p]) {
			p--
		}
		if p >= 0 && payload[p] != '{' && payload[p] != ',' {
			continue
		}
		for i < len(payload) && isJSONSpace(payload[i]) {
			i++
		}
		if i >= len(payload) || payload[i] != ':' {
			continue
		}
		i++
		for i < len(payload) && isJSONSpace(payload[i]) {
			i++
		}
		if i >= len(payload) || payload[i] != '"' {
			continue
		}
		i++ // skip opening quote
		length := 0
		closed := false
		for i < len(payload) {
			if payload[i] == '\\' {
				if i+5 < len(payload) && payload[i+1] == 'u' {
					// Count \uXXXX (6 ASCII bytes, e.g. Python ensure_ascii CJK) as 3 bytes to match UTF-8.
					i += 6
					length += 3
					continue
				}
				i += 2
				length++
				continue
			}
			if payload[i] == '"' {
				closed = true
				offset = i + 1
				break
			}
			length++
			i++
		}
		if closed && length > maxLen {
			maxLen = length
		}
	}
	return maxLen
}

// sseJSONStringFieldValue returns the first raw (unquoted) string value for
// key in payload, allowing arbitrary JSON whitespace around ':'.
func sseJSONStringFieldValue(payload, needle []byte) ([]byte, bool) {
	offset := 0
	for offset < len(payload) {
		rel := bytes.Index(payload[offset:], needle)
		if rel < 0 {
			break
		}
		i := offset + rel + len(needle)
		offset = i
		for i < len(payload) && isJSONSpace(payload[i]) {
			i++
		}
		if i >= len(payload) || payload[i] != ':' {
			continue
		}
		i++
		for i < len(payload) && isJSONSpace(payload[i]) {
			i++
		}
		if i >= len(payload) || payload[i] != '"' {
			continue
		}
		start := i + 1
		j := start
		for j < len(payload) {
			if payload[j] == '\\' {
				j += 2
				continue
			}
			if payload[j] == '"' {
				return payload[start:j], true
			}
			j++
		}
		return nil, false
	}
	return nil, false
}

// sseContentLength extracts the unescaped character length of incremental
// text fields from an SSE data payload. It matches OpenAI-style
// "content":"..." (choices[].delta.content, incl. translated responses
// chunks), Anthropic-style "text":"..." (content_block_delta delta.text) and
// "partial_json":"..." (input_json_delta), Responses-style top-level
// "delta":"..." (response.output_text.delta), and tool-call argument deltas
// "arguments":"..." (choices[].delta.tool_calls[].function.arguments).
// Whitespace around ':' is tolerated so Python/pretty-printed SSE servers
// count identically to compact JSON servers.
// NOTE: reasoning/thinking incremental fields are NOT counted here — use
// sseReasoningLength for the RES split so the Recent RES/CT columns stay
// provider-segregated.
func sseContentLength(payload []byte) int {
	maxLen := 0
	for _, needle := range sseContentNeedles {
		if length := sseJSONStringFieldLen(payload, needle); length > maxLen {
			maxLen = length
		}
	}
	return maxLen
}

// sseReasoningLength extracts the unescaped character length of incremental
// reasoning/thinking fields from an SSE data payload. It matches
// "reasoning_content", "reasoning", "reasoning_text", "thinking", and
// "thought" with arbitrary JSON whitespace around ':'. Kept separate from
// sseContentLength so RES/CT stay segregated end to end.
func sseReasoningLength(payload []byte) int {
	maxLen := 0
	for _, needle := range sseReasoningNeedles {
		if length := sseJSONStringFieldLen(payload, needle); length > maxLen {
			maxLen = length
		}
	}
	return maxLen
}

// Mixed-stream dedup: some gateways (opencode.ai) emit each Responses
// increment twice — once as the native event
// (data: {"type":"response.output_text.delta",...,"delta":"..."}), once as an
// already-translated chat chunk (data: {"choices":[{"delta":{"content":"..."}}]}).
// Counting both doubles the live CT/RES estimates (and the SPD derived from
// them). The translated shape wins (it is what the client consumes); native
// Responses event rows are counted only when no translated row has been seen
// in the last mixedSuppressWindow — pure-passthrough upstreams (no
// translation) keep working with zero behavior change.
const mixedSuppressWindow = 2 * time.Second

// isTranslatedChatPayload reports whether payload is an already-translated
// OpenAI chat chunk (the preferred counting source in a mixed stream).
func isTranslatedChatPayload(payload []byte) bool {
	return bytes.Contains(payload, needleChoices)
}

// isNativeResponsesPayload reports whether payload is a native Responses
// protocol event row (the suppressed source in a mixed stream).
func isNativeResponsesPayload(payload []byte) bool {
	if v, ok := sseJSONStringFieldValue(payload, needleType); ok {
		return bytes.HasPrefix(v, needleRespPrefix)
	}
	return false
}

// isResponsesReasoningDeltaEvent reports whether a native Responses payload is
// an incremental reasoning/thinking delta event (e.g.
// response.reasoning_summary_text.delta, response.reasoning_text.delta).
func isResponsesReasoningDeltaEvent(payload []byte) bool {
	if v, ok := sseJSONStringFieldValue(payload, needleType); ok {
		return bytes.HasPrefix(v, needleRespReasoning) && bytes.HasSuffix(v, needleDeltaSuffix)
	}
	return false
}

// countContentSplit applies the translated-first rule and returns the
// (ct, res) char counts for one payload. lastChatUnixMilli points at the
// stream's last-seen translated-row stamp (UnixMilli, 0 = none yet); it is
// updated when this payload is itself a translated row.
func countContentSplit(payload []byte, nowUnixMilli int64, lastChatUnixMilli *int64) (ct, res int) {
	if isTranslatedChatPayload(payload) {
		*lastChatUnixMilli = nowUnixMilli
		return sseContentLength(payload), sseReasoningLength(payload)
	}
	if isNativeResponsesPayload(payload) {
		if *lastChatUnixMilli != 0 &&
			nowUnixMilli-*lastChatUnixMilli < int64(mixedSuppressWindow/time.Millisecond) {
			return 0, 0
		}
		// Done/completed echoes re-emit accumulated text — only *.delta
		// rows are incremental. See isResponsesDeltaEvent.
		if !isResponsesDeltaEvent(payload) {
			return 0, 0
		}
		// Responses reasoning deltas carry text in top-level "delta":"..." —
		// route them to RES instead of CT.
		if isResponsesReasoningDeltaEvent(payload) {
			res := sseReasoningLength(payload)
			if deltaLen := sseContentLength(payload); deltaLen > res {
				res = deltaLen
			}
			return 0, res
		}
	}
	// Gemini thinking parts carry `"thought": true` (with optional whitespace)
	// alongside `"text": "..."`. Parse parts when present so a single chunk
	// mixing a thinking part and a normal answer part splits into RES and CT.
	if sseHasThoughtTrue(payload) {
		if ct, res, ok := splitGeminiPartsLen(payload); ok {
			return ct, res
		}
		res := sseReasoningLength(payload)
		if textLen := sseContentLength(payload); textLen > res {
			res = textLen
		}
		return 0, res
	}
	return sseContentLength(payload), sseReasoningLength(payload)
}

func sseHasThoughtTrue(payload []byte) bool {
	offset := 0
	for offset < len(payload) {
		rel := bytes.Index(payload[offset:], needleThought)
		if rel < 0 {
			return false
		}
		keyStart := offset + rel
		i := keyStart + len(needleThought)
		offset = i
		p := keyStart - 1
		for p >= 0 && isJSONSpace(payload[p]) {
			p--
		}
		if p >= 0 && payload[p] != '{' && payload[p] != ',' {
			continue
		}
		for i < len(payload) && isJSONSpace(payload[i]) {
			i++
		}
		if i >= len(payload) || payload[i] != ':' {
			continue
		}
		i++
		for i < len(payload) && isJSONSpace(payload[i]) {
			i++
		}
		if bytes.HasPrefix(payload[i:], needleTrue) {
			return true
		}
	}
	return false
}

func splitGeminiPartsLen(payload []byte) (ct, res int, ok bool) {
	var doc struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought any    `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil || len(doc.Candidates) == 0 {
		return 0, 0, false
	}
	hasParts := false
	for _, c := range doc.Candidates {
		for _, p := range c.Content.Parts {
			hasParts = true
			if isThought, isBool := p.Thought.(bool); isBool && isThought {
				res += len(p.Text)
			} else if thoughtStr, isStr := p.Thought.(string); isStr && thoughtStr != "" {
				res += len(thoughtStr)
				ct += len(p.Text)
			} else {
				ct += len(p.Text)
			}
		}
	}
	return ct, res, hasParts
}

// isResponsesDeltaEvent reports whether a native Responses payload is an
// incremental delta event. Terminal echoes (response.output_item.done,
// response.output_text.done, response.completed, ...) carry the accumulated
// full text, so counting them duplicates the deltas (CT roughly doubles and
// the derived SPD inflates). Only *.delta rows are countable.
func isResponsesDeltaEvent(payload []byte) bool {
	if v, ok := sseJSONStringFieldValue(payload, needleType); ok {
		return bytes.HasSuffix(v, needleDeltaSuffix)
	}
	return bytes.Contains(payload, needleDotDeltaQuote)
}

// reasoningEncryptedSentinel marks ReasoningTokens when the stream carried
// encrypted (opaque) reasoning with no countable plaintext counterpart. The
// Recent RES column renders it as "enc". Plaintext always wins: any counted
// reasoning chars overwrite it, and all output/speed math normalizes it to 0.
const reasoningEncryptedSentinel = -1

// sseHasEncryptedReasoning reports whether an SSE data payload carries opaque
// reasoning (Responses "encrypted_content"). Encrypted bytes are not
// countable (byte length says nothing about tokens), but their presence flips
// the RES column from 0 to the "enc" sentinel so "no reasoning" and "hidden
// reasoning" stay distinguishable. Empty or null values do not count.
func sseHasEncryptedReasoning(payload []byte) bool {
	v, ok := sseJSONStringFieldValue(payload, needleEncryptedContent)
	return ok && len(v) > 0
}

// splitOutputTotal is the aggregate output for RES+CT estimates. The
// encrypted sentinel normalizes to 0: hidden reasoning contributes no known
// tokens to OUT/SPD.
func splitOutputTotal(res, ct int) int {
	if res < 0 {
		res = 0
	}
	return res + ct
}

// applyReasoningSentinel maps a zero RES estimate to the encrypted sentinel
// when the stream saw encrypted reasoning and counted no plaintext
// counterpart. Any counted reasoning chars keep their estimate.
func applyReasoningSentinel(res int, reasoningChars int64, encrypted bool) int {
	if res == 0 && reasoningChars == 0 && encrypted {
		return reasoningEncryptedSentinel
	}
	return res
}

// chunkDelta is the per-chunk parse result for a single SSE data payload.
type chunkDelta struct {
	section string // "reasoning" | "assistant" | "usage"
	delta   string
}

// parseSSEChunkDelta extracts incremental delta fields from an OpenAI-format
// SSE data payload. It returns at most three deltas (one per section) but may
// return zero if the payload contains no relevant fields.
func parseSSEChunkDelta(payload []byte) []chunkDelta {
	var result []chunkDelta

	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil {
		return result
	}

	// Extract reasoning_content from choices[].delta
	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		for _, c := range choices {
			choice, ok := c.(map[string]any)
			if !ok {
				continue
			}
			delta, ok := choice["delta"].(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"reasoning_content", "reasoning", "thinking", "thought"} {
				if v, ok := delta[key].(string); ok && v != "" {
					result = append(result, chunkDelta{section: "reasoning", delta: v})
					break
				}
			}
			if v, ok := delta["content"].(string); ok && v != "" {
				result = append(result, chunkDelta{section: "assistant", delta: v})
			}
		}
	}

	// Extract usage (supports both OpenAI chat prompt/completion and Responses input/output)
	if usage, ok := obj["usage"].(map[string]any); ok {
		inVal := 0
		if v, ok := usage["input_tokens"].(float64); ok && v > 0 {
			inVal = int(v)
		} else if v, ok := usage["prompt_tokens"].(float64); ok && v > 0 {
			inVal = int(v)
		}
		if inVal > 0 {
			result = append(result, chunkDelta{section: "usage", delta: formatTokenDelta("input_tokens", inVal)})
		}
		outVal := 0
		if v, ok := usage["output_tokens"].(float64); ok && v > 0 {
			outVal = int(v)
		} else if v, ok := usage["completion_tokens"].(float64); ok && v > 0 {
			outVal = int(v)
		}
		if outVal > 0 {
			result = append(result, chunkDelta{section: "usage", delta: formatTokenDelta("output_tokens", outVal)})
		}
	}

	return result
}

// formatTokenDelta builds a short delta string for usage chunks so the
// frontend can display a readable summary.
func formatTokenDelta(field string, value int) string {
	return field + "=" + strconv.Itoa(value)
}
