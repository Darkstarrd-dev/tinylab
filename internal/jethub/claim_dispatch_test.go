package jethub

// 统一 claim 分发入口单测（harness claim/credit 轮 §7.1）：能力分类、分发表
// 守卫（21 家 = 22 条每日 claim 路由 − zcode）、错误路径、core 路由真实性、
// onboarding 分发与归一。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// dailyClaimRouteProviders 是 web 侧注册了 POST /{provider}/claim 路由的
// 22 家渠道（internal/api/jethub 各 Register* 函数）；其中 zcode 需浏览器
// 载体页，AI 面结构化跳过 ⇒ 分发表应恰为其余 21 家。
var dailyClaimRouteProviders = []string{
	"autoclaw", "autoclawintl", "baizhi", "buddy", "workbuddy", "codearts",
	"codely", "lobsterai", "loomy", "magicrew", "magicrewintl", "minimax",
	"minimaxintl", "modelscope", "monkeycode", "monkeycodeintl", "officeace",
	"qoder", "qodercn", "raccoon", "trae", "zcode",
}

func TestClaimCapabilityOf(t *testing.T) {
	for _, p := range dailyClaimRouteProviders {
		want := ClaimCapabilityDaily
		if p == "zcode" {
			want = ClaimCapabilityBrowserCarrier
		}
		if got := ClaimCapabilityOf(p); got != want {
			t.Errorf("ClaimCapabilityOf(%s) = %q, want %q", p, got, want)
		}
	}
	// 无每日 claim 端点的 6 家 + 未知渠道。
	for _, p := range []string{"cline", "opencode", "deveco", "qurwork", "accio", "qiniu", "nonexistent"} {
		if got := ClaimCapabilityOf(p); got != ClaimCapabilityNone {
			t.Errorf("ClaimCapabilityOf(%s) = %q, want none", p, got)
		}
	}
}

func TestDailyClaimDispatchTableGuard(t *testing.T) {
	// 分发表是 harness 工具面可 claim 判据的唯一来源：规模与成员钉死，
	// 新增渠道 claim 路由而漏接本表会在此暴露。
	if len(dailyClaimDispatch) != len(dailyClaimRouteProviders)-1 {
		t.Fatalf("dispatch table size = %d, want %d (22 routes − zcode)",
			len(dailyClaimDispatch), len(dailyClaimRouteProviders)-1)
	}
	for _, p := range dailyClaimRouteProviders {
		if p == "zcode" {
			if _, ok := dailyClaimDispatch[p]; ok {
				t.Fatal("zcode must NOT be in the AI dispatch table (browser carrier)")
			}
			continue
		}
		fn, ok := dailyClaimDispatch[p]
		if !ok {
			t.Errorf("provider %s has a web claim route but no dispatch entry", p)
			continue
		}
		if fn == nil {
			t.Errorf("provider %s dispatch entry is nil", p)
		}
		if !ProviderExists(p) {
			t.Errorf("dispatch table has unknown provider %s", p)
		}
	}
}

func TestClaimDailyForAccountErrorPaths(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	ctx := context.Background()

	// 未知账号。
	if _, err := m.ClaimDailyForAccount(ctx, "no-such-account", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account err = %v, want ErrNotFound", err)
	}

	// 无 claim 能力渠道（cline）：描述性错误，不是哨兵。
	idCline, refCline := NewAccountID("cline")
	if err := m.AddAccount(Account{ID: idCline, Provider: "cline", Enabled: true, CredentialRef: refCline}); err != nil {
		t.Fatal(err)
	}
	_, err := m.ClaimDailyForAccount(ctx, idCline, "")
	if err == nil || errors.Is(err, ErrClaimRequiresBrowserCarrier) || !strings.Contains(err.Error(), "no daily claim endpoint") {
		t.Fatalf("cline claim err = %v, want no-endpoint description", err)
	}

	// zcode：浏览器载体哨兵。
	idZcode, refZcode := NewAccountID("zcode")
	if err := m.AddAccount(Account{ID: idZcode, Provider: "zcode", Enabled: true, CredentialRef: refZcode}); err != nil {
		t.Fatal(err)
	}
	_, err = m.ClaimDailyForAccount(ctx, idZcode, "")
	if !errors.Is(err, ErrClaimRequiresBrowserCarrier) {
		t.Fatalf("zcode claim err = %v, want ErrClaimRequiresBrowserCarrier", err)
	}
}

func TestClaimDailyForAccountRoutesToCore(t *testing.T) {
	// 分发真实性：minimax 账号经统一入口到达 ClaimMinimaxDaily core
	//（请求落在官方 signin/claim 端点；claim_result=2 → already-claimed）。
	m := newSeedMinimaxManager(t)
	id := firstMinimaxAccount(t, m)
	var sawPath string
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.Path
		w.Write([]byte(`{"claim_result":2,"base_resp":{"status_code":0}}`))
	})
	restoreMinimaxAPIHost(t, srv.URL)
	outcome, err := m.ClaimDailyForAccount(context.Background(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "already-claimed" {
		t.Fatalf("dispatch did not reach the minimax core: %+v", outcome)
	}
	if !strings.Contains(sawPath, "signin/claim") {
		t.Fatalf("wrong upstream endpoint: %q", sawPath)
	}
}

func TestSupportsOnboardingTasks(t *testing.T) {
	for _, p := range []string{"loomy", "raccoon", "magicrew"} {
		if !SupportsOnboardingTasks(p) {
			t.Errorf("%s must support onboarding tasks", p)
		}
	}
	for _, p := range []string{"minimax", "zcode", "cline", "magicrewintl"} {
		if SupportsOnboardingTasks(p) {
			t.Errorf("%s must NOT support onboarding tasks", p)
		}
	}
}

func TestClaimOnboardingForAccountUnsupported(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	id, ref := NewAccountID("minimax")
	if err := m.AddAccount(Account{ID: id, Provider: "minimax", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	_, err := m.ClaimOnboardingForAccount(context.Background(), id)
	if err == nil || !strings.Contains(err.Error(), "no onboarding tasks") {
		t.Fatalf("err = %v, want no-onboarding description", err)
	}
	if _, err := m.ClaimOnboardingForAccount(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown account err = %v, want ErrNotFound", err)
	}
}

func TestClaimMagicrewOnboardingNormalized(t *testing.T) {
	// magicrew 归一：真领到（含人工任务提示）→ claimed；manualRequired
	// （first_ai_work 上游判人工）如实进 message，不谎报全领。
	env := newTestManager(t)
	m := env.m
	id, ref := NewAccountID("magicrew")
	if err := m.AddAccount(Account{ID: id, Provider: "magicrew", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	cred := &MagicrewCredential{JWT: "test-jwt"}
	data, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetCredential("magicrew", ref, data, 0, false); err != nil {
		t.Fatal(err)
	}
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/api/v1/onboarding/tasks"):
			w.Write([]byte(`{"code":1000,"data":{"tasks":[{"code":"daily_bonus","status":"PENDING","points":"50"},{"code":"first_ai_work","status":"PENDING"}]}}`))
		case r.Method == http.MethodPut:
			w.Write([]byte(`{"code":1000,"data":{"points":"50"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	prod := magicrewProducts["magicrew"]
	old := prod.Host
	prod.Host = srv.URL
	t.Cleanup(func() { prod.Host = old })

	outcome, err := m.ClaimOnboardingForAccount(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "claimed" || outcome.Credit != 50 {
		t.Fatalf("outcome = %+v, want claimed/50", outcome)
	}
	if !strings.Contains(outcome.Message, "first_ai_work") || !strings.Contains(outcome.Message, "人工") {
		t.Fatalf("manual task must be surfaced in message: %q", outcome.Message)
	}
}

func TestClaimMagicrewOnboardingNormalizedNoTasks(t *testing.T) {
	// 无任务 → inactive（透传 core message），不谎报 claimed。
	env := newTestManager(t)
	m := env.m
	id, ref := NewAccountID("magicrew")
	if err := m.AddAccount(Account{ID: id, Provider: "magicrew", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	cred := &MagicrewCredential{JWT: "test-jwt"}
	data, _ := json.Marshal(cred)
	if err := m.SetCredential("magicrew", ref, data, 0, false); err != nil {
		t.Fatal(err)
	}
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":1000,"data":{"tasks":[]}}`))
	})
	prod := magicrewProducts["magicrew"]
	old := prod.Host
	prod.Host = srv.URL
	t.Cleanup(func() { prod.Host = old })

	outcome, err := m.ClaimOnboardingForAccount(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Kind != "inactive" {
		t.Fatalf("outcome = %+v, want inactive", outcome)
	}
}
