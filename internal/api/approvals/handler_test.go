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

	sid, err := b.IssueUISession()
	if err != nil {
		t.Fatalf("IssueUISession failed: %v", err)
	}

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
	r1.Host = "127.0.0.1:20102"
	r1.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	r1.Header.Set("Authorization", "Bearer secret-harness-token")
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, r1)
	if w1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Authorization header, got %d", w1.Code)
	}

	// 1b. 多值 Authorization 头（空首值 + Bearer 次值）同样必须返回 403
	r1b := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r1b.Host = "127.0.0.1:20102"
	r1b.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	r1b.Header.Add("Authorization", "")
	r1b.Header.Add("Authorization", "Bearer bypassed")
	w1b := httptest.NewRecorder()
	router.ServeHTTP(w1b, r1b)
	if w1b.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for multi-value Authorization header, got %d", w1b.Code)
	}

	// 2. 非法 Sec-Fetch-Site 必须返回 403
	r2 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r2.Host = "127.0.0.1:20102"
	r2.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	r2.Header.Set("Sec-Fetch-Site", "cross-site")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, r2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site, got %d", w2.Code)
	}

	// 3. 非回环 Origin / 端口不匹配 / 非 http(s) scheme 必须返回 403
	for _, badOrigin := range []string{
		"https://evil.example.com",
		"http://127.0.0.1:9999",
		"file://localhost:20102",
		"javascript://127.0.0.1:20102",
	} {
		r3 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
		r3.Host = "127.0.0.1:20102"
		r3.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
		r3.Header.Set("Origin", badOrigin)
		w3 := httptest.NewRecorder()
		router.ServeHTTP(w3, r3)
		if w3.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for bad Origin %q, got %d", badOrigin, w3.Code)
		}
	}

	// 3b. 无 UI session Cookie 且无窗口令牌必须返回 403
	rNoSess := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	rNoSess.Host = "127.0.0.1:20102"
	wNoSess := httptest.NewRecorder()
	router.ServeHTTP(wNoSess, rNoSess)
	if wNoSess.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without ui session cookie or window token, got %d", wNoSess.Code)
	}

	// 3c. 伪造 X-UI-Approval-Token 即使有合法 Cookie 也必须返回 403
	rBadTok := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	rBadTok.Host = "127.0.0.1:20102"
	rBadTok.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	rBadTok.Header.Set(UIApprovalTokenHeader, "forged-token")
	wBadTok := httptest.NewRecorder()
	router.ServeHTTP(wBadTok, rBadTok)
	if wBadTok.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for forged window token, got %d", wBadTok.Code)
	}

	// 3d. POST /resolve 缺失 Origin 必须返回 403
	bodyEmptyOrigin, _ := json.Marshal(map[string]any{"approved": true, "nonce": "any"})
	rNoOrigin := httptest.NewRequest(http.MethodPost, "/approvals/"+req.ApprovalID+"/resolve", bytes.NewReader(bodyEmptyOrigin))
	rNoOrigin.Host = "127.0.0.1:20102"
	rNoOrigin.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	wNoOrigin := httptest.NewRecorder()
	router.ServeHTTP(wNoOrigin, rNoOrigin)
	if wNoOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for POST /resolve missing Origin, got %d", wNoOrigin.Code)
	}

	// 4. resolve 错 nonce 必须返回 403
	bodyWrong, _ := json.Marshal(map[string]any{"approved": true, "nonce": "bad-nonce"})
	r4 := httptest.NewRequest(http.MethodPost, "/approvals/"+req.ApprovalID+"/resolve", bytes.NewReader(bodyWrong))
	r4.Host = "127.0.0.1:20102"
	r4.Header.Set("Origin", "http://127.0.0.1:20102")
	r4.Header.Set("Sec-Fetch-Site", "same-origin")
	r4.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	w4 := httptest.NewRecorder()
	router.ServeHTTP(w4, r4)
	if w4.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong nonce, got %d", w4.Code)
	}

	// 5. 使用合法 UI session Cookie 获取 pending，并使用原生窗口令牌 + 匹配 Origin + 正确 nonce resolve 成功
	r5 := httptest.NewRequest(http.MethodGet, "/approvals/pending", nil)
	r5.Host = "127.0.0.1:20102"
	r5.Header.Set("Origin", "http://127.0.0.1:20102")
	r5.Header.Set("Sec-Fetch-Site", "same-origin")
	r5.AddCookie(&http.Cookie{Name: UISessionCookieName, Value: sid})
	w5 := httptest.NewRecorder()
	router.ServeHTTP(w5, r5)
	if w5.Code != http.StatusOK {
		t.Fatalf("expected 200 for pending, got %d: %s", w5.Code, w5.Body.String())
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
	r6.Host = "127.0.0.1:20102"
	r6.Header.Set("Origin", "http://localhost:20102")
	r6.Header.Set("Sec-Fetch-Site", "same-origin")
	r6.Header.Set(UIApprovalTokenHeader, b.WindowToken())
	w6 := httptest.NewRecorder()
	router.ServeHTTP(w6, r6)
	if w6.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid resolve with window token, got %d: %s", w6.Code, w6.Body.String())
	}
}
