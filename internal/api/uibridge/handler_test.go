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
	"github.com/tinylab/tinylab/internal/api/approvals"
	"github.com/tinylab/tinylab/internal/approval"
	domainui "github.com/tinylab/tinylab/internal/uibridge"
)

func newTestRouterWithBroker(b *domainui.Bridge, broker *approval.Broker) *chi.Mux {
	r := chi.NewRouter()
	h := NewHandler(b, broker)
	r.Route("/api", func(r chi.Router) {
		h.Register(r)
	})
	return r
}

func readSSEEvent(t *testing.T, reader *bufio.Reader) (string, string) {
	t.Helper()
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

func TestUIHandler_RejectsNoSessionBearerAndCrossOrigin(t *testing.T) {
	b := domainui.NewBridge()
	broker := approval.NewBroker(approval.BrokerOptions{})
	sid, err := broker.IssueUISession()
	if err != nil {
		t.Fatal(err)
	}
	r := newTestRouterWithBroker(b, broker)

	// 1. 无 tinylab_ui_session / X-UI-Approval-Token 访问全部 /api/ui/* 端点一律 403
	allEndpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/ui/state", ""},
		{http.MethodGet, "/api/ui/events", ""},
		{http.MethodPost, "/api/ui/ack", `{"clientId":"x","commandId":"y","ok":true}`},
		{http.MethodPost, "/api/ui/state", `{"clientId":"x","state":{"page":"monitor"}}`},
	}
	for _, tc := range allEndpoints {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:7700"+tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:7700"
		req.Header.Set("Origin", "http://127.0.0.1:7700")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s without ui session: got %d, want 403", tc.method, tc.path, w.Code)
		}
	}

	// 2. 错误的 X-UI-Approval-Token 即使同时带有效 Cookie 也必须拒绝（fail-closed）
	reqBadTok := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7700/api/ui/state", nil)
	reqBadTok.Host = "127.0.0.1:7700"
	reqBadTok.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	reqBadTok.Header.Set(approvals.UIApprovalTokenHeader, "wrong-token")
	wBadTok := httptest.NewRecorder()
	r.ServeHTTP(wBadTok, reqBadTok)
	if wBadTok.Code != http.StatusForbidden {
		t.Fatalf("invalid window token must be 403, got %d", wBadTok.Code)
	}

	// 3. 拒绝携带 Authorization: Bearer
	for _, tc := range allEndpoints {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:7700"+tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:7700"
		req.Header.Set("Origin", "http://127.0.0.1:7700")
		req.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
		req.Header.Set("Authorization", "Bearer fake-ai-token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s with Bearer: got %d, want 403", tc.method, tc.path, w.Code)
		}
	}

	// 4. 拒绝跨源 Origin / missing Origin on POST / 未知 clientId
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7700/api/ui/ack", strings.NewReader(`{"clientId":"x","commandId":"y","ok":true}`))
	reqCross.Host = "127.0.0.1:7700"
	reqCross.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	reqCross.Header.Set("Origin", "http://evil.example.com")
	wCross := httptest.NewRecorder()
	r.ServeHTTP(wCross, reqCross)
	if wCross.Code != http.StatusForbidden {
		t.Errorf("cross-origin POST /api/ui/ack: got %d, want 403", wCross.Code)
	}

	reqNoOrigin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7700/api/ui/state", strings.NewReader(`{"clientId":"x","state":{"page":"monitor"}}`))
	reqNoOrigin.Host = "127.0.0.1:7700"
	reqNoOrigin.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	wNoOrigin := httptest.NewRecorder()
	r.ServeHTTP(wNoOrigin, reqNoOrigin)
	if wNoOrigin.Code != http.StatusForbidden {
		t.Errorf("missing origin POST /api/ui/state: got %d, want 403", wNoOrigin.Code)
	}

	reqUnknown := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7700/api/ui/ack", strings.NewReader(`{"clientId":"unknown","commandId":"c1","ok":true}`))
	reqUnknown.Host = "127.0.0.1:7700"
	reqUnknown.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	reqUnknown.Header.Set("Origin", "http://127.0.0.1:7700")
	wUnknown := httptest.NewRecorder()
	r.ServeHTTP(wUnknown, reqUnknown)
	if wUnknown.Code != http.StatusForbidden {
		t.Errorf("unknown clientId POST /api/ui/ack: got %d, want 403", wUnknown.Code)
	}
}

func TestUIHandler_PreventsClientIDHijackAndWebViewSpoofing(t *testing.T) {
	b := domainui.NewBridge(domainui.WithAckTimeout(2 * time.Second))
	broker := approval.NewBroker(approval.BrokerOptions{})
	sid, err := broker.IssueUISession()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newTestRouterWithBroker(b, broker))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. 普通浏览器即便传入 ?kind=webview 也必须被降级为 browser
	req1, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/ui/events?kind=webview&page=monitor", nil)
	req1.Header.Set("Origin", srv.URL)
	req1.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp1.Body.Close()

	ev1, data1 := readSSEEvent(t, bufio.NewReader(resp1.Body))
	if ev1 != "ready" {
		t.Fatalf("expected ready event, got %q", ev1)
	}
	var ready1 struct {
		ClientID string `json:"clientId"`
		Kind     string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(data1), &ready1); err != nil || ready1.ClientID == "" {
		t.Fatalf("invalid ready payload: %s", data1)
	}
	if ready1.Kind != domainui.ClientKindBrowser {
		t.Fatalf("spoofed kind=webview without window token must degrade to browser, got %q", ready1.Kind)
	}

	// 2. 第二个连接携带 ?clientId=<ready1.ClientID> 不得踢掉现有连接
	req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/ui/events?clientId="+ready1.ClientID, nil)
	req2.Header.Set("Origin", srv.URL)
	req2.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	_, data2 := readSSEEvent(t, bufio.NewReader(resp2.Body))
	var ready2 struct {
		ClientID string `json:"clientId"`
	}
	_ = json.Unmarshal([]byte(data2), &ready2)
	if ready2.ClientID == ready1.ClientID {
		t.Fatalf("server must ignore caller-supplied clientId, got duplicate %q", ready2.ClientID)
	}
	if !b.HasClient(ready1.ClientID) || !b.HasClient(ready2.ClientID) {
		t.Fatalf("existing client must not be kicked by hijack attempt (active=%d)", b.ActiveClients())
	}

	// 3. GET /api/ui/state 响应绝不泄露 clientId
	stReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/ui/state", nil)
	stReq.AddCookie(&http.Cookie{Name: approvals.UISessionCookieName, Value: sid})
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ui/state failed: %v %v", stResp, err)
	}
	defer stResp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(stResp.Body)
	rawState := buf.String()
	if strings.Contains(rawState, "clientId") || strings.Contains(rawState, ready1.ClientID) || strings.Contains(rawState, ready2.ClientID) {
		t.Fatalf("GET /api/ui/state leaked clientId: %s", rawState)
	}

	// 4. 持有真实 WebView2 X-UI-Approval-Token 的连接获得 webview 身份
	winTok := broker.WindowToken()
	req3, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/ui/events?page=combos", nil)
	req3.Header.Set("Origin", srv.URL)
	req3.Header.Set(approvals.UIApprovalTokenHeader, winTok)
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	ev3, data3 := readSSEEvent(t, bufio.NewReader(resp3.Body))
	if ev3 != "ready" {
		t.Fatalf("expected ready event for webview, got %q", ev3)
	}
	var ready3 struct {
		ClientID string `json:"clientId"`
		Kind     string `json:"kind"`
	}
	_ = json.Unmarshal([]byte(data3), &ready3)
	if ready3.Kind != domainui.ClientKindWebView {
		t.Fatalf("verified WebView2 token must receive webview kind, got %q", ready3.Kind)
	}
}

func TestUIHandler_SSEConnectDispatchAckAndState(t *testing.T) {
	b := domainui.NewBridge(domainui.WithAckTimeout(2 * time.Second))
	broker := approval.NewBroker(approval.BrokerOptions{})
	winTok := broker.WindowToken()
	srv := httptest.NewServer(newTestRouterWithBroker(b, broker))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/ui/events?page=monitor&hasPlayground=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", srv.URL)
	req.Header.Set(approvals.UIApprovalTokenHeader, winTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status=%d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	ev, data := readSSEEvent(t, reader)
	if ev != "ready" {
		t.Fatalf("expected ready event, got %q", ev)
	}
	var connPayload struct {
		ClientID string `json:"clientId"`
		Kind     string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(data), &connPayload); err != nil || connPayload.ClientID == "" {
		t.Fatalf("invalid ready payload: %s", data)
	}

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

	ev2, data2 := readSSEEvent(t, reader)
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
	ackReq.Header.Set(approvals.UIApprovalTokenHeader, winTok)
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

	stateBody := `{"clientId":"` + connPayload.ClientID + `","state":{"page":"endpoint","subPage":"freehub","openModals":["settings.pet"],"hasPlayground":true}}`
	stReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/ui/state", strings.NewReader(stateBody))
	stReq.Header.Set("Origin", srv.URL)
	stReq.Header.Set("Content-Type", "application/json")
	stReq.Header.Set(approvals.UIApprovalTokenHeader, winTok)
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/ui/state failed: %v %v", stResp, err)
	}
	stResp.Body.Close()

	getReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/ui/state", nil)
	getReq.Header.Set(approvals.UIApprovalTokenHeader, winTok)
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil || getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ui/state failed: %v %v", getResp, err)
	}
	defer getResp.Body.Close()
	var snap map[string]any
	if err := json.NewDecoder(getResp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if int(snap["activeClients"].(float64)) != 1 || snap["primaryKind"] != "webview" || snap["page"] != "endpoint" || snap["subPage"] != "freehub" {
		t.Fatalf("unexpected state snapshot: %+v", snap)
	}
}
