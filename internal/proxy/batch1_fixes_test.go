package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/rotation"
)

type closeTrackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeTrackingBody) Close() error {
	c.closed.Store(true)
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestStreamOptionsStripRetry_ClosesResponseBody(t *testing.T) {
	var firstBody *closeTrackingBody
	var callCount atomic.Int32
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		n := callCount.Add(1)
		if n == 1 {
			firstBody = &closeTrackingBody{Reader: strings.NewReader(`{"error":"unknown field stream_options"}`)}
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       firstBody,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: {\"id\":\"ok\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")),
		}, nil
	})

	provider := config.Provider{
		ID: "test", Name: "Test", Prefix: "test",
		BaseURL: "http://upstream.invalid", IsActive: true,
		InjectStreamOpts: true,
		Keys:             []config.Key{{ID: "k1", Key: "sk-1", Name: "K1", IsActive: true, Priority: 1}},
		Models:           []config.ModelDef{{ID: "gpt-4"}},
	}
	h := newTestHandlerWithCustomProvider(t, provider, config.RotationConfig{Strategy: "fill-first", MaxRetries: 2, BackoffMaxSec: 300})
	h.streamClient = &http.Client{Transport: rt}

	body := `{"model":"test/gpt-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ChatCompletions(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 after stripping stream_options, got %d body=%s", w.Code, w.Body.String())
	}
	if callCount.Load() != 2 {
		t.Fatalf("expected 2 upstream attempts, got %d", callCount.Load())
	}
	if firstBody == nil || !firstBody.closed.Load() {
		t.Fatal("expected 400 response body to be closed before stream_options strip retry")
	}
}

func TestForwardUpstream_GoogleFallsBackToUpstreamModel(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}))
	defer srv.Close()

	provider := config.Provider{
		ID: "g", Name: "Google", Prefix: "g",
		BaseURL: srv.URL, IsActive: true,
		Keys: []config.Key{{ID: "k1", Key: "gk-1", Name: "K1", IsActive: true, Priority: 1}},
	}
	h := newTestHandlerWithCustomProvider(t, provider, config.RotationConfig{Strategy: "fill-first", MaxRetries: 1, BackoffMaxSec: 300})
	sel := &rotation.SelectedKey{Provider: provider, Key: provider.Keys[0], KeyName: "K1"}

	// body 中未携带 model 字段时，应回退使用 upstreamModel。
	resp, err := h.forwardUpstream(context.Background(), sel, []byte(`{"contents":[]}`), http.Header{}, false, "/v1/generateContent", combo.EntryFormatGoogle, "gemini-2.5-pro")
	if err != nil {
		t.Fatalf("forwardUpstream google: %v", err)
	}
	_ = resp.Body.Close()
	if !strings.Contains(gotPath, "gemini-2.5-pro") {
		t.Fatalf("expected URL path to contain fallback upstreamModel gemini-2.5-pro, got %q", gotPath)
	}

	// body 中携带非空 model 字段时，优先使用 body 中的 model。
	resp2, err := h.forwardUpstream(context.Background(), sel, []byte(`{"model":"gemini-2.5-flash","contents":[]}`), http.Header{}, false, "/v1/generateContent", combo.EntryFormatGoogle, "gemini-2.5-pro")
	if err != nil {
		t.Fatalf("forwardUpstream google with body model: %v", err)
	}
	_ = resp2.Body.Close()
	if !strings.Contains(gotPath, "gemini-2.5-flash") {
		t.Fatalf("expected URL path to contain body model gemini-2.5-flash, got %q", gotPath)
	}
}
