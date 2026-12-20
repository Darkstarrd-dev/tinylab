// harness_freehub_claim_test.go — freeHubView.ClaimDaily 的 app 层回归测试
// （P1-1：onboarding 成功路径 nil-error panic）。
//
// 背景：freeHubView.ClaimDaily 的 onboarding 分支曾在 nil 守卫之前调用
// onbErr.Error()——ClaimOnboardingForAccount 的每条成功路径都返回 nil error，
// 于是「上游成功」反而必然 runtime panic（失败模式倒置），且 panic 发生在上游
// 奖励可能已真实发放之后。本测试用真实 *jethub.Manager + raccoon（onboarding
// 渠道，且有跨包测试 seam SetRaccoonAPIBaseForTest）+ httptest 拦截上游，钉住：
//
//  1. 成功路径（onbErr==nil、onb 非 nil）不 panic 且 view.Onboarding 携带真实
//     outcome（Kind/Earned）——P1-1 主回归（修复前在此 panic）。
//  2. 失败路径（onbErr!=nil）→ Kind=failed + Message 携带上游错误。
//  3. includeOnboarding=false → view.Onboarding 为 nil 且零 onboarding 上游调用。
//
// 说明：修复后 else-if 的 onb==nil 内部边界（onbErr==nil 且 onb==nil）在真实
// manager 下不可达——loomy/raccoon/magicrew 三家的 ClaimOnboardingForAccount
// 在 err==nil 时恒返回非 nil outcome（raccoon 还把 core 的 nil 归一成
// already-claimed），该分支纯属防御性代码。
package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/jethub"
)

const raccoonOnbAccountID = "raccoon-onb-1"

// newRaccoonOnbClaimHarness 组装一个真实 jethub.Manager（一个启用且有凭据的
// raccoon 账号）+ httptest 上游：grant 端点返回 grantBody，其余端点（每日
// 签到/余额等）回良性成功信封。ClaimRaccoonDaily 恒返回 nil error（与 web
// handler 同一套 core），故 ClaimDaily 必达 onboarding 分支；grant 命中计数
// 用于断言 onboarding 确实被触发/未触发。
func newRaccoonOnbClaimHarness(t *testing.T, grantBody string) (mgr *jethub.Manager, grantHits *int) {
	t.Helper()
	dir := t.TempDir()
	key, err := config.GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	mgr, err = jethub.NewManager(dir, key, nil)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	if err := mgr.AddAccount(jethub.Account{
		ID: raccoonOnbAccountID, Provider: "raccoon", Nickname: "onb",
		Enabled: true, CredentialRef: raccoonOnbAccountID, HasCredential: true,
	}); err != nil {
		t.Fatalf("add account: %v", err)
	}
	// 非 JWT token → isRaccoonIAMToken=false → ensureRaccoonIAMConfirmed 跳过
	// IAM 确认 HTTP（否则每条 raccoonRequest 前都多一次 /iam/confirm）。
	if err := mgr.SetCredential("raccoon", raccoonOnbAccountID,
		[]byte(`{"access_token":"test-token"}`), 0, false); err != nil {
		t.Fatalf("set credential: %v", err)
	}
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/login/points/grant") {
			hits++
			fmt.Fprint(w, grantBody)
			return
		}
		// 每日签到/余额等端点：良性成功信封（data 空）。ClaimRaccoonDaily
		// 对这些响应的归类不影响本测试焦点（onboarding），且恒返回 nil error。
		fmt.Fprint(w, `{"code":0,"data":{}}`)
	}))
	t.Cleanup(srv.Close)
	restore := jethub.SetRaccoonAPIBaseForTest(srv.URL)
	t.Cleanup(restore)
	return mgr, &hits
}

func TestFreeHubClaimDailyOnboardingSuccessCarriesOutcome(t *testing.T) {
	// P1-1 主回归：onboarding 成功路径（ClaimOnboardingForAccount 返回非 nil
	// outcome + nil error）不得 panic，且 view.Onboarding 携带真实 outcome。
	mgr, grantHits := newRaccoonOnbClaimHarness(t,
		`{"code":0,"data":{"granted":true,"points":3000}}`)

	view := newFreeHubView(mgr)
	outcome, err := view.ClaimDaily("jethub-raccoon", raccoonOnbAccountID, true)
	if err != nil {
		t.Fatalf("ClaimDaily: %v", err)
	}
	if *grantHits == 0 {
		t.Fatal("onboarding grant endpoint was never called")
	}
	if outcome.Onboarding == nil {
		t.Fatal("view.Onboarding = nil, want carried outcome")
	}
	if outcome.Onboarding.Kind != "claimed" {
		t.Fatalf("onboarding kind = %q, want claimed", outcome.Onboarding.Kind)
	}
	if outcome.Onboarding.Earned != 3000 {
		t.Fatalf("onboarding earned = %v, want 3000", outcome.Onboarding.Earned)
	}
}

func TestFreeHubClaimDailyOnboardingFailureCarriesMessage(t *testing.T) {
	// 失败路径：上游 grant 返回非零 code → ClaimOnboardingForAccount 返回
	// (nil, err) → view.Onboarding.Kind=failed 且 Message 携带上游错误。
	mgr, _ := newRaccoonOnbClaimHarness(t,
		`{"code":500,"message":"simulated upstream failure"}`)

	view := newFreeHubView(mgr)
	outcome, err := view.ClaimDaily("jethub-raccoon", raccoonOnbAccountID, true)
	if err != nil {
		t.Fatalf("ClaimDaily: %v", err)
	}
	if outcome.Onboarding == nil {
		t.Fatal("view.Onboarding = nil, want failed outcome")
	}
	if outcome.Onboarding.Kind != "failed" {
		t.Fatalf("onboarding kind = %q, want failed", outcome.Onboarding.Kind)
	}
	if !strings.Contains(outcome.Onboarding.Message, "simulated upstream failure") {
		t.Fatalf("onboarding message = %q, want it to carry the upstream error",
			outcome.Onboarding.Message)
	}
}

func TestFreeHubClaimDailyOnboardingSkippedYieldsNilView(t *testing.T) {
	// includeOnboarding=false：view.Onboarding 为 nil，且 onboarding 上游零调用
	// （onb==nil 边界的可达形态——onboarding 分支根本不进入）。
	mgr, grantHits := newRaccoonOnbClaimHarness(t,
		`{"code":0,"data":{"granted":true,"points":3000}}`)

	view := newFreeHubView(mgr)
	outcome, err := view.ClaimDaily("jethub-raccoon", raccoonOnbAccountID, false)
	if err != nil {
		t.Fatalf("ClaimDaily: %v", err)
	}
	if outcome.Onboarding != nil {
		t.Fatalf("view.Onboarding = %+v, want nil when includeOnboarding=false",
			outcome.Onboarding)
	}
	if *grantHits != 0 {
		t.Fatalf("onboarding grant endpoint called %d times, want 0 when includeOnboarding=false",
			*grantHits)
	}
}
