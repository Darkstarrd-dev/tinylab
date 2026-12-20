package jethub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// MiniMax 官方签到签名（ref c2a5422 / 9c266b8 / bece605）的回归。
//
// 金标准向量独立于 Go 实现计算（node crypto md5 按官方 bQe() 公式），
// 固定 nowMs / timezone_offset / os_name，不依赖运行机器 TZ（bece605 口径）。

const (
	testSigninNowMs     = int64(1734393600000)
	testSigninTzOffset  = 28800
	testSigninTimezone  = "Asia/Shanghai"
	testSigninUserID    = "TESTUSER123"
	testSigninOSName    = "win32"
	testSigninQueryWant = "device_platform=web&biz_id=3&app_id=3001&version_code=22201" +
		"&is_desktop=1&desktop_version=0.8.8&unix=1734393600000&timezone_offset=28800" +
		"&sys_language=zh&lang=zh&device_id=0&os_name=win32&browser_name=mcode" +
		"&user_id=TESTUSER123&client=mcode&timezone_id=Asia%2FShanghai"
)

func TestBuildMinimaxSignedSigninRequestGoldenPOST(t *testing.T) {
	cred := &MinimaxCredential{AccessToken: "mmoat_tok", UserID: testSigninUserID}
	signed, err := buildMinimaxSignedSigninRequestWithOS(minimaxProduct, cred,
		minimaxSigninClaimPath, http.MethodPost, "{}",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName)
	if err != nil {
		t.Fatal(err)
	}
	// query 逐字（顺序 + 转义）：官方 bQe() 参数序，timezone_id 在末尾。
	if got := signed.URL; !strings.Contains(got, "?"+testSigninQueryWant) {
		t.Fatalf("query mismatch:\n got %s\nwant …?%s", got, testSigninQueryWant)
	}
	if !strings.HasPrefix(signed.URL, minimaxProduct.APIHost+minimaxSigninClaimPath+"?") {
		t.Fatalf("url prefix: %s", signed.URL)
	}
	// 签名三头金标准（node 独立计算）。
	if got := signed.Headers["yy"]; got != "08147fe0513121d2fc1e0a8e555c94ef" {
		t.Fatalf("yy: %s", got)
	}
	if got := signed.Headers["x-timestamp"]; got != "1734393600" {
		t.Fatalf("x-timestamp: %s", got)
	}
	if got := signed.Headers["x-signature"]; got != "1dbcb9e8c8cd5f80e9194ed56e2f8cf2" {
		t.Fatalf("x-signature: %s", got)
	}
	// 官方头族。
	if got := signed.Headers["User-Agent"]; got != "MiniMaxCode" {
		t.Fatalf("UA: %s", got)
	}
	if got := signed.Headers["Authorization"]; got != "Bearer mmoat_tok" {
		t.Fatalf("Authorization: %s", got)
	}
	if got := signed.Headers["Accept"]; got != "application/json" {
		t.Fatalf("Accept: %s", got)
	}
	// ⚠️ POST 与 GET 都带 Content-Type（bece605 守卫）。
	if got := signed.Headers["Content-Type"]; got != "application/json" {
		t.Fatalf("Content-Type: %s", got)
	}
}

func TestBuildMinimaxSignedSigninRequestGoldenGET(t *testing.T) {
	cred := &MinimaxCredential{AccessToken: "mmoat_tok", UserID: testSigninUserID}
	signed, err := buildMinimaxSignedSigninRequestWithOS(minimaxProduct, cred,
		minimaxSigninStatusPath, http.MethodGet, "",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName)
	if err != nil {
		t.Fatal(err)
	}
	// GET：x-signature 的 rawBody 为空串；yy 仍用 "{}"（官方形态）。
	if got := signed.Headers["x-signature"]; got != "666fc6bd7f9860548ad8d307fb5d601b" {
		t.Fatalf("x-signature GET: %s", got)
	}
	if got := signed.Headers["yy"]; got != "36a3734d1793750af81bcb5d3ff1c117" {
		t.Fatalf("yy GET: %s", got)
	}
	if got := signed.Headers["Content-Type"]; got != "application/json" {
		t.Fatalf("GET must still carry Content-Type: %s", got)
	}
}

func TestBuildMinimaxSignedSigninRequestRealUserIDPrecedence(t *testing.T) {
	// real_user_id 优先（官方 bQe() 取 realUserID）；user_id 仅存量回退。
	cred := &MinimaxCredential{AccessToken: "t", UserID: "fallbackID", RealUserID: "realID"}
	signed, err := buildMinimaxSignedSigninRequestWithOS(minimaxProduct, cred,
		minimaxSigninClaimPath, http.MethodPost, "{}",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(signed.URL, "&user_id=realID&") {
		t.Fatalf("real_user_id must win: %s", signed.URL)
	}
	if strings.Contains(signed.URL, "fallbackID") {
		t.Fatalf("fallback id leaked into query: %s", signed.URL)
	}
	// 仅 user_id（存量凭据）→ 回退它，服务端接受（上游真机证明）。
	cred2 := &MinimaxCredential{AccessToken: "t", UserID: testSigninUserID}
	signed2, err := buildMinimaxSignedSigninRequestWithOS(minimaxProduct, cred2,
		minimaxSigninClaimPath, http.MethodPost, "{}",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(signed2.URL, "&user_id="+testSigninUserID+"&") {
		t.Fatalf("legacy user_id fallback: %s", signed2.URL)
	}
}

func TestBuildMinimaxSignedSigninRequestFailClosed(t *testing.T) {
	// ⚠️ 两者均缺 ⇒ 拒绝构造（绝不退回裸 Bearer——上游「假成功」形态）。
	// 反向验证：把 fail-closed 去掉（回退空串继续构造）本用例必须变红。
	cred := &MinimaxCredential{AccessToken: "mmoat_tok"}
	_, err := buildMinimaxSignedSigninRequestWithOS(minimaxProduct, cred,
		minimaxSigninClaimPath, http.MethodPost, "{}",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName)
	if err == nil {
		t.Fatal("⚠️ missing user_id / real_user_id must fail closed, never fall back to bare Bearer")
	}
	if !strings.Contains(err.Error(), "user_id") || !strings.Contains(err.Error(), "重新登录") {
		t.Fatalf("error must be actionable: %v", err)
	}
	// 空白串不算有值。
	cred2 := &MinimaxCredential{AccessToken: "t", UserID: "   ", RealUserID: " "}
	if _, err := buildMinimaxSignedSigninRequestWithOS(minimaxProduct, cred2,
		minimaxSigninClaimPath, http.MethodPost, "{}",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName); err == nil {
		t.Fatal("whitespace-only user ids must fail closed")
	}
}

func TestBuildMinimaxSignedSigninRequestIntlLang(t *testing.T) {
	// 国际站（region=en）→ sys_language/lang = en。
	cred := &MinimaxCredential{AccessToken: "t", RealUserID: "r1"}
	signed, err := buildMinimaxSignedSigninRequestWithOS(minimaxIntlProduct, cred,
		minimaxSigninStatusPath, http.MethodGet, "",
		testSigninNowMs, testSigninTimezone, testSigninTzOffset, testSigninOSName)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(signed.URL, "&sys_language=en&lang=en&") {
		t.Fatalf("intl lang: %s", signed.URL)
	}
	if !strings.HasPrefix(signed.URL, minimaxIntlProduct.APIHost) {
		t.Fatalf("intl host: %s", signed.URL)
	}
}

func TestMinimaxTimezoneOffsetSec(t *testing.T) {
	// 公式：Zone 偏移的东偏秒数（JS -getTimezoneOffset()*60 同款）。
	fixed := time.UnixMilli(testSigninNowMs).In(time.FixedZone("UTC+8", 28800))
	_, offset := fixed.Zone()
	if offset != 28800 {
		t.Fatalf("fixture: %d", offset)
	}
	if got := minimaxTimezoneOffsetSec(testSigninNowMs); got != minimaxTimezoneOffsetSec(testSigninNowMs) {
		t.Fatal("deterministic within a process")
	}
	// 直接验证 helper 与 time 的偏移一致（不依赖机器 TZ 的断言）。
	want := func(ms int64) int { _, off := time.UnixMilli(ms).Zone(); return off }
	if got, w := minimaxTimezoneOffsetSec(testSigninNowMs), want(testSigninNowMs); got != w {
		t.Fatalf("offset %d != %d", got, w)
	}
}

func TestMinimaxSigninErrMsg(t *testing.T) {
	// 1406010471：上游账号资格限制 → 可行动文案（仍按失败）。
	msg := minimaxSigninErrMsg(minimaxCheckinUnavailableCode, "")
	if !strings.Contains(msg, "未对该账号开放每日签到积分") || !strings.Contains(msg, "1406010471") {
		t.Fatalf("unavailable code message: %s", msg)
	}
	if !strings.Contains(msg, "Daily check-in Credits are currently unavailable") {
		t.Fatalf("must carry upstream english fallback: %s", msg)
	}
	// 其它业务码：保持原格式。
	if got := minimaxSigninErrMsg(1200019, "boom"); got != "boom（1200019）" {
		t.Fatalf("generic code message: %s", got)
	}
}

func TestParseMinimaxUserIdentity(t *testing.T) {
	// 正常形态：data.userInfo。
	id := parseMinimaxUserIdentity(map[string]any{
		"statusInfo": map[string]any{"code": float64(0)},
		"data": map[string]any{"userInfo": map[string]any{
			"name": "MiniMax000001", "userID": "ZDxY6oEjmoaX", "realUserID": "560979762519912454",
		}},
	})
	if id == nil || id.Name != "MiniMax000001" || id.UserID != "ZDxY6oEjmoaX" || id.RealUserID != "560979762519912454" {
		t.Fatalf("normal parse: %+v", id)
	}
	// 顶层 userInfo 也接受（形状容忍）。
	id = parseMinimaxUserIdentity(map[string]any{
		"userInfo": map[string]any{"name": "8fsmz", "userID": "u2"},
	})
	if id == nil || id.Name != "8fsmz" || id.RealUserID != "" {
		t.Fatalf("flat parse: %+v", id)
	}
	// 国内站缺 biz_id：statusInfo.code=1200019 ⇒ 判失败。
	if parseMinimaxUserIdentity(map[string]any{
		"statusInfo": map[string]any{"code": float64(1200019)},
	}) != nil {
		t.Fatal("nonzero statusInfo.code must fail")
	}
	// 字符串 code "0" 合法；"123" 非法。
	if parseMinimaxUserIdentity(map[string]any{
		"statusInfo": map[string]any{"code": "0"},
		"userInfo":   map[string]any{"name": "x"},
	}) == nil {
		t.Fatal(`string code "0" must pass`)
	}
	if parseMinimaxUserIdentity(map[string]any{
		"statusInfo": map[string]any{"code": "123"},
		"userInfo":   map[string]any{"name": "x"},
	}) != nil {
		t.Fatal(`string code "123" must fail`)
	}
	// ⚠️ 国际站缺 biz_id：code=0 但 name 为空 ⇒ 只有 name 判据能拦住。
	if parseMinimaxUserIdentity(map[string]any{
		"statusInfo": map[string]any{"code": float64(0)},
		"userInfo":   map[string]any{"name": "", "userID": "OTHER", "realUserID": "0"},
	}) != nil {
		t.Fatal("empty name must fail (intl missing-biz_id fake success)")
	}
	// base_resp / baseResp 信封同样认。
	if parseMinimaxUserIdentity(map[string]any{
		"base_resp": map[string]any{"status_code": float64(7)},
		"userInfo":  map[string]any{"name": "x"},
	}) != nil {
		t.Fatal("base_resp nonzero must fail")
	}
	// nil / 无 userInfo ⇒ nil（不抛错）。
	if parseMinimaxUserIdentity(nil) != nil || parseMinimaxUserIdentity(map[string]any{}) != nil {
		t.Fatal("nil shapes must return nil")
	}
}

// --- 端到端：签到请求确实带官方签名头（mock server 收头断言） ---

func TestClaimMinimaxDailySendsOfficialSignature(t *testing.T) {
	m := newSeedMinimaxManager(t)
	id := firstMinimaxAccount(t, m)
	var sawUA, sawYY, sawTS, sawSig, sawCT bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawUA = r.Header.Get("User-Agent") == "MiniMaxCode"
		sawYY = r.Header.Get("yy") != ""
		sawTS = r.Header.Get("x-timestamp") != ""
		sawSig = r.Header.Get("x-signature") != ""
		sawCT = r.Header.Get("Content-Type") == "application/json"
		w.Write([]byte(`{"claim_result":1,"points":800,"base_resp":{"status_code":0}}`))
	}))
	defer srv.Close()
	restoreMinimaxAPIHost(t, srv.URL)
	outcome, err := m.ClaimMinimaxDaily(context.Background(), id, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "claimed" {
		t.Fatalf("outcome: %+v", outcome)
	}
	if !sawUA || !sawYY || !sawTS || !sawSig || !sawCT {
		t.Fatalf("⚠️ signed headers missing: UA=%v yy=%v ts=%v sig=%v ct=%v", sawUA, sawYY, sawTS, sawSig, sawCT)
	}
}

func TestClaimMinimaxDailyFailClosedWithoutUserID(t *testing.T) {
	// 存量凭据两者均缺 ⇒ fail-closed，绝不发裸 Bearer 请求。
	m := newSeedMinimaxManager(t)
	accounts := m.Accounts("minimax")
	if len(accounts) == 0 {
		t.Fatal("no seeded account")
	}
	acc := accounts[0]
	raw, ok := m.Credential(acc.Provider, acc.CredentialRef)
	if !ok {
		t.Fatal("credential missing")
	}
	var cred MinimaxCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		t.Fatal(err)
	}
	cred.UserID = ""
	cred.RealUserID = ""
	data, _ := json.Marshal(&cred)
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, data, MinimaxExpiresAtMs(&cred), true); err != nil {
		t.Fatal(err)
	}
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Write([]byte(`{"claim_result":1,"base_resp":{"status_code":0}}`))
	}))
	defer srv.Close()
	restoreMinimaxAPIHost(t, srv.URL)
	outcome, err := m.ClaimMinimaxDaily(context.Background(), acc.ID, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("⚠️ must NOT hit the network with a bare Bearer claim")
	}
	if outcome.Kind != "failed" || !strings.Contains(outcome.Message, "user_id") {
		t.Fatalf("fail-closed outcome: %+v", outcome)
	}
}

func TestMinimaxSigninUnavailableCodeMessage(t *testing.T) {
	m := newSeedMinimaxManager(t)
	id := firstMinimaxAccount(t, m)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"base_resp":{"status_code":1406010471,"status_msg":""}}`))
	}))
	defer srv.Close()
	restoreMinimaxAPIHost(t, srv.URL)
	outcome, err := m.ClaimMinimaxDaily(context.Background(), id, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "failed" {
		t.Fatalf("must report failure: %+v", outcome)
	}
	if !strings.Contains(outcome.Message, "未对该账号开放每日签到积分") {
		t.Fatalf("readable message: %s", outcome.Message)
	}
}

func TestCompleteMinimaxLoginBackfillsIdentity(t *testing.T) {
	// 登录落盘前查 user/info 回填 nickname / user_id / real_user_id
	// （real_user_id 是签到签名的必需输入；ref 9c266b8）。
	m := newSeedMinimaxManager(t)
	accounts := m.Accounts("minimax")
	acc := accounts[0]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, minimaxUserInfoPath) {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if !strings.Contains(r.URL.RawQuery, "device_platform=web") || !strings.Contains(r.URL.RawQuery, "biz_id=3") {
			t.Errorf("⚠️ both query params required: %s", r.URL.RawQuery)
		}
		w.Write([]byte(`{"statusInfo":{"code":0},"data":{"userInfo":{"name":"NickA","userID":"uid-1","realUserID":"real-1"}}}`))
	}))
	defer srv.Close()
	restoreMinimaxAPIHost(t, srv.URL)
	cred := &MinimaxCredential{AccessToken: "mmoat_tok", RefreshToken: "rt", ExpiresAt: "4000000000000"}
	if err := m.CompleteMinimaxLogin(acc.ID, cred); err != nil {
		t.Fatal(err)
	}
	if cred.Nickname != "NickA" || cred.UserID != "uid-1" || cred.RealUserID != "real-1" {
		t.Fatalf("identity not backfilled: %+v", cred)
	}
	// 落盘的凭据同样带身份。
	raw, _ := m.Credential(acc.Provider, acc.CredentialRef)
	var stored MinimaxCredential
	_ = json.Unmarshal(raw, &stored)
	if stored.RealUserID != "real-1" {
		t.Fatalf("stored credential missing real_user_id: %s", raw)
	}
}

func TestRefreshMinimaxAccountBackfillsRealUserID(t *testing.T) {
	// 存量凭据缺 real_user_id ⇒ 续期时自愈补写（签到签名必需）。
	m := newSeedMinimaxManager(t)
	accounts := m.Accounts("minimax")
	acc := accounts[0]
	// 清掉 user_id / real_user_id，保留 refresh_token。
	raw, _ := m.Credential(acc.Provider, acc.CredentialRef)
	var cred MinimaxCredential
	_ = json.Unmarshal(raw, &cred)
	cred.UserID = ""
	cred.RealUserID = ""
	data, _ := json.Marshal(&cred)
	if err := m.SetCredential(acc.Provider, acc.CredentialRef, data, MinimaxExpiresAtMs(&cred), true); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/oauth2/token"):
			w.Write([]byte(`{"access_token":"mmoat_new","refresh_token":"rt_new","token_type":"Bearer","expires_in":3600,"scope":"agent.default"}`))
		case strings.Contains(r.URL.Path, minimaxUserInfoPath):
			w.Write([]byte(`{"statusInfo":{"code":0},"data":{"userInfo":{"name":"NickB","userID":"uid-2","realUserID":"real-2"}}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	restoreMinimaxAPIHost(t, srv.URL)
	// 续期打 AccountHost：一并指到 mock（否则真打 account.minimax.cn）。
	oldAccountHost := minimaxProduct.AccountHost
	minimaxProduct.AccountHost = srv.URL
	t.Cleanup(func() { minimaxProduct.AccountHost = oldAccountHost })
	if err := m.RefreshMinimaxAccount(context.Background(), acc.ID); err != nil {
		t.Fatal(err)
	}
	raw2, _ := m.Credential(acc.Provider, acc.CredentialRef)
	var stored MinimaxCredential
	_ = json.Unmarshal(raw2, &stored)
	if stored.RealUserID != "real-2" || stored.UserID != "uid-2" || stored.Nickname != "NickB" {
		t.Fatalf("⚠️ refresh must self-heal identity: %s", raw2)
	}
}
