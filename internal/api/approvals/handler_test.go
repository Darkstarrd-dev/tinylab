package approvals

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/approval"
)

func setupTestRouter(b *approval.Broker) http.Handler {
	r := chi.NewRouter()
	NewHandler(b).RegisterRoutes(r)
	return r
}

func TestApprovalsSecurityGuard(t *testing.T) {
	b := approval.NewBroker(approval.BrokerOptions{Timeout: 5 * time.Second})
	_, unsub := b.Subscribe()
	defer unsub()

	req, err := b.Submit(context.Background(), approval.Request{
		Source:   "mcp",
		ToolName: "provider_delete",
		Risk:     approval.RiskHigh,
	}, nil)
	if err != nil {
		t.Fatalf("submit failed: %v", err)
	}

	router := setupTestRouter(b)

	// 1. 携带 Authorization 头必须返回 403
	r1 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r1.Header.Set("Authorization", "Bearer secret-harness-token")
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, r1)
	if w1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Authorization header, got %d", w1.Code)
	}

	// 2. 非法 Sec-Fetch-Site 必须返回 403
	r2 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r2.Header.Set("Sec-Fetch-Site", "cross-site")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, r2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site, got %d", w2.Code)
	}

	// 3. 非回环 Origin 必须返回 403
	r3 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r3.Header.Set("Origin", "https://evil.example.com")
	w3 := httptest.NewRecorder()
	router.ServeHTTP(w3, r3)
	if w3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Origin, got %d", w3.Code)
	}

	// 4. resolve 无 nonce 或错 nonce 必须返回 403
	bodyWrong, _ := json.Marshal(map[string]any{"approved": true, "nonce": "bad-nonce"})
	r4 := httptest.NewRequest(http.MethodPost, "/approvals/"+req.ApprovalID+"/resolve", bytes.NewReader(bodyWrong))
	w4 := httptest.NewRecorder()
	router.ServeHTTP(w4, r4)
	if w4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong nonce, got %d", w4.Code)
	}

	// 5. 正常获取 pending 并使用正确 nonce resolve 成功
	r5 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r5.Header.Set("Origin", "http://127.0.0.1:20102")
	r5.Header.Set("Sec-Fetch-Site", "same-origin")
	w5 := httptest.NewRecorder()
	router.ServeHTTP(w5, r5)
	if w5.Code != http.StatusOK {
		t.Fatalf("expected 200 for pending, got %d", w5.Code)
	}
	var pendResp struct {
		Pending []approval.UIRequest `json:"pending"`
	}
	if err := json.NewDecoder(w5.Body).Decode(&pendResp); err != nil {
		t.Fatalf("decode pending failed: %v", err)
	}
	if len(pendResp.Pending) != 1 || pendResp.Pending[0].UIConfirmNonce == "" {
		t.Fatalf("expected 1 pending item with nonce, got %+v", pendResp.Pending)
	}

	bodyOK, _ := json.Marshal(map[string]any{
		"approved": true,
		"nonce":    pendResp.Pending[0].UIConfirmNonce,
		"reason":   "user confirmed",
	})
	r6 := httptest.NewRequest(http.MethodPost, "/approvals/"+req.ApprovalID+"/resolve", bytes.NewReader(bodyOK))
	w6 := httptest.NewRecorder()
	router.ServeHTTP(w6, r6)
	if w6.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid resolve, got %d: %s", w6.Code, w6.Body.String())
	}
}
