package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// LobsterAI 账号保护（ref 1710a0c / c86d0dd / a47852c / dd7878f）的回归。

func TestLobsteraiRestrictionReasonCodes(t *testing.T) {
	yes := []string{
		`{"code":40302,"msg":"账号暂时无法使用相关服务"}`,
		`{"code":"40302"}`,
		`{"error":{"code":40302,"message":"x"}}`,
		`{"code":0,"data":{"code":40302,"message":"x"}}`,
		`{"data":{"accountAccess":{"state":"TEMP_RESTRICTED"}}}`,
		`{"data":{"accountAccess":{"state":"BANNED"}}}`,
		`{"data":{"accountAccess":{"state":"PERM_RESTRICTED"}}}`,
		`{"message":"账号存在异常行为，已被限制使用"}`,
		`{"message":"因近期异常行为，账号已被限制使用"}`,
		`{"error":{"message":"账号已被永久停用"}}`,
		`{"msg":"账号暂时无法使用相关服务"}`,
	}
	for _, body := range yes {
		if reason := lobsteraiRestrictionReasonFromText(body); reason == "" {
			t.Fatalf("must detect restriction: %s", body)
		}
	}
	no := []string{
		`{"code":0,"data":{"creditItems":[]}}`,          // 正常信封
		`{"code":40303,"message":"forbidden"}`,          // 普通 403（dd7878f：403 恢复旧路径）
		`{"error":{"message":"invalid temperature"}}`,  // 普通请求错
		`{"message":"该模型需要有效订阅"}`,                 // 订阅不足 ≠ 账号受限
		`{"message":"额度已用完"}`,                          // 额度 ≠ 受限
		`not json at all`,
		``,
	}
	for _, body := range no {
		if reason := lobsteraiRestrictionReasonFromText(body); reason != "" {
			t.Fatalf("must NOT detect restriction: %s → %q", body, reason)
		}
	}
}

func TestLobsteraiRestrictionReasonUntil(t *testing.T) {
	// restrictedUntil 带时区 ⇒ 文案带恢复时刻（UTC 形态）。
	future := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	body := fmt.Sprintf(`{"code":40302,"data":{"accountAccess":{"state":"TEMP_RESTRICTED","restrictedUntil":%q}}}`, future)
	reason := lobsteraiRestrictionReasonFromText(body)
	if !strings.Contains(reason, "预计") || !strings.Contains(reason, "UTC 恢复") {
		t.Fatalf("timezone-aware restrictedUntil must render: %s", reason)
	}
	// 无时区的 restrictedUntil ⇒ 不按本机时区猜测，文案不带时刻。
	body2 := `{"code":40302,"data":{"accountAccess":{"restrictedUntil":"2026-12-21 08:00:00"}}}`
	if r := lobsteraiRestrictionReasonFromText(body2); strings.Contains(r, "预计") {
		t.Fatalf("naive timestamp must NOT be guessed into a local zone: %s", r)
	}
	// 文案里的 (UTC+08:00) 形态也认。
	body3 := `{"message":"账号暂时无法使用相关服务，预计于 2099-01-02 03:04:05 (UTC+08:00) 恢复"}`
	if r := lobsteraiRestrictionReasonFromText(body3); !strings.Contains(r, "预计 2099-01-01 19:04:05 UTC 恢复") {
		t.Fatalf("text-embedded until must convert to UTC: %s", r)
	}
	// ⚠️ Reason 不含服务端原文（只讲状态，不回显报文）。
	if strings.Contains(reason, "40302") {
		t.Fatalf("reason must not echo server raw text: %s", reason)
	}
}

func TestLobsteraiSafeMessageRedaction(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.abcDEF123"
	cases := []struct{ name, in, notContain string }{
		{"JWT", "auth failed for " + jwt, jwt},
		{"Bearer", "header Authorization: Bearer abcdefghijklmnopQRST", "abcdefghijklmnopQRST"},
		{"cookie kv", "set-cookie: session=supersecretvalue123; path=/", "supersecretvalue123"},
		{"kv token", "leaked access_token=mmoat_secretVALUE123 here", "mmoat_secretVALUE123"},
		{"email", "user foo.bar@example.com denied", "foo.bar@example.com"},
		{"phone", "账号 13812345678 异常", "13812345678"},
		{"long token", "device abcdef0123456789abcdef0123456789 rejected", "abcdef0123456789abcdef0123456789"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := lobsteraiSafeMessage(tc.in, "fallback", 160)
			if strings.Contains(got, tc.notContain) {
				t.Fatalf("sensitive text leaked: %q", got)
			}
			if !strings.Contains(got, "REDACTED") && tc.name != "phone" {
				// phone 的替换标记是 REDACTED_PHONE；其余形态也应打码。
				t.Fatalf("expected a redaction marker: %q", got)
			}
		})
	}
	// JSON 信封只取 code/message/msg 拼装，不透传整包。
	got := lobsteraiSafeMessage(`{"code":500,"message":"boom","data":{"secret":"should-not-appear"}}`, "fb", 160)
	if !strings.Contains(got, "code=500") || !strings.Contains(got, "boom") {
		t.Fatalf("envelope extraction: %q", got)
	}
	if strings.Contains(got, "should-not-appear") {
		t.Fatalf("data payload must not pass through: %q", got)
	}
	// HTML ⇒ fallback；空 ⇒ fallback；超长 ⇒ 截断。
	if lobsteraiSafeMessage("<!doctype html><html>gateway</html>", "fb", 160) != "fb" {
		t.Fatal("HTML must fall back")
	}
	if lobsteraiSafeMessage("   ", "fb", 160) != "fb" {
		t.Fatal("empty must fall back")
	}
	// 截断用短词重复（32+ 字符长令牌会先被脱敏成 [REDACTED]，测不到截断）。
	long := lobsteraiSafeMessage(strings.Repeat("word ", 100), "fb", 160)
	if len([]rune(long)) != 161 { // 160 + 省略号
		t.Fatalf("truncate: %d runes", len([]rune(long)))
	}
	// 控制字符压平。
	if got := lobsteraiSafeMessage("line1\nline2\x00tail", "fb", 160); strings.ContainsAny(got, "\n\x00") {
		t.Fatalf("control chars must be flattened: %q", got)
	}
}

func TestMarkLobsteraiPolicyBlockedNeverTouchesEnabled(t *testing.T) {
	m := newSeedLobsteraiManager(t)
	id := firstLobsteraiAccount(t, m)
	m.markLobsteraiPolicyBlocked(id, "LobsterAI 账号受限。已暂停访问。")
	acc, ok := m.FindAccount(id)
	if !ok {
		t.Fatal("account gone")
	}
	if acc.PolicyBlockedAtMs == 0 || acc.PolicyBlockedMessage == "" {
		t.Fatalf("mark not recorded: %+v", acc)
	}
	// ⚠️ 绝不改写 enabled（手动停用是用户意图，上游受限是服务端事实）。
	if !acc.Enabled {
		t.Fatal("⚠️ policy blocking must NEVER rewrite enabled")
	}
	// 重复标记：时间戳不重置。
	first := acc.PolicyBlockedAtMs
	time.Sleep(2 * time.Millisecond)
	m.markLobsteraiPolicyBlocked(id, "第二次")
	acc2, _ := m.FindAccount(id)
	if acc2.PolicyBlockedAtMs != first {
		t.Fatalf("re-mark must not reset the timestamp: %d → %d", first, acc2.PolicyBlockedAtMs)
	}
	if acc2.PolicyBlockedMessage != "第二次" {
		t.Fatalf("re-mark should refresh the message: %s", acc2.PolicyBlockedMessage)
	}
}

func TestLobsteraiBlockedAccountGates(t *testing.T) {
	m := newSeedLobsteraiManager(t)
	id := firstLobsteraiAccount(t, m)
	reason := "LobsterAI 账号受限。已暂停访问。"
	m.markLobsteraiPolicyBlocked(id, reason)

	// 余额：拒绝。
	if _, err := m.LobsteraiBalance(context.Background(), id); err == nil || !strings.Contains(err.Error(), "受限") {
		t.Fatalf("balance must refuse blocked account: %v", err)
	}
	// 签到：拒绝（failed outcome）。
	out, err := m.ClaimLobsteraiDaily(context.Background(), id)
	if err != nil || out.Kind != "failed" || !strings.Contains(out.Message, "受限") {
		t.Fatalf("claim must refuse blocked account: %+v %v", out, err)
	}
	// 续期：拒绝（不发 HTTP）。
	if err := m.RefreshLobsteraiAccount(context.Background(), id); err == nil || !strings.Contains(err.Error(), "受限") {
		t.Fatalf("refresh must refuse blocked account: %v", err)
	}
	// 推理出站（augment）：拒绝。
	if _, err := m.lobsteraiAugment(nil, []byte(`{}`), "lobsterai", id, "kimi-k3"); err == nil || !strings.Contains(err.Error(), "受限") {
		t.Fatalf("augment must refuse blocked account: %v", err)
	}
	// ⚠️ 手动停用（enabled=false）的账号**不受**本门控影响（dd7878f：
	// 手动停用不再被拒——它只影响自动选号）。
	_ = m.UpdateAccount(id, func(a *Account) { a.Enabled = false; a.PolicyBlockedAtMs = 0; a.PolicyBlockedMessage = "" })
	srvCalled := false
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		srvCalled = true
		w.Write([]byte(`{"code":0,"data":{"totalCreditsRemaining":100,"creditItems":[]}}`))
	})
	restoreLobsteraiEndpoint(t, srv.URL)
	if _, err := m.LobsteraiBalance(context.Background(), id); err != nil {
		t.Fatalf("manually-disabled account must still query balance: %v", err)
	}
	if !srvCalled {
		t.Fatal("manually-disabled account balance must reach upstream")
	}
}

func TestLobsteraiRefreshMarksRestrictedAccount(t *testing.T) {
	m := newSeedLobsteraiManager(t)
	id := firstLobsteraiAccount(t, m)
	// 给凭据补身份字段（防跨账号覆盖对账用）。
	ref := m.Accounts("lobsterai")[0].CredentialRef
	cred := &LobsteraiCredential{AccessToken: "tok", RefreshToken: "rt", UID: "uid-1", UserID: "user-1", UUID: "uuid-1"}
	data, _ := json.Marshal(cred)
	if err := m.SetCredential("lobsterai", ref, data, 1, true); err != nil {
		t.Fatal(err)
	}

	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":40302,"msg":"账号暂时无法使用相关服务"}`))
	})
	restoreLobsteraiEndpoint(t, srv.URL)
	err := m.RefreshLobsteraiAccount(context.Background(), id)
	if err == nil || !strings.Contains(err.Error(), "受限") {
		t.Fatalf("restricted refresh must surface the safe reason: %v", err)
	}
	acc, _ := m.FindAccount(id)
	if acc.PolicyBlockedAtMs == 0 {
		t.Fatal("⚠️ restriction in refresh response must mark policyBlockedAtMs")
	}
	if !acc.Enabled {
		t.Fatal("marking must not rewrite enabled")
	}
}

func TestLobsteraiRefreshCoalescesConcurrentCalls(t *testing.T) {
	m := newSeedLobsteraiManager(t)
	id := firstLobsteraiAccount(t, m)
	var calls atomic.Int64
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(80 * time.Millisecond) // 拉长在途窗口，确保并发请求撞进合并门
		w.Write([]byte(`{"code":0,"data":{"accessToken":"tok2","refreshToken":"rt2","expiresIn":3600}}`))
	})
	restoreLobsteraiEndpoint(t, srv.URL)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range 4 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = m.RefreshLobsteraiAccount(context.Background(), id)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent refresh %d: %v", i, err)
		}
	}
	// ⚠️ 合并按账号：4 个并发续期只发 1 次 HTTP（ref a47852c runRefresh）。
	if got := calls.Load(); got != 1 {
		t.Fatalf("⚠️ concurrent refreshes must coalesce into ONE upstream call, got %d", got)
	}
}

func TestLobsteraiRefreshDiscardsOnIdentityChange(t *testing.T) {
	m := newSeedLobsteraiManager(t)
	id := firstLobsteraiAccount(t, m)
	ref := m.Accounts("lobsterai")[0].CredentialRef
	cred := &LobsteraiCredential{AccessToken: "tok", RefreshToken: "rt", UID: "uid-A", UserID: "user-A", UUID: "uuid-A"}
	data, _ := json.Marshal(cred)
	if err := m.SetCredential("lobsterai", ref, data, 1, true); err != nil {
		t.Fatal(err)
	}
	// 续期在途期间账号被「重新登录」成另一个身份 ⇒ 写盘前对账必须丢弃旧结果。
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		// 模拟续期期间凭据被换绑（身份字段全变）。
		other := &LobsteraiCredential{AccessToken: "tokX", RefreshToken: "rtX", UID: "uid-B", UserID: "user-B", UUID: "uuid-B"}
		od, _ := json.Marshal(other)
		_ = m.SetCredential("lobsterai", ref, od, 1, true)
		w.Write([]byte(`{"code":0,"data":{"accessToken":"tok2","refreshToken":"rt2","expiresIn":3600}}`))
	})
	restoreLobsteraiEndpoint(t, srv.URL)
	err := m.RefreshLobsteraiAccount(context.Background(), id)
	if err == nil || !strings.Contains(err.Error(), "登录状态已变更") {
		t.Fatalf("identity change must discard the refresh result: %v", err)
	}
	// 落盘凭据保持换绑后的身份（A 的令牌绝不写进 B）。
	raw2, _ := m.Credential("lobsterai", ref)
	var stored LobsteraiCredential
	_ = json.Unmarshal(raw2, &stored)
	if stored.UID != "uid-B" || stored.AccessToken != "tokX" {
		t.Fatalf("⚠️ cross-account overwrite leaked: %s", raw2)
	}
}

func TestLobsteraiCatalog40302MarksAccount(t *testing.T) {
	m := newSeedLobsteraiManager(t)
	id := firstLobsteraiAccount(t, m)
	// 目录 403 + 40302 ⇒ 标该账号并返回安全文案（ref 1710a0c）。
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"code":40302,"data":{"accountAccess":{"state":"TEMP_RESTRICTED"}}}`))
	})
	restoreLobsteraiEndpoint(t, srv.URL)
	_, err := m.lobsteraiFetchRemoteModels(context.Background(), id, &LobsteraiCredential{AccessToken: "tok"})
	if err == nil || !strings.Contains(err.Error(), "受限") {
		t.Fatalf("catalog 40302 must surface restriction: %v", err)
	}
	acc, _ := m.FindAccount(id)
	if acc.PolicyBlockedAtMs == 0 {
		t.Fatal("catalog 40302 must mark policyBlockedAtMs")
	}
	// 普通 403（非 40302）⇒ 旧路径（状态码报错，不标记）。
	m2 := newSeedLobsteraiManager(t)
	id2 := firstLobsteraiAccount(t, m2)
	srv2 := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"code":40303,"message":"forbidden"}`))
	})
	restoreLobsteraiEndpoint(t, srv2.URL)
	if _, err := m2.lobsteraiFetchRemoteModels(context.Background(), id2, &LobsteraiCredential{AccessToken: "tok"}); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("plain 403 must keep the old path: %v", err)
	}
	acc2, _ := m2.FindAccount(id2)
	if acc2.PolicyBlockedAtMs != 0 {
		t.Fatal("plain 403 must NOT mark the account")
	}
}

func TestLobsteraiSyncKeysSkipsPolicyBlocked(t *testing.T) {
	m := newTestManager(t).m
	reg := newFakeRegistry()
	b := NewBridge(m, reg)
	RegisterDefaultProducts(b)
	id, ref := NewAccountID("lobsterai")
	if err := m.AddAccount(Account{ID: id, Provider: "lobsterai", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	cred := &LobsteraiCredential{AccessToken: "tok", RefreshToken: "rt"}
	data, _ := json.Marshal(cred)
	if err := m.SetCredential("lobsterai", ref, data, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPrefix("lobsterai", "lb"); err != nil {
		t.Fatal(err)
	}
	activateProvider(b, "lobsterai")
	if err := b.SyncKeys("lobsterai"); err != nil {
		t.Fatal(err)
	}
	p, ok := reg.GetProvider("jethub-lobsterai")
	if !ok {
		t.Fatal("bridged provider missing")
	}
	found := false
	for _, k := range p.Keys {
		if k.ID == id {
			found = true
		}
	}
	if !found {
		t.Fatal("baseline: account must be in the pool before blocking")
	}
	// 标记受限 ⇒ SyncKeys 后该账号不在选号池。
	m.markLobsteraiPolicyBlocked(id, "受限")
	if err := b.SyncKeys("lobsterai"); err != nil {
		t.Fatal(err)
	}
	p, ok = reg.GetProvider("jethub-lobsterai")
	if !ok {
		// 唯一账号被移出 ⇒ 桥接 Provider 整体移除（removeBridgedProvider），
		// 同样是「不在选号池」的合法形态。
		return
	}
	for _, k := range p.Keys {
		if k.ID == id {
			t.Fatal("⚠️ policy-blocked account must not stay in the rotation pool")
		}
	}
}
