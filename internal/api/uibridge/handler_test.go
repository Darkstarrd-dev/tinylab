package uibridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	domainui "github.com/tinylab/tinylab/internal/uibridge"
)

func newTestRouter(b *domainui.Bridge) *chi.Mux {
	r := chi.NewRouter()
	h := NewHandler(b)
	r.Route("/api", func(r chi.Router) {
		h.Register(r)
	})
	return r
}

func TestUIHandler_RejectsBearerAndCrossOrigin(t *testing.T) {
	b := domainui.NewBridge()
	r := newTestRouter(b)

	// 1. 拒绝携带 Authorization: Bearer 的 events/ack/state 请求
	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/ui/events", ""},
		{http.MethodPost, "/api/ui/ack", `{"clientId":"x","commandId":"y","ok":true}`},
		{http.MethodPost, "/api/ui/state", `{"clientId":"x","state":{"page":"monitor"}}`},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:7700"+tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:7700"
		req.Header.Set("Origin", "http://127.0.0.1:7700")
		req.Header.Set("Authorization", "Bearer fake-ai-token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s with Bearer: got %d, want 403", tc.method, tc.path, w.Code)
		}
	}

	// 2. 拒绝跨源 Origin / Sec-Fetch-Site
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7700/api/ui/ack", strings.NewReader(`{"clientId":"x","commandId":"y","ok":true}`))
	req.Host = "127.0.0.1:7700"
	req.Header.Set("Origin", "http://evil.example.com")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("cross-origin POST /api/ui/ack: got %d, want 403", w.Code)
	}

	// 3. POST 缺少 Origin 亦拒绝
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7700/api/ui/state", strings.NewReader(`{"clientId":"x","state":{"page":"monitor"}}`))
	req2.Host = "127.0.0.1:7700"
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Errorf("missing origin POST /api/ui/state: got %d, want 403", w2.Code)
	}

	// 4. 拒绝未知 clientId 的 ack 与 state 更新
	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7700/api/ui/ack", strings.NewReader(`{"clientId":"unknown","commandId":"c1","ok":true}`))
	req3.Host = "127.0.0.1:7700"
	req3.Header.Set("Origin", "http://127.0.0.1:7700")
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusForbidden {
		t.Errorf("unknown clientId POST /api/ui/ack: got %d, want 403", w3.Code)
	}
}

func TestUIHandler_SSEConnectDispatchAckAndState(t *testing.T) {
	b := domainui.NewBridge(domainui.WithAckTimeout(2 * time.Second))
	srv := httptest.NewServer(newTestRouter(b))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/ui/events?kind=webview&page=monitor&hasPlayground=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status=%d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	readEvent := func() (string, string) {
		var evName, dataLine string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read SSE failed: %v", err)
			}
			line = strings.TrimSpace(line)
			if line == "" {
				if evName != "" || dataLine != "" {
					return evName, dataLine
				}
				continue
			}
			if strings.HasPrefix(line, "event:") {
				evName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
	}

	ev, data := readEvent()
	if ev != "connected" {
		t.Fatalf("expected connected event, got %q", ev)
	}
	var connPayload struct {
		ClientID string `json:"clientId"`
	}
	if err := json.Unmarshal([]byte(data), &connPayload); err != nil || connPayload.ClientID == "" {
		t.Fatalf("invalid connected payload: %s", data)
	}

	// 启动异步 Dispatch，验证 SSE 收到 command 并经 POST /api/ui/ack 完成回执回路
	ackDone := make(chan domainui.Ack, 1)
	errDone := make(chan error, 1)
	go func() {
		ack, err := b.Dispatch(ctx, domainui.Command{Type: "navigate", Target: "combos"})
		if err != nil {
			errDone <- err
			return
		}
		ackDone <- ack
	}()

	ev2, data2 := readEvent()
	if ev2 != "command" {
		t.Fatalf("expected command event, got %q", ev2)
	}
	var cmd domainui.Command
	if err := json.Unmarshal([]byte(data2), &cmd); err != nil {
		t.Fatalf("invalid command json: %v", err)
	}

	ackBody, _ := json.Marshal(domainui.Ack{
		CommandID: cmd.ID,
		ClientID:  connPayload.ClientID,
		OK:        true,
		State:     &domainui.UIState{Page: "combos", OpenModals: []string{}, HasPlayground: true},
	})
	ackReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/ui/ack", bytes.NewReader(ackBody))
	ackReq.Header.Set("Origin", srv.URL)
	ackReq.Header.Set("Content-Type", "application/json")
	ackResp, err := http.DefaultClient.Do(ackReq)
	if err != nil || ackResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/ui/ack failed: resp=%v err=%v", ackResp, err)
	}
	ackResp.Body.Close()

	select {
	case err := <-errDone:
		t.Fatalf("Dispatch returned error: %v", err)
	case ack := <-ackDone:
		if !ack.OK || ack.State == nil || ack.State.Page != "combos" {
			t.Fatalf("unexpected ack: %+v", ack)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Dispatch ack")
	}

	// 验证 POST /api/ui/state 与 GET /api/ui/state
	stateBody := `{"clientId":"` + connPayload.ClientID + `","state":{"page":"endpoint","subPage":"freehub","openModals":["settings.pet"],"hasPlayground":true}}`
	stReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/ui/state", strings.NewReader(stateBody))
	stReq.Header.Set("Origin", srv.URL)
	stReq.Header.Set("Content-Type", "application/json")
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/ui/state failed: %v %v", stResp, err)
	}
	stResp.Body.Close()

	getResp, err := http.Get(srv.URL + "/api/ui/state")
	if err != nil || getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ui/state failed: %v %v", getResp, err)
	}
	defer getResp.Body.Close()
	var snap domainui.Snapshot
	if err := json.NewDecoder(getResp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if snap.ActiveClients != 1 || snap.Primary == nil || snap.Primary.State.Page != "endpoint" || snap.Primary.State.SubPage != "freehub" {
		t.Fatalf("unexpected state snapshot: %+v", snap)
	}
}
