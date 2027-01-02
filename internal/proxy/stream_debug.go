package proxy

import (
	"strings"
)

// parseAndBroadcastChunk 在调试模式下从单条 SSE data: 行提取增量文本，
// 并通过 RequestUpdates 广播 request-chunk 事件。line 为原始 SSE 行（如 "data: {...}"）。
func (h *Handler) parseAndBroadcastChunk(reqID, line string) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return
	}
	payload := strings.TrimSpace(trimmed[5:])
	if payload == "[DONE]" {
		return
	}

	deltas := parseSSEChunkDelta([]byte(payload))
	for _, d := range deltas {
		h.RequestUpdates.Broadcast(RequestEvent{
			Type:    "request-chunk",
			ID:      reqID,
			Section: d.section,
			Delta:   d.delta,
		})
	}
}
