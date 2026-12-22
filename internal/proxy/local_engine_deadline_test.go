package proxy

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/usage"
)

// localEngineDeadlineWriter simulates a server write deadline while retaining
// httptest's response recording. It lets the slow-upstream regression exercise
// the actual ResponseController deadline contract without a real engine.
type localEngineDeadlineWriter struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	deadline  time.Time
	deadlines []time.Time
}

func (w *localEngineDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	w.deadline = deadline
	w.deadlines = append(w.deadlines, deadline)
	w.mu.Unlock()
	return nil
}

func (w *localEngineDeadlineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	deadline := w.deadline
	w.mu.Unlock()
	if !deadline.IsZero() && time.Now().After(deadline) {
		return 0, errors.New("write deadline exceeded")
	}
	return w.ResponseRecorder.Write(p)
}

type localEngineFailingWriter struct {
	*httptest.ResponseRecorder
}

func (w *localEngineFailingWriter) Write([]byte) (int, error) {
	return 0, errors.New("client write failed")
}

func localEngineNoKeyDeadlineConfig(upstreamURL string) *config.Config {
	cfg := localEngineTestConfig(upstreamURL)
	cfg.Providers = cfg.Providers[:1]
	cfg.Providers[0].Keys = []config.Key{{ID: "disabled", Key: "sk-disabled", IsActive: false}}
	cfg.Combos = nil
	cfg.QuickSlots = nil
	return cfg
}

func TestLocalEngineNoKeyNonStreamSlowUpstreamClearsDeadline(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 64<<10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	h, _ := newLocalEngineTestHandler(localEngineNoKeyDeadlineConfig(upstream.URL))
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{
		managed: map[string]bool{"local": true},
		budget:  20 * time.Millisecond,
	})
	body := []byte(`{"model":"local/m1"}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	w := &localEngineDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	ok, _ := h.forwardWithRetry(w, req, "local", "m1", "/v1/chat/completions", body, map[string]any{"model": "m1"}, false, 0, "", "Local", combo.EntryFormatOpenAI, "", "")
	if !ok || w.Code != http.StatusOK {
		t.Fatalf("forward result ok=%v status=%d body=%s", ok, w.Code, w.Body.String())
	}
	if !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatalf("non-streaming body was truncated: got=%d want=%d", w.Body.Len(), len(payload))
	}
	if got := w.Header().Get("Content-Length"); got != strconv.Itoa(len(payload)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(payload))
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.deadlines) < 3 {
		t.Fatalf("cold-start deadlines = %+v, want clear/finite/clear", w.deadlines)
	}
	if !w.deadlines[0].IsZero() || w.deadlines[1].IsZero() || !w.deadlines[len(w.deadlines)-1].IsZero() {
		t.Fatalf("cold-start deadlines = %+v, want clear/finite/clear", w.deadlines)
	}
}

func TestLocalEngineNoKeyNonStreamRecordsCopyError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "7")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("payload"))
	}))
	defer upstream.Close()

	h, _ := newLocalEngineTestHandler(localEngineNoKeyDeadlineConfig(upstream.URL))
	h.SetLocalEngineEnsurer(&fakeLocalEngineEnsurer{managed: map[string]bool{"local": true}})
	body := []byte(`{"model":"local/m1"}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	w := &localEngineFailingWriter{ResponseRecorder: httptest.NewRecorder()}
	ok, reqID := h.forwardWithRetry(w, req, "local", "m1", "/v1/chat/completions", body, map[string]any{"model": "m1"}, false, 0, "", "Local", combo.EntryFormatOpenAI, "", "")
	if !ok || w.Code != http.StatusOK {
		t.Fatalf("forward result ok=%v status=%d", ok, w.Code)
	}
	rb, ok := h.usage.(*usage.RingBuffer)
	if !ok {
		t.Fatalf("usage recorder has type %T, want *usage.RingBuffer", h.usage)
	}
	entry, found := rb.ByID(reqID)
	if !found {
		t.Fatalf("usage entry %q was not recorded", reqID)
	}
	if entry.Status != "error" || !strings.Contains(entry.Error, "client write failed") {
		t.Fatalf("usage entry status=%q error=%q, want copy error", entry.Status, entry.Error)
	}
}
