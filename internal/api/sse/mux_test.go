package sse

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakePetSource struct {
	snap []byte
	ch   chan []byte
}

func (f *fakePetSource) SnapshotJSON() ([]byte, error) {
	return f.snap, nil
}

func (f *fakePetSource) SubscribeJSON() (<-chan []byte, func()) {
	return f.ch, func() {}
}

type fakeApprovalSource struct {
	validSession string
	validToken   string
	pending      []ApprovalSSEFrame
	ch           chan ApprovalSSEFrame
}

func (f *fakeApprovalSource) ValidateWindowToken(tok string) bool {
	return tok != "" && tok == f.validToken
}

func (f *fakeApprovalSource) ValidateUISession(sid string) bool {
	return sid != "" && sid == f.validSession
}

func (f *fakeApprovalSource) PendingFrames() []ApprovalSSEFrame {
	return f.pending
}

func (f *fakeApprovalSource) SubscribeFrames() (<-chan ApprovalSSEFrame, func()) {
	return f.ch, func() {}
}

func TestMultiplexedEvents_SecurityAndStreaming(t *testing.T) {
	petSrc := &fakePetSource{
		snap: []byte(`{"baseAnimation":"idle"}`),
		ch:   make(chan []byte, 4),
	}
	aprSrc := &fakeApprovalSource{
		validSession: "ui-sess-123",
		validToken:   "win-tok-456",
		pending: []ApprovalSSEFrame{
			{Event: "approval-required", Data: []byte(`{"type":"approval-required","request":{"approvalId":"apr_1"}}`)},
		},
		ch: make(chan ApprovalSSEFrame, 4),
	}

	h := NewHandler(nil)
	h.SetPetSource(petSrc)
	h.SetApprovalSource(aprSrc)

	mux := http.NewServeMux()
	mux.HandleFunc("/events", h.streamMultiplexedEvents)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. approvals-only without UI session -> 403 Forbidden
	resp403, err := http.Get(srv.URL + "/events?topics=approvals")
	if err != nil {
		t.Fatalf("GET approvals-only: %v", err)
	}
	resp403.Body.Close()
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without UI session, got %d", resp403.StatusCode)
	}

	// 2. approvals-only with Authorization header even with valid cookie -> 403 Forbidden
	reqAuth, _ := http.NewRequest(http.MethodGet, srv.URL+"/events?topics=approvals", nil)
	reqAuth.Header.Set("Authorization", "Bearer fake-token")
	reqAuth.AddCookie(&http.Cookie{Name: uiSessionCookieName, Value: "ui-sess-123"})
	respAuth, err := http.DefaultClient.Do(reqAuth)
	if err != nil {
		t.Fatalf("GET approvals with Authorization: %v", err)
	}
	respAuth.Body.Close()
	if respAuth.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 with Authorization header, got %d", respAuth.StatusCode)
	}

	// 3. Multi-topic stream with valid cookie receives both pet:state and approvals:approval-required
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events?topics=pet,approvals", nil)
	req.AddCookie(&http.Cookie{Name: uiSessionCookieName, Value: "ui-sess-123"})

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET multiplexed /events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	gotPet := false
	gotApproval := false
	var lastEvent string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			lastEvent = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			data := strings.TrimPrefix(line, "data: ")
			if lastEvent == "pet:state" && strings.Contains(data, `"baseAnimation":"idle"`) {
				gotPet = true
			}
			if lastEvent == "approvals:approval-required" && strings.Contains(data, `"approvalId":"apr_1"`) {
				gotApproval = true
			}
		}
		if gotPet && gotApproval {
			break
		}
	}
	if !gotPet {
		t.Fatalf("expected pet:state frame on /events")
	}
	if !gotApproval {
		t.Fatalf("expected approvals:approval-required frame on /events")
	}
}
