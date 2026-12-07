package jethub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func restoreQoderCNOpenAPIBase(t *testing.T, mockURL string) {
	t.Helper()
	old := qoderProducts["qodercn"].OpenAPIBase
	qoderProducts["qodercn"].OpenAPIBase = mockURL
	t.Cleanup(func() { qoderProducts["qodercn"].OpenAPIBase = old })
}

func restoreQoderEncryptedBase(t *testing.T, provider, mockURL string) {
	t.Helper()
	old := qoderProducts[provider].EncryptedInferBase
	qoderProducts[provider].EncryptedInferBase = mockURL
	t.Cleanup(func() { qoderProducts[provider].EncryptedInferBase = old })
}

func TestFetchQoderUserNicknameForUsesProviderBase(t *testing.T) {
	var intlHits, cnHits int
	intlSrv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		intlHits++
		_, _ = w.Write([]byte(`{"name":"IntlUser"}`))
	})
	cnSrv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		cnHits++
		_, _ = w.Write([]byte(`{"name":"CNUser"}`))
	})
	restoreQoderOpenAPIBase(t, intlSrv.URL)
	restoreQoderCNOpenAPIBase(t, cnSrv.URL)

	m := newTestManager(t).m
	cred := &QoderCredential{SecurityOauthToken: "tok", AccessToken: "tok"}

	if got := m.FetchQoderUserNicknameFor(context.Background(), "qodercn", cred); got != "CNUser" {
		t.Fatalf("qodercn nickname = %q, want CNUser", got)
	}
	if cnHits != 1 || intlHits != 0 {
		t.Fatalf("qodercn must only hit CN OpenAPIBase: cn=%d intl=%d", cnHits, intlHits)
	}
	if got := m.FetchQoderUserNickname(context.Background(), cred); got != "IntlUser" {
		t.Fatalf("legacy FetchQoderUserNickname = %q, want IntlUser", got)
	}
}

func TestQoderCosyVersion1179AndAlignHeaders(t *testing.T) {
	if qoderCosyVersion != "1.1.79" {
		t.Fatalf("qoderCosyVersion = %q, want 1.1.79", qoderCosyVersion)
	}
	t.Setenv("DSH_QODER_ALIGN_HEADERS", "")
	t.Setenv("DSH_QODER_ALIGN_HOSTNAME", "")
	t.Setenv("DSH_QODER_MACHINE_OS", "")

	req, _ := http.NewRequest(http.MethodPost, "https://api2.qoder.sh/test", nil)
	qoderAlignHeaders(req)
	osVal := req.Header.Get("Cosy-MachineOS")
	if !qoderMachineOSPattern.MatchString(osVal) {
		t.Fatalf("Cosy-MachineOS = %q does not match {arch}_{platform}", osVal)
	}
	if req.Header.Get("Cosy-MachineHostname") != "" {
		t.Fatalf("Cosy-MachineHostname must default off, got %q", req.Header.Get("Cosy-MachineHostname"))
	}

	// 已存在的头不得被覆盖。
	req2, _ := http.NewRequest(http.MethodPost, "https://api2.qoder.sh/test", nil)
	req2.Header.Set("Cosy-MachineOS", "custom_os")
	qoderAlignHeaders(req2)
	if req2.Header.Get("Cosy-MachineOS") != "custom_os" {
		t.Fatalf("existing header overwritten: %q", req2.Header.Get("Cosy-MachineOS"))
	}

	// 显式开启 hostname + 非法 MACHINE_OS 回落。
	t.Setenv("DSH_QODER_ALIGN_HOSTNAME", "1")
	t.Setenv("DSH_QODER_MACHINE_OS", "bad\nvalue")
	req3, _ := http.NewRequest(http.MethodPost, "https://api2.qoder.sh/test", nil)
	qoderAlignHeaders(req3)
	if !qoderMachineOSPattern.MatchString(req3.Header.Get("Cosy-MachineOS")) {
		t.Fatalf("invalid override must fail-safe to host OS, got %q", req3.Header.Get("Cosy-MachineOS"))
	}
	if req3.Header.Get("Cosy-MachineHostname") == "" {
		t.Fatal("Cosy-MachineHostname expected when DSH_QODER_ALIGN_HOSTNAME=1")
	}

	// 关闭开关。
	t.Setenv("DSH_QODER_ALIGN_HEADERS", "0")
	req4, _ := http.NewRequest(http.MethodPost, "https://api2.qoder.sh/test", nil)
	qoderAlignHeaders(req4)
	if req4.Header.Get("Cosy-MachineOS") != "" {
		t.Fatalf("headers must not be added when disabled: %v", req4.Header)
	}
}

func TestQoderBalanceOrgResourcePackage(t *testing.T) {
	// 场景 1：正常 cap + available:true。
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"displayMode":"qoder","qoderUsage":{"userType":"enterprise","orgResourcePackage":{"cap":5000,"used":1200,"remaining":3800,"unit":"credits","available":true}}}`))
	})
	restoreQoderOpenAPIBase(t, srv.URL)
	m := newSeedQoderManager(t)
	bal, err := m.QoderBalance(context.Background(), "qoder", firstQoderAccount(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if bal.Total != 3800 || len(bal.Packages) != 1 {
		t.Fatalf("org package balance wrong: %+v", bal)
	}
	if bal.Packages[0].Total != 5000 || !bal.Packages[0].Active {
		t.Fatalf("org package fields wrong: %+v", bal.Packages[0])
	}

	// 场景 2：cap 缺失兜底 used+remaining，available:false 标 Active:false。
	srv2 := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"displayMode":"qoder","qoderUsage":{"userType":"enterprise","orgResourcePackage":{"used":400,"remaining":600,"available":false}}}`))
	})
	restoreQoderOpenAPIBase(t, srv2.URL)
	bal2, err := m.QoderBalance(context.Background(), "qoder", firstQoderAccount(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if bal2.Packages[0].Total != 1000 || bal2.Packages[0].Remaining != 600 || bal2.Packages[0].Active {
		t.Fatalf("fallback total / inactive flag wrong: %+v", bal2.Packages[0])
	}
}

func TestClaimQoderSamePersonAlreadyClaimed(t *testing.T) {
	m := newSeedQoderManager(t)
	id := firstQoderAccount(t, m)
	pinQoderNow(t, utc8Ms(12, 0))

	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/campaigns") {
			_, _ = w.Write([]byte(`{"showCampaign":true,"claimable":true,"campaigns":[{"campaignId":"c-1","actionType":"CLAIM_BENEFIT","claimStatus":"CLAIMABLE","benefit":{"amount":100}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"BLOCKED","failureCode":"SAME_PERSON_ALREADY_CLAIMED"}`))
	})
	restoreQoderOpenAPIBase(t, srv.URL)

	outcome, err := m.ClaimQoderDailyCheckin(context.Background(), "qoder", id)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "already-claimed" {
		t.Fatalf("SAME_PERSON_ALREADY_CLAIMED must classify as already-claimed, got %+v", outcome)
	}
	if !strings.Contains(outcome.Message, "同一设备") {
		t.Fatalf("device-lock message must be preserved, got %q", outcome.Message)
	}
}

func TestQueueDelayMSMinSafeInterval(t *testing.T) {
	got, ok := QueueDelayMS(&QueueInfo{RetryAfterMs: 0, HasDelay: true})
	if !ok || got != QueueMinDelayMS {
		t.Fatalf("RetryAfterMs=0 must clamp up to %dms, got %d/%v", QueueMinDelayMS, got, ok)
	}
}

func TestRefreshQoderAccountLockAndTerminalHandling(t *testing.T) {
	// 1. 502/429/普通 401 绝不可把 Refreshable 置 false。
	for _, code := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusUnauthorized} {
		srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"temporary_issue"}`))
		})
		restoreQoderOpenAPIBase(t, srv.URL)
		m := newSeedQoderManager(t)
		id := firstQoderAccount(t, m)
		if err := m.RefreshQoderAccount(context.Background(), "qoder", id); err == nil {
			t.Fatalf("HTTP %d should return error", code)
		}
		acc, _ := m.FindAccount(id)
		if !acc.Refreshable {
			t.Fatalf("HTTP %d must NOT permanently mark Refreshable=false", code)
		}
	}

	// 2. 明确终态 invalid_grant 才标 Refreshable=false 并返回 ErrRefreshTokenExpired。
	srvTerm := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	restoreQoderOpenAPIBase(t, srvTerm.URL)
	mTerm := newSeedQoderManager(t)
	idTerm := firstQoderAccount(t, mTerm)
	err := mTerm.RefreshQoderAccount(context.Background(), "qoder", idTerm)
	if !errors.Is(err, ErrRefreshTokenExpired) {
		t.Fatalf("invalid_grant must return ErrRefreshTokenExpired, got %v", err)
	}
	acc, _ := mTerm.FindAccount(idTerm)
	if acc.Refreshable {
		t.Fatal("invalid_grant must mark Refreshable=false")
	}

	// 3. 并发续期串行化（不会交错执行）+ RefreshAllQoder 覆盖 qoder 与 qodercn。
	var inflight, maxInflight int32
	var intlRefreshes, cnRefreshes int32
	srvIntl := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt32(&inflight, 1)
		for {
			prev := atomic.LoadInt32(&maxInflight)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxInflight, prev, cur) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		atomic.AddInt32(&inflight, -1)
		atomic.AddInt32(&intlRefreshes, 1)
		exp := time.Now().Add(24 * time.Hour).UnixMilli()
		_, _ = w.Write([]byte(`{"device_token":"new-intl","refresh_token":"rt-intl-2","expires_at":` + jsonNumberStr(float64(exp)) + `}`))
	})
	srvCN := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&cnRefreshes, 1)
		exp := time.Now().Add(24 * time.Hour).UnixMilli()
		_, _ = w.Write([]byte(`{"device_token":"new-cn","refresh_token":"rt-cn-2","expires_at":` + jsonNumberStr(float64(exp)) + `}`))
	})
	restoreQoderOpenAPIBase(t, srvIntl.URL)
	restoreQoderCNOpenAPIBase(t, srvCN.URL)

	m := newTestManager(t).m
	soonExp := time.Now().Add(10 * time.Minute).UnixMilli()
	addAcc := func(provider string, enabled bool) string {
		id, ref := NewAccountID(provider)
		_ = m.AddAccount(Account{ID: id, Provider: provider, Enabled: enabled, CredentialRef: ref})
		cred := &QoderCredential{SecurityOauthToken: "t", AccessToken: "t", RefreshToken: "rt", MachineID: "m", UID: "u", ExpireTime: soonExp}
		data, _ := json.Marshal(cred)
		_ = m.SetCredential(provider, ref, data, soonExp, true)
		return id
	}
	intlID := addAcc("qoder", true)
	_ = addAcc("qodercn", false) // 已停用账号同样应被 RefreshAllQoder 保鲜

	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = m.RefreshQoderAccount(context.Background(), "qoder", intlID)
		}()
	}
	wg.Wait()
	if atomic.LoadInt32(&maxInflight) > 1 {
		t.Fatalf("per-ref refresh lock failed, max concurrent = %d", maxInflight)
	}

	// 重置为临期再测 RefreshAllQoder 覆盖两站。
	m2 := newTestManager(t).m
	for _, p := range []string{"qoder", "qodercn"} {
		id, ref := NewAccountID(p)
		_ = m2.AddAccount(Account{ID: id, Provider: p, Enabled: p == "qoder", CredentialRef: ref})
		cred := &QoderCredential{SecurityOauthToken: "t", AccessToken: "t", RefreshToken: "rt", MachineID: "m", UID: "u", ExpireTime: soonExp}
		data, _ := json.Marshal(cred)
		_ = m2.SetCredential(p, ref, data, soonExp, true)
	}
	atomic.StoreInt32(&intlRefreshes, 0)
	atomic.StoreInt32(&cnRefreshes, 0)
	m2.RefreshAllQoder(context.Background())
	if atomic.LoadInt32(&intlRefreshes) != 1 || atomic.LoadInt32(&cnRefreshes) != 1 {
		t.Fatalf("RefreshAllQoder must cover both qoder and qodercn: intl=%d cn=%d", intlRefreshes, cnRefreshes)
	}
}

func TestQoderModelMetasFastLmodelHmodel(t *testing.T) {
	for _, provider := range []string{"qoder", "qodercn"} {
		for _, id := range []string{"fast", "lmodel", "hmodel"} {
			table := qoderModelMetas[provider]
			meta, ok := table[id]
			if !ok {
				t.Fatalf("%s missing meta for %q", provider, id)
			}
			if meta.Ctx <= 0 {
				t.Fatalf("%s/%s ctx must be positive", provider, id)
			}
			if id == "hmodel" && !meta.AppOnly {
				t.Fatalf("%s/hmodel must set AppOnly=true", provider)
			}
			if id != "hmodel" && meta.AppOnly {
				t.Fatalf("%s/%s must not set AppOnly", provider, id)
			}
		}
	}
}

func TestQoderModelsForRemoteAndFallback(t *testing.T) {
	InvalidateQoderCatalogCache()
	defer InvalidateQoderCatalogCache()

	// 1. 离线回落包含 fast / lmodel / hmodel。
	mEmpty := newTestManager(t).m
	for _, p := range []string{"qoder", "qodercn"} {
		table := QoderModelsFor(p)(mEmpty)
		ids := map[string]bool{}
		for _, md := range table {
			ids[md.ID] = true
		}
		for _, want := range []string{"fast", "lmodel", "hmodel"} {
			if !ids[want] {
				t.Fatalf("%s fallback table missing %q", p, want)
			}
		}
	}

	// 2. 在线拉取（WASM prepareRequest 签名 + chat/app 场景合并 + app 身份 HungerG 合并）。
	var gotAuthHeader string
	var gotMachineOS string
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader = r.Header.Get("Authorization")
		gotMachineOS = r.Header.Get("Cosy-MachineOS")
		ct := r.Header.Get("Cosy-ClientType")
		if ct == "10" {
			_, _ = w.Write([]byte(`{"app":[
				{"key":"hmodel","display_name":"HungerG","is_vl":true,"is_reasoning":true,"is_free":true,"price_factor":0,"context_config":{"1m":{"token_count":1000000}}}
			]}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"chat":[
				{"key":"fast","display_name":"Fast","is_vl":true,"is_reasoning":false,"price_factor":0.8,"context_config":{"1m":{"token_count":1000000}}}
			],
			"app":[
				{"key":"fast","display_name":"Fast Dup","is_vl":true,"is_reasoning":false,"price_factor":0.8},
				{"key":"lmodel","display_name":"QoDuck","is_vl":true,"is_reasoning":true,"is_free":true,"price_factor":0,"context_config":{"1m":{"token_count":1000000}}}
			]
		}`))
	})
	restoreQoderEncryptedBase(t, "qoder", srv.URL)

	m := newSeedQoderManager(t)
	table := QoderModelsFor("qoder")(m)
	if len(table) != 3 {
		t.Fatalf("expected 3 merged models (fast, lmodel, hmodel), got %+v", table)
	}
	if !strings.Contains(gotAuthHeader, "COSY.") {
		t.Fatalf("catalog request must carry WASM COSY signature, got %q", gotAuthHeader)
	}
	if !qoderMachineOSPattern.MatchString(gotMachineOS) {
		t.Fatalf("catalog request must carry Cosy-MachineOS, got %q", gotMachineOS)
	}
	if table[0].ID != "fast" || table[1].ID != "lmodel" || table[2].ID != "hmodel" {
		t.Fatalf("unexpected model ids/order: %+v", table)
	}
	if !qoderModelMetaFor("qoder", "hmodel").AppOnly {
		t.Fatal("cached hmodel must report AppOnly=true")
	}

	// 动态目录清理注册表必须包含 qoder 与 qodercn。
	registered := map[string]bool{}
	for _, p := range DynamicCatalogProviders() {
		registered[p] = true
	}
	if !registered["qoder"] || !registered["qodercn"] {
		t.Fatalf("qoder/qodercn must be registered in DynamicCatalogProviders, got %v", registered)
	}
}
