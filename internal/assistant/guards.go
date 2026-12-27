package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	// DefaultMaxRepeatToolCalls is the default consecutive identical tool call
	// threshold before the repeat-call circuit breaker stops the current Run.
	DefaultMaxRepeatToolCalls = 5

	reasoningLoopWindow     = 32 << 10 // 32 KiB tail window
	reasoningLoopNeedle     = 200      // 200-byte suffix lookback
	reasoningLoopMinSpan    = 4000     // >= 4000 bytes of verbatim repetition
	reasoningLoopMinRepeats = 4        // >= 4 consecutive copies
	reasoningLoopCheckEvery = 512      // check every 512 bytes of new thinking

	runawayWindow     = 16 * 1024 // 16 KiB (runes) tail window
	runawayMaxPeriod  = 256       // repeating unit length 1..256 runes
	runawayCheckEvery = 1024      // check every 1024 new runes
)

var (
	// ErrReasoningLoop is returned when a model's ThinkingDelta degenerates into
	// verbatim repetition of the same passage.
	ErrReasoningLoop = errors.New("model repeated the same passage verbatim while thinking; stopping to prevent reasoning loop")

	// ErrRunawayToolArgs is returned when a streaming tool call's arguments
	// degenerate into a short repeating pattern.
	ErrRunawayToolArgs = errors.New("tool call arguments degenerated into repeated short pattern")
)

// ---------------------------------------------------------------------------
// #1 Lightweight repair: parseToolArgs & exact tool name normalization
// ---------------------------------------------------------------------------

// parseToolArgs parses raw LLM tool call arguments into a JSON object map.
// Empty string or "null" returns an empty map (preserving compatibility with
// zero-argument tools). On initial JSON parse failure, only harmless syntax
// repair is attempted (stripping surrounding Markdown code fences and removing
// trailing commas outside string literals). Unparseable or non-object payloads
// return an explicit error instead of silently falling back to {}.
func parseToolArgs(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}, nil
	}

	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err == nil {
		if m == nil {
			return map[string]any{}, nil
		}
		return m, nil
	}

	repaired := stripTrailingCommas(stripMarkdownCodeFence(trimmed))
	repaired = strings.TrimSpace(repaired)
	if repaired == "" || repaired == "null" {
		return nil, fmt.Errorf("arguments resolved to empty or null after syntax repair")
	}

	var m2 map[string]any
	if err := json.Unmarshal([]byte(repaired), &m2); err != nil {
		return nil, err
	}
	if m2 == nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	return m2, nil
}

// stripMarkdownCodeFence removes a single outer ```[lang] ... ``` fence if present.
func stripMarkdownCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return s
	}
	inner := s[nl+1:]
	inner = strings.TrimSpace(inner)
	if !strings.HasSuffix(inner, "```") {
		return s
	}
	inner = strings.TrimSuffix(inner, "```")
	return strings.TrimSpace(inner)
}

// stripTrailingCommas removes trailing commas immediately before '}' or ']'
// using a character state machine that skips JSON string literals and escapes.
func stripTrailingCommas(s string) string {
	if !strings.ContainsRune(s, ',') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))

	inString := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			b.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			b.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r') {
				j++
			}
			if j < len(s) && (s[j] == '}' || s[j] == ']') {
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func normalizeToolNameKey(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
}

// resolveNormalizedToolName performs an exact, unique case-insensitive and
// '-'/'_' equivalent lookup against visible candidate tool names.
// Security invariant: no edit-distance or fuzzy matching is ever performed;
// 0 or >1 distinct matches return ("", false).
func resolveNormalizedToolName(raw string, candidates []string) (string, bool) {
	rawTrim := strings.TrimSpace(raw)
	if rawTrim == "" {
		return "", false
	}
	for _, c := range candidates {
		if c == rawTrim {
			return c, true
		}
	}
	want := normalizeToolNameKey(rawTrim)
	if want == "" {
		return "", false
	}
	matched := ""
	seen := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		if normalizeToolNameKey(c) == want {
			if matched != "" {
				// Ambiguous normalization: reject rather than guessing.
				return "", false
			}
			matched = c
		}
	}
	if matched == "" {
		return "", false
	}
	return matched, true
}

// ---------------------------------------------------------------------------
// #2 repeatcall: per-Run identical tool call circuit breaker
// ---------------------------------------------------------------------------

// repeatCallGuard tracks consecutive identical (tool, args, normalized result)
// fingerprints within a single Engine.Run. Each Run gets its own instance so
// concurrent sessions never share locks or state.
type repeatCallGuard struct {
	maxRepeats int
	lastKey    string
	count      int
}

func newRepeatCallGuard(maxRepeats int) *repeatCallGuard {
	if maxRepeats <= 0 {
		maxRepeats = DefaultMaxRepeatToolCalls
	}
	return &repeatCallGuard{maxRepeats: maxRepeats}
}

// Record registers a completed tool call and returns (true, count) once the
// exact same tool, arguments, and normalized result have repeated consecutively
// maxRepeats times.
func (g *repeatCallGuard) Record(toolName string, args map[string]any, res ToolResult) (bool, int) {
	if g == nil {
		return false, 0
	}
	key := buildRepeatCallKey(toolName, args, res)
	if key == g.lastKey {
		g.count++
	} else {
		g.lastKey = key
		g.count = 1
	}
	return g.count >= g.maxRepeats, g.count
}

func buildRepeatCallKey(toolName string, args map[string]any, res ToolResult) string {
	argsBytes, _ := json.Marshal(args)
	statusTag := "err"
	if res.OK {
		statusTag = "ok"
	} else if res.Rejected {
		statusTag = "rejected"
	}

	var normResult string
	if res.OK {
		normResult = normalizeToolDataForFingerprint(res.Data)
	} else if res.Error != nil {
		normResult = res.Error.Code + ":" + res.Error.Message
	}
	return toolName + "\x00" + string(argsBytes) + "\x00" + statusTag + "\x00" + normResult
}

func normalizeToolDataForFingerprint(data any) string {
	if data == nil {
		return ""
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return string(raw)
	}
	cleaned := stripVolatileFields(generic)
	out, err := json.Marshal(cleaned)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

func isVolatileFieldKey(k string) bool {
	if strings.HasSuffix(k, "Ms") || strings.HasSuffix(k, "At") {
		return true
	}
	switch strings.ToLower(k) {
	case "timestamp", "requestid", "request_id", "walltimems", "wall_time_ms", "durationms", "duration_ms", "elapsedms", "elapsed_ms":
		return true
	default:
		return false
	}
}

func stripVolatileFields(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if isVolatileFieldKey(k) {
				continue
			}
			out[k] = stripVolatileFields(val)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, elem := range tv {
			out[i] = stripVolatileFields(elem)
		}
		return out
	default:
		return v
	}
}

// ---------------------------------------------------------------------------
// #4 reasoningloop: verbatim ThinkingDelta repetition detector
// ---------------------------------------------------------------------------

// reasoningLoopDetector monitors a single step's ThinkingDelta stream for
// verbatim passage loops (32 KiB window, 200B needle, >= 4000B span, >= 4x).
type reasoningLoopDetector struct {
	buf       []byte
	unchecked int
	tripped   bool
}

func newReasoningLoopDetector() *reasoningLoopDetector {
	return &reasoningLoopDetector{}
}

// Feed appends a ThinkingDelta chunk and returns true once a verbatim loop is
// detected. Checks run every 512 bytes of newly accumulated thinking.
func (d *reasoningLoopDetector) Feed(delta string) bool {
	if d == nil || delta == "" {
		return false
	}
	if d.tripped {
		return true
	}
	d.buf = append(d.buf, delta...)
	if len(d.buf) > 2*reasoningLoopWindow {
		d.buf = append([]byte(nil), d.buf[len(d.buf)-reasoningLoopWindow:]...)
	}
	d.unchecked += len(delta)
	if len(d.buf) < reasoningLoopMinSpan || d.unchecked < reasoningLoopCheckEvery {
		return false
	}
	d.unchecked = 0
	if isReasoningLooping(string(d.buf)) {
		d.tripped = true
		return true
	}
	return false
}

func isReasoningLooping(s string) bool {
	if len(s) > reasoningLoopWindow {
		s = s[len(s)-reasoningLoopWindow:]
	}
	n := len(s)
	if n < reasoningLoopMinSpan {
		return false
	}
	needle := s[n-reasoningLoopNeedle:]
	i := strings.LastIndex(s[:n-1], needle)
	if i < 0 {
		return false
	}
	period := n - reasoningLoopNeedle - i
	if period <= 0 {
		return false
	}
	j := n - period - 1
	for j >= 0 && s[j] == s[j+period] {
		j--
	}
	span := n - (j + 1)
	return span >= reasoningLoopMinSpan && span >= reasoningLoopMinRepeats*period
}

// ---------------------------------------------------------------------------
// #6 runaway: streaming tool_calls.arguments degeneration detector
// ---------------------------------------------------------------------------

// runawayDetector monitors a single partial tool call's streaming arguments
// and detects when the trailing 16 KiB degenerates into a repeating unit of
// period 1..256 runes.
type runawayDetector struct {
	text      []rune
	unchecked int
	tripped   bool
	unit      string
}

func newRunawayDetector() *runawayDetector {
	return &runawayDetector{}
}

// Feed appends an arguments delta and returns (true, unit) if the trailing
// 16 KiB window consists exclusively of a repeating pattern of period 1..256.
func (d *runawayDetector) Feed(delta string) (bool, string) {
	if d == nil || delta == "" {
		return false, ""
	}
	if d.tripped {
		return true, d.unit
	}
	r := []rune(delta)
	d.text = append(d.text, r...)
	if len(d.text) > 2*runawayWindow {
		d.text = append([]rune(nil), d.text[len(d.text)-runawayWindow:]...)
	}
	d.unchecked += len(r)
	if d.unchecked < runawayCheckEvery {
		return false, ""
	}
	d.unchecked = 0
	if rep := repeatingUnit(d.text); rep != "" {
		d.tripped = true
		d.unit = rep
		return true, rep
	}
	return false, ""
}

func repeatingUnit(text []rune) string {
	if len(text) < runawayWindow {
		return ""
	}
	s := text[len(text)-runawayWindow:]
outer:
	for p := 1; p <= runawayMaxPeriod; p++ {
		for i := p; i < len(s); i++ {
			if s[i] != s[i-p] {
				continue outer
			}
		}
		return string(s[len(s)-p:])
	}
	return ""
}

func truncateRunawayUnit(unit string, maxRunes int) string {
	r := []rune(unit)
	if maxRunes > 0 && len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return unit
}
