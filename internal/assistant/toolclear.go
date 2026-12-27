package assistant

const (
	// toolClearKeepLast unconditionally preserves the most recent N role:"tool"
	// messages in full on the outbound LLM wire payload.
	toolClearKeepLast = 3
	// toolClearMinBytes is the minimum byte size of an older tool message to be
	// eligible for wire-level placeholder replacement.
	toolClearMinBytes = 1024
	// toolClearMinSaved skips clearing altogether when total byte savings fall
	// below this threshold, avoiding unnecessary KV-cache prefix churn.
	toolClearMinSaved = 2048

	// ToolClearedPlaceholder is the fixed, non-directive placeholder substituted
	// for cleared older tool outputs on the outbound LLM wire view only.
	ToolClearedPlaceholder = "[Earlier tool result cleared to save context window]"
)

// clearOldToolResults returns a wire-only copy of msgs in which plain-text
// role:"tool" messages older than the most recent 3 tool results and >= 1024
// bytes are replaced with ToolClearedPlaceholder, provided total savings reach
// at least 2048 bytes.
//
// Invariant: msgs is NEVER mutated in place; sess.Messages, persisted session
// JSON, and SessionLog always retain the complete original tool outputs.
func clearOldToolResults(msgs []LLMMessage) []LLMMessage {
	if len(msgs) == 0 {
		return msgs
	}

	var candidates []int
	seenTools := 0
	totalSaved := 0
	placeholderLen := len(ToolClearedPlaceholder)

	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "tool" {
			continue
		}
		seenTools++
		if seenTools <= toolClearKeepLast {
			continue
		}
		if len(m.Attachments) > 0 {
			continue
		}
		if len(m.Content) < toolClearMinBytes {
			continue
		}
		if saved := len(m.Content) - placeholderLen; saved > 0 {
			candidates = append(candidates, i)
			totalSaved += saved
		}
	}

	if len(candidates) == 0 || totalSaved < toolClearMinSaved {
		return msgs
	}

	out := make([]LLMMessage, len(msgs))
	copy(out, msgs)
	for _, idx := range candidates {
		out[idx].Content = ToolClearedPlaceholder
	}
	return out
}
