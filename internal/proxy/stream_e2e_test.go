package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

// mockSSEUpstream returns an httptest server that streams the given raw SSE
// body in two chunks (to exercise the Read loop boundary) and then closes.
func mockSSEUpstream(t *testing.T, rawBody string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		mid := len(rawBody) / 2
		w.Write([]byte(rawBody[:mid]))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(10 * time.Millisecond)
		w.Write([]byte(rawBody[mid:]))
		if flusher != nil {
			flusher.Flush()
		}
	}))
}

func sseTestProvider(baseURL string) config.Provider {
	return config.Provider{
		ID: "test", Name: "Test", Prefix: "test", BaseURL: baseURL, IsActive: true,
		Keys:   []config.Key{{ID: "k1", Key: "sk-1", Name: "K1", IsActive: true, Priority: 1}},
		Models: []config.ModelDef{{ID: "gpt-4", QuotaType: "limited"}},
	}
}

// selectedKey returns a SelectedKey matching sseTestProvider.
func sseSelectedKey() *rotation.SelectedKey {
	return &rotation.SelectedKey{
		Provider: sseTestProvider("http://localhost:9999"),
		Key:      config.Key{ID: "k1", Key: "sk-1", Name: "K1"},
		KeyName:  "K1",
	}
}

// TestStreamResponse_NonNormalizeNoDuplicate verifies the P1.4 fix: when the
// upstream SSE chunk has no trailing newline, streamResponse must not emit the
// trailing fragment twice in the non-normalize path.
func TestStreamResponse_NonNormalizeNoDuplicate(t *testing.T) {
	// The last line "data: [DONE]" has NO trailing newline. The read loop
	// splits into "data: {...}" and "data: [DONE]" (remaining, no newline).
	// The non-normalize path writes the whole buffer in the loop and must NOT
	// re-write the remaining fragment at EOF.
	raw := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n" +
		"data: [DONE]"

	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	sel := sseSelectedKey()
	w := httptest.NewRecorder()

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(raw)),
	}
	h.streamResponse(w, resp, "gpt-4", sel, 5, []byte("{}"), false, "test-req-id", nil, "", combo.EntryFormatOpenAI, "", "")

	out := w.Body.String()
	count := strings.Count(out, "data: [DONE]")
	if count != 1 {
		t.Fatalf("expected exactly 1 'data: [DONE]' in output, got %d\n--- output ---\n%s", count, out)
	}
}

// TestStreamResponse_NormalizePathVariable covers the normalize path too, to
// ensure normalize keeps producing valid output and counts tokens.
func TestStreamResponse_NormalizePathVariable(t *testing.T) {
	raw := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n" +
		"data: [DONE]\n"

	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	sel := sseSelectedKey()
	w := httptest.NewRecorder()

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(raw)),
	}
	h.streamResponse(w, resp, "gpt-4", sel, 5, []byte("{}"), true, "test-req-id", nil, "", combo.EntryFormatOpenAI, "", "")

	out := w.Body.String()
	if strings.Count(out, "data: [DONE]") != 1 {
		t.Fatalf("expected exactly 1 [DONE] in normalize path, got %d\n%s", strings.Count(out, "data: [DONE]"), out)
	}
}

// TestStreamResponse_TokenExtraction verifies usage is recorded with extracted
// token counts when the SSE carries usage information.
func TestStreamResponse_TokenExtraction(t *testing.T) {
	raw := "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n" +
		"data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n" +
		"data: [DONE]\n"

	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	sel := sseSelectedKey()
	w := httptest.NewRecorder()

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(raw)),
	}
	h.streamResponse(w, resp, "gpt-4", sel, 5, []byte("{}"), false, "test-req-id", nil, "", combo.EntryFormatOpenAI, "", "")

	rb, ok := h.usage.(*usage.RingBuffer)
	if !ok {
		t.Fatalf("usage is %T, expected *usage.RingBuffer", h.usage)
	}
	entries := rb.All()
	if len(entries) != 1 {
		t.Fatalf("expected 1 usage entry, got %d", len(entries))
	}
	if entries[0].OutputTokens == 0 {
		t.Errorf("expected output tokens > 0 from usage chunk, got %d", entries[0].OutputTokens)
	}
}

// TestStreamResponse_ClientCancel verifies that when the request context is
// canceled mid-stream, streamResponse returns without blocking forever
// (P1.5 context propagation / P3.12).
func TestStreamResponse_ClientCancel(t *testing.T) {
	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	sel := sseSelectedKey()
	w := httptest.NewRecorder()

	ctx, cancel := context.WithCancel(context.Background())
	blockingBody := io.NopCloser(&cancelReader{ctx: ctx, data: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n")})
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       blockingBody,
	}

	done := make(chan struct{})
	go func() {
		h.streamResponse(w, resp, "gpt-4", sel, 5, []byte("{}"), false, "test-req-id", nil, "", combo.EntryFormatOpenAI, "", "")
		close(done)
	}()

	// Cancel immediately; streamResponse should finish quickly.
	cancel()
	select {
	case <-done:
		// success
	case <-time.After(2 * time.Second):
		t.Fatal("streamResponse did not return after context cancel")
	}
}

// cancelReader is an io.Reader whose Read returns the initial data once, then
// blocks until ctx is canceled.
type cancelReader struct {
	ctx  context.Context
	data []byte
	sent bool
}

func (c *cancelReader) Read(p []byte) (int, error) {
	if !c.sent {
		c.sent = true
		return copy(p, c.data), nil
	}
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	case <-time.After(100 * time.Millisecond):
		return 0, nil
	}
}

// TestStreamResponse_DoneClosesLingeringUpstream pins the post-[DONE] body
// close: an upstream that relays data: [DONE] but keeps the connection open
// must not stall streamResponse (and with it recordUsage + the request-done
// broadcast that freezes the UI's GT/SPD columns) until that upstream EOF.
func TestStreamResponse_DoneClosesLingeringUpstream(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
		_, _ = pw.Write([]byte("data: [DONE]\n\n"))
		// Simulate a gateway that keeps the socket open after the terminal
		// marker: hold the write side well past streamDoneGrace.
		time.Sleep(10 * time.Second)
		_ = pw.Close()
	}()
	defer pr.Close()

	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	w := httptest.NewRecorder()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       pr,
	}

	done := make(chan struct{})
	start := time.Now()
	go func() {
		h.streamResponse(w, resp, "gpt-4", sseSelectedKey(), 5, []byte("{}"), false, "test-done-linger", nil, "", combo.EntryFormatOpenAI, "", "")
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("streamResponse still blocked 5s after [DONE]; lingering upstream not closed")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("streamResponse took %v after [DONE], want ~%v", elapsed, streamDoneGrace)
	}
	if out := w.Body.String(); !strings.Contains(out, "data: [DONE]") {
		t.Errorf("terminal marker not relayed to client: %q", out)
	}
	rb := h.usage.(*usage.RingBuffer)
	entry, ok := rb.ByID("test-done-linger")
	if !ok || entry.Status != "success" || entry.Decision != "success" {
		t.Fatalf("expected post-[DONE] forced close to remain success, got ok=%v entry=%+v", ok, entry)
	}
}

type failingStreamReader struct {
	chunks []string
	idx    int
	err    error
}

func (f *failingStreamReader) Read(p []byte) (int, error) {
	if f.idx < len(f.chunks) {
		n := copy(p, f.chunks[f.idx])
		f.idx++
		return n, nil
	}
	return 0, f.err
}

func TestStreamResponse_UpstreamErrorDoesNotForgeDone(t *testing.T) {
	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	w := httptest.NewRecorder()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(&failingStreamReader{
			chunks: []string{"data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"},
			err:    errors.New("upstream connection reset"),
		}),
	}

	h.streamResponse(w, resp, "gpt-4", sseSelectedKey(), 5, []byte("{}"), false, "req-err-stream", nil, "", combo.EntryFormatOpenAI, "", "")

	out := w.Body.String()
	if strings.Contains(out, "data: [DONE]") || strings.Contains(out, `"finish_reason":"stop"`) {
		t.Fatalf("upstream read error must NOT forge terminal marker: %q", out)
	}
	rb := h.usage.(*usage.RingBuffer)
	entry, ok := rb.ByID("req-err-stream")
	if !ok {
		t.Fatal("expected usage entry recorded")
	}
	if entry.Status != "error" || entry.Decision != "upstream stream interrupted" {
		t.Fatalf("unexpected usage entry: status=%q decision=%q err=%q", entry.Status, entry.Decision, entry.Error)
	}
}

func TestStreamResponsesAsChat_UpstreamErrorDoesNotForgeDone(t *testing.T) {
	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	w := httptest.NewRecorder()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(&failingStreamReader{
			chunks: []string{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"},
			err:    errors.New("upstream pipe broken"),
		}),
	}

	h.streamResponsesAsChat(w, resp, "muse-1.2", sseSelectedKey(), 5, []byte("{}"), "req-err-r2c", nil, "", "", "")

	out := w.Body.String()
	if strings.Contains(out, "data: [DONE]") || strings.Contains(out, `"finish_reason":"stop"`) {
		t.Fatalf("responses→chat upstream read error must NOT forge terminal marker: %q", out)
	}
	rb := h.usage.(*usage.RingBuffer)
	entry, ok := rb.ByID("req-err-r2c")
	if !ok {
		t.Fatal("expected usage entry recorded")
	}
	if entry.Status != "error" || entry.Decision != "upstream stream interrupted" {
		t.Fatalf("unexpected usage entry: status=%q decision=%q err=%q", entry.Status, entry.Decision, entry.Error)
	}
}

func TestStreamResponse_TrailingRemainingCountsContentSplit(t *testing.T) {
	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	w := httptest.NewRecorder()
	// 末尾无换行符的 chunk 会落入 sb.Remaining()。
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(`data: {"id":"c1","choices":[{"delta":{"content":"hello world!!","reasoning_content":"think!!!"}}]}`)),
	}

	h.streamResponse(w, resp, "gpt-4", sseSelectedKey(), 5, []byte("{}"), false, "req-rem-split", nil, "", combo.EntryFormatOpenAI, "", "")

	rb := h.usage.(*usage.RingBuffer)
	entry, ok := rb.ByID("req-rem-split")
	if !ok {
		t.Fatal("expected usage entry")
	}
	if entry.Status != "success" {
		t.Fatalf("expected success status, got %q", entry.Status)
	}
	if entry.OutputTokens <= 0 {
		t.Fatalf("expected OutputTokens > 0 from trailing remaining chunk, got %d", entry.OutputTokens)
	}
	if !strings.Contains(w.Body.String(), "hello world!!") {
		t.Fatalf("expected trailing remaining flushed to client, got %q", w.Body.String())
	}
}

type countCloseReader struct {
	r          io.Reader
	closeCount atomic.Int32
}

func (c *countCloseReader) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func (c *countCloseReader) Close() error {
	c.closeCount.Add(1)
	return nil
}

func TestStreamResponse_NormalEOFDoesNotDoubleClose(t *testing.T) {
	h := newTestHandlerWithCustomProvider(t, sseTestProvider("http://localhost:9999"),
		config.RotationConfig{Strategy: "fill-first", MaxRetries: 0, BackoffMaxSec: 300})
	body := &countCloseReader{
		r: strings.NewReader("data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"),
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       body,
	}
	w := httptest.NewRecorder()
	h.streamResponse(w, resp, "gpt-4", sseSelectedKey(), 5, []byte("{}"), false, "req-eof-once", nil, "", combo.EntryFormatOpenAI, "", "")

	// 等待超过 streamDoneGrace，确保即使定时器曾被武装也不会在正常 EOF 返回后二次或异步关闭。
	time.Sleep(streamDoneGrace + 150*time.Millisecond)
	if got := body.closeCount.Load(); got != 1 {
		t.Fatalf("expected resp.Body.Close() called exactly once, got %d", got)
	}
	rb := h.usage.(*usage.RingBuffer)
	entry, ok := rb.ByID("req-eof-once")
	if !ok || entry.Status != "success" || entry.Decision != "success" {
		t.Fatalf("expected success usage entry, got ok=%v entry=%+v", ok, entry)
	}
}
