package proxy

import (
	"net/http"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

func TestRecordUsage_AssistantRoutesToBuiltinBufferAndKeepsSource(t *testing.T) {
	proxyBuf := usage.New(16)
	builtinBuf := usage.New(16)
	h := New(nil, nil, nil, proxyBuf, nil, nil, 30)
	h.SetPgUsage(builtinBuf)

	sel := &rotation.SelectedKey{
		Provider: config.Provider{ID: "p1", Name: "Alpha"},
		Key:      config.Key{ID: "k1", Key: "sk-test"},
		KeyName:  "default",
	}

	reqHdr := make(http.Header)
	reqHdr.Set("X-TinyLab-Source", "assistant")
	h.recordUsage("req-ast-1", "Alpha", "gpt-4o", sel, "ok", 100, 20, 10, 5, "", nil, nil, nil, 200, reqHdr, "https://example.com", "gpt-4o", "", "", "")

	if got := len(proxyBuf.All()); got != 0 {
		t.Fatalf("assistant request polluted external proxy buffer (len=%d)", got)
	}
	entries := builtinBuf.All()
	if len(entries) != 1 {
		t.Fatalf("expected assistant request in builtin buffer, got len=%d", len(entries))
	}
	if entries[0].Source != "assistant" {
		t.Fatalf("expected preserved source=assistant, got %+v", entries)
	}
}
