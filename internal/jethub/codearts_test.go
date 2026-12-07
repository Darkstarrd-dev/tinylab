package jethub

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// --- P2.1: PKCE / DPoP ---

func TestGeneratePkcePair(t *testing.T) {
	p, err := GeneratePkcePair()
	if err != nil {
		t.Fatal(err)
	}
	// 48 random bytes → 64 base64url chars.
	if len(p.CodeVerifier) != 64 {
		t.Fatalf("verifier length %d, want 64", len(p.CodeVerifier))
	}
	if strings.ContainsAny(p.CodeVerifier, "+/=") {
		t.Fatalf("verifier not base64url: %q", p.CodeVerifier)
	}
	// Challenge must be SHA-256(verifier) base64url (32 bytes → 43 chars).
	if len(p.CodeChallenge) != 43 {
		t.Fatalf("challenge length %d, want 43", len(p.CodeChallenge))
	}
}

func TestDpopJwkRoundTrip(t *testing.T) {
	jwk, err := GenerateDpopKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if jwk.Kty != "EC" || jwk.Crv != "P-256" || jwk.D == "" || jwk.X == "" || jwk.Y == "" {
		t.Fatalf("unexpected jwk shape: %+v", jwk)
	}
	// JSON round trip preserves the exact field names for backup compat.
	data, err := json.Marshal(&jwk)
	if err != nil {
		t.Fatal(err)
	}
	var back DpopPrivateJwk
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.D != jwk.D || back.X != jwk.X || back.Y != jwk.Y {
		t.Fatalf("jwk round trip mismatch: %s", data)
	}
	// Restore an ECDSA key and sign with it.
	priv, err := KeyPairFromStoredJwk(back)
	if err != nil {
		t.Fatal(err)
	}
	token, err := SignDpopJws(priv, "POST", codeartsSTSURL)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("JWS must have 3 segments: %q", token)
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var h map[string]any
	if err := json.Unmarshal(header, &h); err != nil {
		t.Fatal(err)
	}
	if h["typ"] != "dpop+jwt" || h["alg"] != "ES256" {
		t.Fatalf("unexpected JWS header: %s", header)
	}
	if _, ok := h["jwk"].(map[string]any); !ok {
		t.Fatalf("header must embed the public jwk: %s", header)
	}
	// Signature decodes to exactly 64 bytes (r||s).
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("ES256 signature must be 64 raw bytes: %d %v", len(sig), err)
	}
	// iat 必须回退约 60 秒（防本机时钟偏快触发 STS5.1804）。
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		t.Fatal(err)
	}
	iat := int64(claims["iat"].(float64))
	wantIat := time.Now().Unix() - codeartsDpopIatBackoffSec
	if diff := iat - wantIat; diff < -5 || diff > 5 {
		t.Fatalf("dpop iat = %d, want around %d (now-60s)", iat, wantIat)
	}
}

func TestClassifyTokenErrorTerminal(t *testing.T) {
	// invalid_grant / ExpiredRefreshToken / STS5.1806 / "refresh token has been used" 均为终态。
	terminalCases := []*CodeArtsTokenResponse{
		{Error: "invalid_grant", ErrorCode: ""},
		{Error: "invalid_grant", ErrorCode: "ExpiredRefreshToken"},
		{Error: "", ErrorCode: "STS5.1806", ErrorMsg: "invalid refresh token"},
		{Error: "bad_request", ErrorCode: "STS5.9999", ErrorMsg: "Invalid: The Refresh Token Has Been Used"},
	}
	for _, resp := range terminalCases {
		if err := ClassifyTokenError(resp); err != ErrRefreshTokenExpired {
			t.Fatalf("terminal error misclassified (%+v), got %v", resp, err)
		}
	}
	// ⚠️ InvalidDPoPHeader 不是终态（ref cf5edab）：它只说明**这一次** DPoP proof
	// 没通过校验（时钟偏差 / proof 被判重放 / 网关抖动），与 refresh_token 还能不能
	// 用无关 —— 当终态会把材料完好的账号一步标死、重启也不自愈。
	for _, resp := range []*CodeArtsTokenResponse{
		{Error: "invalid_request", ErrorCode: "InvalidDPoPHeader"},
		{Error: "server_error", ErrorCode: "SomethingElse"},
	} {
		if err := ClassifyTokenError(resp); err == ErrRefreshTokenExpired {
			t.Fatalf("non-terminal error misclassified as terminal: %+v", resp)
		}
	}
}

// --- P2.4: SDK-HMAC-SHA256 ---

func TestSignHuaweiRequestStructure(t *testing.T) {
	signed, err := SignHuaweiRequest("AK", "SK", "ST", "POST",
		"https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions",
		[]byte(`{"a":1}`), map[string]string{"maas_type": "benefit"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"x-sdk-date", "x-sdk-content-sha256", "x-security-token", "content-type", "Authorization", "maas_type"} {
		if _, ok := signed[key]; !ok {
			t.Fatalf("signed headers missing %q: %v", key, signed)
		}
	}
	auth := signed["Authorization"]
	if !strings.HasPrefix(auth, "SDK-HMAC-SHA256 Access=AK,") {
		t.Fatalf("unexpected Authorization: %q", auth)
	}
	if !strings.Contains(auth, "SignedHeaders=content-type;maas_type;x-sdk-content-sha256;x-sdk-date;x-security-token,") {
		t.Fatalf("SignedHeaders must be sorted and include maas_type: %q", auth)
	}
	// GET requests must not carry content-type in the canonical set.
	signedGet, err := SignHuaweiRequest("AK", "SK", "ST", "GET", "https://x/y", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := signedGet["content-type"]; ok {
		t.Fatal("GET must not sign content-type")
	}
}

func TestCanonicalQueryOfSortingAndEncoding(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"?offset=0&limit=100", "limit=100&offset=0"},
		{"offset=0&limit=100", "limit=100&offset=0"},
		{"b=2&a=1&b=1", "a=1&b=1&b=2"},
		{"flag", "flag="},
		{"q=hello%20world&a=x+y", "a=x%2By&q=hello%20world"},
		{"z=100%25&a=bad%ZZ", "a=bad%25ZZ&z=100%25"},
	}
	for _, tc := range cases {
		if got := canonicalQueryOf(tc.in); got != tc.want {
			t.Errorf("canonicalQueryOf(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// 相同参数不同 wire 顺序，签名结果一致（同一秒内大概率同 dateStamp，直接验证 canonicalQueryOf 等价）。
	if canonicalQueryOf("offset=0&limit=100") != canonicalQueryOf("limit=100&offset=0") {
		t.Fatal("parameter order must not affect canonical query")
	}
}

// --- P2.4 augment ---

func newAugmentTestManager(t *testing.T) *Manager {
	t.Helper()
	m := newTestManager(t).m
	id, ref := NewAccountID("codearts")
	if err := m.AddAccount(Account{ID: id, Provider: "codearts", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	cred := &CodeArtsCredential{
		AccessKeyID: "AKTEST", SecretAccessKey: "SKTEST", SecurityToken: "STTEST",
		ExpiresAt: "2030-01-01T00:00:00Z",
	}
	credJSON, _ := json.Marshal(cred)
	if err := m.SetCredential("codearts", ref, credJSON, 9999999999999, false); err != nil {
		t.Fatal(err)
	}
	// Wire the codearts augment hook exactly like the app assembly does.
	m.SetAugmenter("codearts", m.CodeArtsAugmentHook())
	return m
}

func TestCodeArtsAugmentSignsAndInjectsBenefit(t *testing.T) {
	m := newAugmentTestManager(t)
	accID := firstCodeArtsAccount(t, m)

	// 1. 默认（未拉取远端 benefit 集合）：不得盲带 maas_type: benefit，且必须强制覆盖官方 UA。
	setCodeArtsBenefitModels(nil)
	t.Cleanup(func() { setCodeArtsBenefitModels(nil) })

	reqDefault, _ := http.NewRequest(http.MethodPost, "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions", nil)
	reqDefault.Header.Set("User-Agent", "custom-client/9.9")
	out, err := m.Augment(reqDefault, []byte(`{"model":"deepseek-v4.1-flash"}`), "jethub-codearts", accID, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"model":"deepseek-v4.1-flash"}` {
		t.Fatal("body must pass through unchanged")
	}
	if reqDefault.Header.Get("maas_type") != "" {
		t.Fatalf("default empty benefit set must NOT inject maas_type, got %q", reqDefault.Header.Get("maas_type"))
	}
	if gotUA := reqDefault.Header.Get("User-Agent"); gotUA != CodeArtsUserAgent {
		t.Fatalf("User-Agent = %q, want %q", gotUA, CodeArtsUserAgent)
	}

	// 2. 远端确认 benefit 集合后：命中模型带 maas_type: benefit，未命中不带。
	setCodeArtsBenefitModels([]string{"glm-5.3-flash"})
	req, _ := http.NewRequest(http.MethodPost, "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions", nil)
	if _, err := m.Augment(req, []byte(`{"model":"glm-5.3-flash"}`), "jethub-codearts", accID, "glm-5.3-flash"); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("maas_type") != "benefit" {
		t.Fatalf("maas_type: benefit required for cached benefit models, got %v", req.Header)
	}
	if !strings.HasPrefix(req.Header.Get("Authorization"), "SDK-HMAC-SHA256 Access=AKTEST") {
		t.Fatalf("Authorization must be the SDK signature: %q", req.Header.Get("Authorization"))
	}
	if req.Header.Get("x-security-token") != "STTEST" {
		t.Fatal("security token header missing")
	}
	if req.Header.Get("Chat-Id") == "" || req.Header.Get("Session-Id") == "" || req.Header.Get("lang") != "en" {
		t.Fatal("attribution headers missing")
	}

	// Non-benefit model → no maas_type.
	req2, _ := http.NewRequest(http.MethodPost, "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions", nil)
	if _, err := m.Augment(req2, []byte(`{}`), "jethub-codearts", accID, "GLM-5.2"); err != nil {
		t.Fatal(err)
	}
	if req2.Header.Get("maas_type") != "" {
		t.Fatal("maas_type must NOT be set for non-benefit models")
	}

	// 3. deepseek-v4.1-flash-1017 必须钳位 max_tokens / max_completion_tokens 至 65536。
	reqCap, _ := http.NewRequest(http.MethodPost, "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions", nil)
	cappedOut, err := m.Augment(reqCap, []byte(`{"model":"deepseek-v4.1-flash-1017","max_tokens":128000,"max_completion_tokens":131072}`), "jethub-codearts", accID, "deepseek-v4.1-flash-1017")
	if err != nil {
		t.Fatal(err)
	}
	var cappedDoc map[string]any
	if err := json.Unmarshal(cappedOut, &cappedDoc); err != nil {
		t.Fatal(err)
	}
	if cappedDoc["max_tokens"].(float64) != 65536 || cappedDoc["max_completion_tokens"].(float64) != 65536 {
		t.Fatalf("deepseek-v4.1-flash-1017 must clamp max_tokens to 65536, got %s", cappedOut)
	}
}

func TestCodeArtsAugmentMissingCredentialFails(t *testing.T) {
	m := newTestManager(t).m
	id, ref := NewAccountID("codearts")
	_ = m.AddAccount(Account{ID: id, Provider: "codearts", Enabled: true, CredentialRef: ref})
	req, _ := http.NewRequest(http.MethodPost, "https://x", nil)
	if _, err := m.codeartsAugment(req, []byte(`{}`), "jethub-codearts", id, "GLM-5.2"); err == nil {
		t.Fatal("expected failure when the credential is missing")
	}
}

// --- P2.2/P2.3: token exchange against a mock STS endpoint ---

func TestExchangeRefreshTokenMockSTS(t *testing.T) {
	var gotDPoP, gotGrant string
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDPoP = r.Header.Get("DPoP")
		gotGrant = r.FormValue("grant_type")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"credentials":{"access_key_id":"AK","secret_access_key":"SK","security_token":"ST","expiration":"2030-01-01T00:00:00Z"},"refresh_token":"RT2"}`))
	}))
	defer sts.Close()

	// Redirect the package-level STS URL by pointing the caller at the mock:
	// codeartsTokenRequest reads CodeArtsSTSURL, so swap it via a test hook.
	oldURL := codeartsSTSURL
	setSTSURL(sts.URL)
	defer setSTSURL(oldURL)

	jwk, _ := GenerateDpopKeyPair()
	priv, err := KeyPairFromStoredJwk(jwk)
	if err != nil {
		t.Fatal(err)
	}
	token, err := ExchangeCodeArtsRefreshToken(context.Background(), "RT1", "CV", priv)
	if err != nil {
		t.Fatal(err)
	}
	if gotGrant != "refresh_token" {
		t.Fatalf("grant_type = %q", gotGrant)
	}
	if gotDPoP == "" {
		t.Fatal("DPoP header missing")
	}
	if token.Credentials == nil || token.Credentials.AccessKeyID != "AK" || token.RefreshToken != "RT2" {
		t.Fatalf("token parse failed: %+v", token)
	}
	cred := CredentialFromTokenResponse(token, PkcePair{CodeVerifier: "CV"}, &jwk)
	if cred.AccessKeyID != "AK" || cred.CodeVerifier != "CV" || cred.DpopPrivateJwk == nil || cred.DpopPrivateJwk.D != jwk.D {
		t.Fatalf("credential assembly wrong: %+v", cred)
	}
	if !codeartsRefreshable(cred) {
		t.Fatal("credential should be refreshable")
	}
}

func TestExchangeRefreshTokenTerminalError(t *testing.T) {
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant","error_code":"ExpiredRefreshToken"}`))
	}))
	defer sts.Close()
	oldURL := codeartsSTSURL
	setSTSURL(sts.URL)
	defer setSTSURL(oldURL)

	jwk, _ := GenerateDpopKeyPair()
	priv, _ := KeyPairFromStoredJwk(jwk)
	_, err := ExchangeCodeArtsRefreshToken(context.Background(), "RT", "CV", priv)
	if err != ErrRefreshTokenExpired {
		t.Fatalf("expected ErrRefreshTokenExpired, got %v", err)
	}
}

// --- P2.6: credits against a mock snap-access ---

func TestClaimCodeArtsDailyFlow(t *testing.T) {
	m := newAugmentTestManager(t)
	var confirmCalled bool
	snap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "SDK-HMAC-SHA256 Access=AKTEST") {
			t.Errorf("unsigned or wrong request: %q", auth)
			w.WriteHeader(401)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "statistics/plugin"):
			// NOTE: the metrics endpoint uses the *snap* base; this mock serves
			// whatever path arrives.
			w.Write([]byte(`{"package":{"is_credit_package":true},"metrics":[{"name":"usageTotalPackageCredit","package_credit_remain":1000}]}`))
		case strings.Contains(r.URL.Path, "/v1/ops/delivery"):
			w.Write([]byte(`{"code":0,"data":{"items":[{"campaignId":1,"type":"USER_LOGIN","claimable":true,"status":"ENTRY","benefitAmount":1000}]}}`))
		case strings.Contains(r.URL.Path, "/v1/ops/claim"):
			w.Write([]byte(`{"code":0,"data":{"id":"b1","benefitAmount":1000}}`))
		case strings.Contains(r.URL.Path, "/v1/ops/confirm"):
			confirmCalled = true
			w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer snap.Close()
	setSnapBase(snap.URL)

	acc, _ := m.FindAccount(firstCodeArtsAccount(t, m))
	outcome, err := m.ClaimCodeArtsDaily(context.Background(), acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "claimed" || outcome.Credit != 1000 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	if !confirmCalled {
		t.Fatal("confirm step must run when claim returns an id")
	}
}

func TestClaimCodeArtsDailyAlreadyClaimed(t *testing.T) {
	m := newAugmentTestManager(t)
	snap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "statistics/plugin"):
			w.Write([]byte(`{"package":{"is_credit_package":true},"metrics":[]}`))
		case strings.Contains(r.URL.Path, "/v1/ops/delivery"):
			w.Write([]byte(`{"code":0,"data":{"items":[{"campaignId":1,"type":"USER_LOGIN","claimable":false,"status":"CLAIMED"}]}}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer snap.Close()
	setSnapBase(snap.URL)

	acc, _ := m.FindAccount(firstCodeArtsAccount(t, m))
	outcome, err := m.ClaimCodeArtsDaily(context.Background(), acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "already-claimed" {
		t.Fatalf("expected already-claimed, got %+v", outcome)
	}
}

func TestClaimCodeArtsDailyTokenAccountInactive(t *testing.T) {
	m := newAugmentTestManager(t)
	snap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"package":{"is_credit_package":false,"is_token_package":true},"metrics":[]}`))
	}))
	defer snap.Close()
	setSnapBase(snap.URL)

	acc, _ := m.FindAccount(firstCodeArtsAccount(t, m))
	outcome, err := m.ClaimCodeArtsDaily(context.Background(), acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "inactive" {
		t.Fatalf("token account must be inactive: %+v", outcome)
	}
}

func TestClaimCodeArtsDailyCode40001AlreadyClaimed(t *testing.T) {
	m := newAugmentTestManager(t)
	snap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "statistics/plugin"):
			w.Write([]byte(`{"package":{"is_credit_package":true},"metrics":[]}`))
		case strings.Contains(r.URL.Path, "/v1/ops/delivery"):
			w.Write([]byte(`{"code":0,"data":{"items":[{"campaignId":1,"type":"USER_LOGIN","claimable":true,"status":"ENTRY","benefitAmount":1000}]}}`))
		case strings.Contains(r.URL.Path, "/v1/ops/claim"):
			w.Write([]byte(`{"code":40001,"message":"尚未到达权益刷新时间，暂时无法领取","data":null}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer snap.Close()
	oldSnap := codeartsSnapBase
	setSnapBase(snap.URL)
	t.Cleanup(func() { codeartsSnapBase = oldSnap })

	acc, _ := m.FindAccount(firstCodeArtsAccount(t, m))
	outcome, err := m.ClaimCodeArtsDaily(context.Background(), acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "already-claimed" {
		t.Fatalf("business code 40001 must map to already-claimed, got %+v", outcome)
	}
}

func TestCodeArtsBalanceEndDateOnBasicPackageOnly(t *testing.T) {
	m := newAugmentTestManager(t)
	snap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{
			"end_date":"2026-10-27",
			"package":{"is_credit_package":true},
			"metrics":[
				{"name":"usageTotalPackageCredit","package_credit_remain":2500,"package_credit_amount":3000,"package_credit_used":500},
				{"name":"usageBasicPackageCredit","package_credit_remain":500,"package_credit_amount":1000,"package_credit_used":500},
				{"name":"usageBonusPackageCredit","package_credit_remain":2000,"package_credit_amount":2000,"package_credit_used":0}
			]
		}`))
	}))
	defer snap.Close()
	oldSnap := codeartsSnapBase
	setSnapBase(snap.URL)
	t.Cleanup(func() { codeartsSnapBase = oldSnap })

	bal, err := m.CodeArtsBalance(context.Background(), firstCodeArtsAccount(t, m))
	if err != nil {
		t.Fatal(err)
	}
	wantEnd, _ := time.Parse("2006-01-02", "2026-10-27")
	wantEndMs := wantEnd.UTC().UnixMilli()
	if bal.Total != 2500 || len(bal.Packages) != 2 {
		t.Fatalf("unexpected balance: %+v", bal)
	}
	for _, pkg := range bal.Packages {
		if pkg.Name == "usageBasicPackageCredit" {
			if pkg.DeductionEndTime != wantEndMs {
				t.Fatalf("basic package DeductionEndTime = %d, want %d", pkg.DeductionEndTime, wantEndMs)
			}
		} else {
			if pkg.DeductionEndTime != 0 {
				t.Fatalf("bonus package must NOT inherit end_date, got %d", pkg.DeductionEndTime)
			}
		}
	}
}

func TestClaimCodeArtsBenefit(t *testing.T) {
	m := newAugmentTestManager(t)
	var gotPath, gotLang, gotAuth string
	var callCount int
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		gotPath = r.URL.Path
		gotLang = r.Header.Get("X-Language")
		gotAuth = r.Header.Get("Authorization")
		if callCount == 1 {
			w.Write([]byte(`{"error_code":"0000","error_msg":"success"}`))
			return
		}
		w.Write([]byte(`{"error_code":"4001","error_msg":"already ended"}`))
	}))
	defer gw.Close()
	oldGW := codeartsOpengwBase
	setOpengwBase(gw.URL)
	t.Cleanup(func() { codeartsOpengwBase = oldGW })

	accID := firstCodeArtsAccount(t, m)
	if err := m.ClaimCodeArtsBenefit(context.Background(), accID); err != nil {
		t.Fatalf("expected benefit claim success, got %v", err)
	}
	if gotPath != codeartsBenefitClaimPath || gotLang != "zh-cn" || !strings.HasPrefix(gotAuth, "SDK-HMAC-SHA256") {
		t.Fatalf("unexpected benefit claim request: path=%q lang=%q auth=%q", gotPath, gotLang, gotAuth)
	}
	if err := m.ClaimCodeArtsBenefit(context.Background(), accID); err == nil {
		t.Fatal("non-0000 error_code must fail ClaimCodeArtsBenefit")
	}
}

// firstCodeArtsAccount digs the seeded account id out of the manager.
func firstCodeArtsAccount(t *testing.T, m *Manager) string {
	t.Helper()
	accounts := m.Accounts("codearts")
	if len(accounts) == 0 {
		t.Fatal("no seeded codearts account")
	}
	return accounts[0].ID
}

// --- P2.2: login URL shape ---

func TestBuildOAuthLoginURLShape(t *testing.T) {
	pkce, _ := GeneratePkcePair()
	urlStr := BuildOAuthLoginURL(12345, pkce, "ticket-1")
	for _, want := range []string{
		"port=12345",
		"code_challenge_method=SHA-256", // NOT S256 — portal requirement
		"client_id=codearts-agent",
		"plugin-name=snap_AIIDE",
		"plugin-version=5.2.0",
		"ticket_id=ticket-1",
	} {
		if !strings.Contains(urlStr, want) {
			t.Fatalf("login url missing %q: %s", want, urlStr)
		}
	}
	if strings.Contains(urlStr, "auth_callback_url") {
		t.Fatal("auth_callback_url must NOT appear (portal rejects it)")
	}
}

// TestCodeartsModelTableMatchesMeasuredCatalog: 2026-10-27 上游全表实测校准
// （ref master 3f0f48c / d1386ef）。判据是「真机能不能调通」，不是「在不在
// builtin 目录里」—— GLM-5.1 与 deepseek-v4-flash 不在目录里但实测 200。
func TestCodeartsModelTableMatchesMeasuredCatalog(t *testing.T) {
	ids := map[string]codeartsModelRow{}
	for _, m := range codeartsModels {
		ids[m.ID] = codeartsModelRow{note: m.Note, quota: m.QuotaType}
	}
	for _, want := range []string{
		"GLM-5.2", "GLM-5.1", "glm-5.3", "glm-5.2-sft-harmony",
		"openpangu-2.0-flash", "openpangu-2.0-pro",
		"deepseek-v4-flash", "deepseek-v4.1-flash", "deepseek-v4.1-flash-1017",
		"kimi-k3",
	} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("model %q missing from codearts table (upstream 2026-10-27 实测在册)", want)
		}
	}
	for _, gone := range []string{"GLM-5", "glm-5.3-flash", "deepseek-v4-pro"} {
		if _, ok := ids[gone]; ok {
			t.Fatalf("model %q must be removed (实测 404，ref master 2026-10-27)", gone)
		}
	}
	// -1017 与父 id 是两个独立注册的模型，窗口同为 1M（缺它只算半修）。
	if !strings.Contains(ids["deepseek-v4.1-flash-1017"].note, "1048576") {
		t.Fatalf("-1017 ctx note = %q, want 1048576", ids["deepseek-v4.1-flash-1017"].note)
	}
	// 目录总条数：10 条（与 ref DEFAULT_MODELS 一致）。
	if len(codeartsModels) != 10 {
		t.Fatalf("codearts models = %d, want 10", len(codeartsModels))
	}
}

type codeartsModelRow struct{ note, quota string }

// silence unused warnings for ecdsa import used indirectly
var _ = ecdsa.PrivateKey{}
