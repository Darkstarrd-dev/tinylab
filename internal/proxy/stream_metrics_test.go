package proxy

import (
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/usage"
)

func TestStreamMetrics_ExtractAndFinalize_OpenAIAndReasoning(t *testing.T) {
	var m streamMetrics
	sigCache := NewSignatureCache()

	// 正文与推理分项计数 + 首内容时间锚点
	ct, res := m.extractSSEPayload([]byte(`{"choices":[{"delta":{"reasoning_content":"12345678","content":"abcdefgh"}}]}`), combo.EntryFormatOpenAI, false, sigCache, 1234, true)
	if ct != 8 || res != 8 {
		t.Fatalf("got (ct=%d, res=%d), want (8, 8)", ct, res)
	}
	if m.firstContentMs.Load() != 1234 {
		t.Fatalf("firstContentMs = %d, want 1234", m.firstContentMs.Load())
	}

	// 二次增量不覆盖 firstContentMs；单边 usage 不清零已有字段
	m.extractSSEPayload([]byte(`{"usage":{"prompt_tokens":15}}`), combo.EntryFormatOpenAI, false, sigCache, 2000, false)
	m.extractSSEPayload([]byte(`{"usage":{"completion_tokens":30,"completion_tokens_details":{"reasoning_tokens":12}}}`), combo.EntryFormatOpenAI, false, sigCache, 2500, false)

	inTok, outTok, finalRes, finalCt := m.finalize()
	if inTok != 15 || outTok != 30 || finalRes != 12 || finalCt != 18 {
		t.Fatalf("finalize() = (%d, %d, %d, %d), want (15, 30, 12, 18)", inTok, outTok, finalRes, finalCt)
	}
}

func TestStreamMetrics_ExtractAndFinalize_AnthropicAndEncryptedFallback(t *testing.T) {
	var m streamMetrics
	m.extractSSEPayload([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":42}}}`), combo.EntryFormatAnthropic, false, nil, 100, false)
	m.extractSSEPayload([]byte(`{"type":"message_delta","usage":{"output_tokens":0}}`), combo.EntryFormatAnthropic, false, nil, 200, false)
	m.extractSSEPayload([]byte(`{"type":"response.output_item.done","item":{"encrypted_content":"opaque"}}`), combo.EntryFormatOpenAIResponses, false, nil, 300, false)
	m.extractSSEPayload([]byte(`{"choices":[{"delta":{"content":"12345678"}}]}`), combo.EntryFormatOpenAI, false, nil, 400, true)

	inTok, outTok, finalRes, finalCt := m.finalize()
	// outputTokens=0 时回填 splitOutputTotal(-1, 2)=2，且 enc 哨兵保持 -1
	if inTok != 42 || outTok != 2 || finalRes != -1 || finalCt != 2 {
		t.Fatalf("finalize() = (%d, %d, %d, %d), want (42, 2, -1, 2)", inTok, outTok, finalRes, finalCt)
	}
}

func TestStreamMetrics_GeminiSignatureOnlyWhenCompat(t *testing.T) {
	payload := []byte(`{"choices":[{"delta":{"tool_calls":[{"id":"call-1","extra_content":{"google":{"thought_signature":"sig-abc"}}}]}}]}`)

	var nonCompat streamMetrics
	c1 := NewSignatureCache()
	nonCompat.extractSSEPayload(payload, combo.EntryFormatOpenAI, false, c1, 100, true)
	if _, ok := c1.Get("call-1"); ok {
		t.Fatal("non-gemini-compat stream must not populate signature cache")
	}

	var compat streamMetrics
	c2 := NewSignatureCache()
	compat.extractSSEPayload(payload, combo.EntryFormatOpenAI, true, c2, 100, true)
	if sig, ok := c2.Get("call-1"); !ok || sig != "sig-abc" {
		t.Fatalf("compat signature = (%q, %v), want (%q, true)", sig, ok, "sig-abc")
	}
}

func TestStreamMetrics_BroadcasterStartAndIdempotentStop(t *testing.T) {
	h := newTestHandler(t)
	reqID := "req-metrics-broadcast"
	h.EntryTracker.Register(usage.Entry{ID: reqID, Timestamp: time.Now(), Status: "processing"})
	defer h.EntryTracker.Remove(reqID)

	ch, unsub := h.RequestUpdates.Subscribe()
	defer unsub()

	var m streamMetrics
	// 空 reqID 下 stop() 必须安全幂等
	var idle streamMetrics
	idle.startBroadcaster(h, "")
	idle.stop()
	idle.stop()

	m.startBroadcaster(h, reqID)
	m.extractSSEPayload([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":20}}`), combo.EntryFormatOpenAI, false, nil, 555, false)

	select {
	case raw := <-ch:
		ev, ok := raw.(RequestEvent)
		if !ok {
			t.Fatalf("unexpected event type: %T", raw)
		}
		if ev.Type != "request-tokens" || ev.ID != reqID {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for request-tokens broadcast")
	}

	// 重复调用 stop() 必须幂等且不panic/不阻塞
	m.stop()
	m.stop()
}
