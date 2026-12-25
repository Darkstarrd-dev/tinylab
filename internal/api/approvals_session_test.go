package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/api/approvals"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

// TestServeUIIssuesApprovalSessionCookie 验证 P0-1：
// 1. 访问首页 GET / 下发 HttpOnly/SameSite=Strict 的 tinylab_ui_session Cookie；
// 2. HTML 响应绝不泄露 WebView2 进程内 WindowToken；
// 3. 无 Cookie 访问 /api/approvals/pending 被 403 拒绝，持该 Cookie 访问返回 200。
func TestServeUIIssuesApprovalSessionCookie(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Security.PasswordEnabled = false
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	reg := registry.New(cfg)
	logger := console.New(100)
	usageBuf := usage.New(100)
	pgUsageBuf := usage.New(50)
	qt := usage.NewQuotaTracker()
	sel := rotation.New(reg, &cfg.Rotation)
	cb := combo.New(reg)
	ph := proxy.New(reg, sel, cb, usageBuf, qt, logger, 30)

	rt := New(reg, cfg, cfgPath, usageBuf, pgUsageBuf, qt, logger, ph, func() {}, sel, cb, nil)
	broker := approval.NewBroker(approval.BrokerOptions{})
	rt.SetApprovalBroker(broker)
	handler := rt.Routes(ph)

	// 1. 无 Cookie 请求 /api/approvals/pending 必须被 403 拒绝
	rNoCookie := httptest.NewRequest(http.MethodGet, "/api/approvals/pending", nil)
	rNoCookie.Host = "127.0.0.1:20102"
	wNoCookie := httptest.NewRecorder()
	handler.ServeHTTP(wNoCookie, rNoCookie)
	if wNoCookie.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without ui session cookie, got %d", wNoCookie.Code)
	}

	// 2. GET / 下发 tinylab_ui_session HttpOnly/SameSite=Strict Cookie，且不泄露 WindowToken
	rIndex := httptest.NewRequest(http.MethodGet, "/", nil)
	rIndex.Host = "127.0.0.1:20102"
	wIndex := httptest.NewRecorder()
	handler.ServeHTTP(wIndex, rIndex)
	if wIndex.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /, got %d", wIndex.Code)
	}
	if strings.Contains(wIndex.Body.String(), broker.WindowToken()) {
		t.Fatal("index HTML must never leak process-local WebView2 WindowToken")
	}
	var uiCookie *http.Cookie
	for _, c := range wIndex.Result().Cookies() {
		if c.Name == approvals.UISessionCookieName {
			uiCookie = c
			break
		}
	}
	if uiCookie == nil || uiCookie.Value == "" {
		t.Fatalf("expected %s cookie from GET /", approvals.UISessionCookieName)
	}
	if !uiCookie.HttpOnly || uiCookie.SameSite != http.SameSiteStrictMode || uiCookie.Path != "/" {
		t.Fatalf("unexpected cookie flags: HttpOnly=%v SameSite=%v Path=%q", uiCookie.HttpOnly, uiCookie.SameSite, uiCookie.Path)
	}

	// 3. 携该 Cookie 请求 /api/approvals/pending 返回 200
	rWithCookie := httptest.NewRequest(http.MethodGet, "/api/approvals/pending", nil)
	rWithCookie.Host = "127.0.0.1:20102"
	rWithCookie.AddCookie(uiCookie)
	wWithCookie := httptest.NewRecorder()
	handler.ServeHTTP(wWithCookie, rWithCookie)
	if wWithCookie.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid ui session cookie, got %d: %s", wWithCookie.Code, wWithCookie.Body.String())
	}
}
