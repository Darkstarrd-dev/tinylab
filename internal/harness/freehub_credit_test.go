// freehub_credit_test.go — freehub_balance / freehub_claim / freehub_claim_all
// 的服务级验证（harness claim/credit 轮 §7.1）：门控（JethubEnabled /
// 非 JethubReady / 非 readOnly / 非 checkFreeHubWrite）、dryRun 零上游调用、
// 领后余额+快照流程与降级、claim_all 遍历范围/跳过/预算/单点失败不阻断、
// 响应契约（无 key 材料、无模型可用性字段——两维度分离）。
package harness

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// ---------------------------------------------------------------------------
// fixture：4 渠道注册表 + 能力元数据
// ---------------------------------------------------------------------------

// claimTestAccounts：minimax 三个账号——acc1 可领（enabled+凭据）、
// acc2 停用、acc3 无凭据。
const (
	claimAccOK      = "minimax-acc-ok"
	claimAccOff     = "minimax-acc-off"
	claimAccNoCred  = "minimax-acc-nocred"
	claimAccCodeart = "codearts-acc-ok"
)

func claimTestProviders() []config.Provider {
	mk := func(id, name, prefix string) config.Provider {
		return config.Provider{
			ID: id, Name: name, Prefix: prefix, APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: id + "-k", Key: "cred-blob", Name: "account", IsActive: true}},
			Models: []config.ModelDef{{ID: "test-model"}},
		}
	}
	return []config.Provider{
		mk("jethub-minimax", "MiniMax (Jet Hub)", "mm"),
		mk("jethub-cline", "Cline (Jet Hub)", "cl"),
		mk("jethub-zcode", "ZCode (Jet Hub)", "zc"),
		mk("jethub-trae", "TRAE (Jet Hub)", "tr"),
		mk("jethub-qiniu", "Qiniu (Jet Hub)", "qn"),
		mk("jethub-codearts", "CodeArts (Jet Hub)", "ca"),
	}
}

// setupClaimEnv 组装 claim 测试环境：minimax 可领（3 账号）、cline 无能力、
// zcode 浏览器载体、trae 禁用（不可见）、qiniu 无余额数据面、codearts 可领。
func setupClaimEnv(t *testing.T, opts testEnvOpts) *testEnv {
	t.Helper()
	opts.FakeProxy = true
	fh := newFakeFreeHub()
	opts.FreeHub = fh
	if len(opts.Providers) == 0 {
		opts.Providers = claimTestProviders()
	}
	env := newTestEnv(t, opts)
	fh.SetClaimMeta("jethub-minimax", ClaimMeta{
		Enabled: true, HasCredits: true, HasBalance: true, HasDailyClaim: true,
		Accounts: []AccountView{
			{ID: claimAccOK, Nickname: "ok", Enabled: true, HasCredential: true},
			{ID: claimAccOff, Nickname: "off", Enabled: false, HasCredential: true},
			{ID: claimAccNoCred, Nickname: "nocred", Enabled: true, HasCredential: false},
		},
	})
	fh.SetClaimMeta("jethub-cline", ClaimMeta{
		Enabled: true, HasBalance: true, // HasCredits=false：无 claim 端点（manager.go 零值先例）
		Accounts: []AccountView{{ID: "cline-acc", Enabled: true, HasCredential: true}},
	})
	fh.SetClaimMeta("jethub-zcode", ClaimMeta{
		Enabled: true, HasCredits: true, HasBalance: true, BrowserCarrierOnly: true,
		Accounts: []AccountView{{ID: "zcode-acc", Enabled: true, HasCredential: true}},
	})
	fh.SetClaimMeta("jethub-trae", ClaimMeta{
		Enabled: false, HasCredits: true, HasBalance: true, HasDailyClaim: true,
		Accounts: []AccountView{{ID: "trae-acc", Enabled: true, HasCredential: true}},
	})
	fh.SetClaimMeta("jethub-qiniu", ClaimMeta{
		Enabled: true, // HasBalance=false + HasCredits=false：无余额数据面、无 claim 能力
	})
	fh.SetClaimMeta("jethub-codearts", ClaimMeta{
		Enabled: true, HasCredits: true, HasBalance: true, HasDailyClaim: true,
		Accounts: []AccountView{{ID: claimAccCodeart, Nickname: "ca", Enabled: true, HasCredential: true}},
	})
	fh.SetJethubEnabled("jethub-trae", false)
	env.FH = fh
	return env
}

// fastPacing 把限速/预算变量改短仅供测试改短（balanceTTL 同款先例），
// 测试结束自动恢复。
func fastPacing(t *testing.T, budget time.Duration) {
	t.Helper()
	oldPacing, oldBudget := freeHubClaimPacing, freeHubClaimBudget
	freeHubClaimPacing = time.Millisecond
	freeHubClaimBudget = budget
	t.Cleanup(func() { freeHubClaimPacing, freeHubClaimBudget = oldPacing, oldBudget })
}

// ---------------------------------------------------------------------------
// freehub_balance
// ---------------------------------------------------------------------------

func TestFreeHubBalanceScopeAndGating(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})

	// 省略 providerId：仅已启用且有余额数据面的渠道（trae 禁用不可见、
	// qiniu 无余额数据面不可见）。
	resp, apiErr := env.Svc.FreeHubBalance(FreeHubBalanceRequest{})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	ids := []string{}
	for _, p := range resp.Providers {
		ids = append(ids, p.ProviderID)
	}
	want := []string{"jethub-cline", "jethub-codearts", "jethub-minimax", "jethub-zcode"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("visible providers = %v, want %v", ids, want)
	}
	for _, p := range resp.Providers {
		if p.Note == "" || !strings.Contains(p.Note, "模型可用性") {
			t.Fatalf("provider %s missing two-dimension note", p.ProviderID)
		}
		switch p.ProviderID {
		case "jethub-minimax":
			if !p.Claimable {
				t.Fatal("minimax must be claimable")
			}
		case "jethub-cline":
			if p.Claimable {
				t.Fatal("cline must NOT be claimable (hasCredits=false)")
			}
		case "jethub-codearts":
			if !p.Claimable {
				t.Fatal("codearts must be claimable")
			}
		case "jethub-zcode":
			if !p.Claimable || !p.BrowserCarrierOnly {
				t.Fatalf("zcode claimable=%v browserCarrierOnly=%v, want true/true", p.Claimable, p.BrowserCarrierOnly)
			}
		}
	}
	if resp.Cache.TTLSuccessSec != 120 || resp.Cache.TTLFailureSec != 15 {
		t.Fatalf("cache TTLs = %+v", resp.Cache)
	}

	// 显式禁用渠道 → 503 reason=disabled。
	_, apiErr = env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-trae"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("disabled balance err = %v, want FREEHUB_NOT_READY", apiErr)
	}
	if d, ok := apiErr.Details.(map[string]any); !ok || d["reason"] != "disabled" {
		t.Fatalf("details = %#v, want reason=disabled", apiErr.Details)
	}

	// 未知 provider → 404；非 jethub provider → 422。
	if _, e := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-nope"}); e == nil || e.Code != ErrCodeNotFound {
		t.Fatalf("unknown provider err = %v", e)
	}
	env.Reg.AddProvider(config.Provider{ID: "plain", Name: "Plain", Prefix: "pl", BaseURL: "https://x", APIType: "openai"})
	if _, e := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "plain"}); e == nil || e.Code != ErrCodeValidation {
		t.Fatalf("non-jethub provider err = %v", e)
	}
}

func TestFreeHubBalanceLastClaimAndContract(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.SetBalanceSummary("jethub-minimax", BalanceSummaryView{
		Groups: []BalanceGroupView{{Unit: "credit", Total: 376.05}}, OKCount: 1, FailedCount: 0,
	}, nil)
	// 两个账号的快照：lastClaim 取跨账号最近（At 降序第一条）。
	ba1, ba2 := 100.0, 371.05
	fh.RecordClaimSnapshot(ClaimSnapshotView{AccountID: "older", Provider: "jethub-minimax", At: 1000, BalanceAfter: &ba1, Delta: 5})
	fh.RecordClaimSnapshot(ClaimSnapshotView{AccountID: claimAccOK, Provider: "jethub-minimax", At: 2000, BalanceAfter: &ba2, Delta: 29, Unit: "credit"})

	resp, apiErr := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	p := resp.Providers[0]
	if p.Balance == nil || len(p.Balance.Groups) != 1 || p.Balance.Groups[0].Total != 376.05 {
		t.Fatalf("balance = %+v", p.Balance)
	}
	if p.LastClaim == nil || p.LastClaim.AccountID != claimAccOK || p.LastClaim.At != 2000 {
		t.Fatalf("lastClaim = %+v, want latest (At=2000)", p.LastClaim)
	}
	if p.LastClaim.BalanceAfter == nil || *p.LastClaim.BalanceAfter != 371.05 || p.LastClaim.Delta != 29 {
		t.Fatalf("lastClaim values = %+v", p.LastClaim)
	}

	// 响应契约（红线）：无任何 key 材料字段、无模型可用性字段（两维度分离）。
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(raw))
	for _, forbidden := range []string{"credential", "apikey", "api_key", "secret", `"token"`, `"key"`, `"keys"`} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("response must not contain key-material field %q: %s", forbidden, raw)
		}
	}
	for _, forbidden := range []string{"models", "modelcount", "availablemodel", "modelList"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("balance response must not contain model-availability field %q: %s", forbidden, raw)
		}
	}
}

func TestFreeHubBalanceSummaryErrorSurfaced(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})
	env.FH.SetBalanceSummary("jethub-minimax", BalanceSummaryView{}, errors.New("no accounts"))
	resp, apiErr := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	p := resp.Providers[0]
	if p.Balance != nil {
		t.Fatalf("balance must be null on summary error, got %+v", p.Balance)
	}
	if !strings.Contains(p.BalanceError, "no accounts") {
		t.Fatalf("balanceError = %q", p.BalanceError)
	}
	if p.LastClaim != nil {
		t.Fatalf("lastClaim must be null when never claimed, got %+v", p.LastClaim)
	}
}

// ---------------------------------------------------------------------------
// freehub_claim
// ---------------------------------------------------------------------------

func TestFreeHubClaimDryRunZeroUpstream(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{
		ProviderID: "jethub-minimax", DryRun: true,
	})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if !resp.DryRun || len(resp.Results) != 1 {
		t.Fatalf("dryRun results = %+v", resp.Results)
	}
	item := resp.Results[0]
	if item.Kind != "planned" || item.AccountID != claimAccOK {
		t.Fatalf("plan item = %+v, want planned/%s (only enabled+credentialed)", item, claimAccOK)
	}
	if calls := env.FH.ClaimCalls(); len(calls) != 0 {
		t.Fatalf("dryRun must make zero upstream calls, got %v", calls)
	}
	if snaps := env.FH.RecordedSnapshots(); len(snaps) != 0 {
		t.Fatal("dryRun must not record snapshots")
	}
}

func TestFreeHubClaimRealFlowRecordsSnapshot(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	covers := true
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "claimed", Credit: 5, Unit: "credit", Message: "签到成功", CoversToday: &covers}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{Total: 371.05}, nil)

	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results = %+v", resp.Results)
	}
	item := resp.Results[0]
	if item.Kind != "claimed" || item.Credit != 5 || item.Unit != "credit" {
		t.Fatalf("item = %+v", item)
	}
	if item.BalanceAfter == nil || *item.BalanceAfter != 371.05 {
		t.Fatalf("balanceAfter = %+v", item.BalanceAfter)
	}
	if !item.SnapshotRecorded {
		t.Fatal("snapshotRecorded must be true")
	}
	snaps := fh.RecordedSnapshots()
	if len(snaps) != 1 || snaps[0].AccountID != claimAccOK || snaps[0].BalanceAfter == nil || *snaps[0].BalanceAfter != 371.05 || snaps[0].Delta != 5 {
		t.Fatalf("recorded snapshots = %+v", snaps)
	}
	calls := fh.ClaimCalls()
	if len(calls) != 1 || calls[0].AccountID != claimAccOK || calls[0].ProviderID != "jethub-minimax" {
		t.Fatalf("claim calls = %+v", calls)
	}
}

func TestFreeHubClaimBalanceFailDegradesNotClaim(t *testing.T) {
	// 降级语义：领后余额查询失败 → claim 结果仍有效（kind=claimed），
	// balanceAfter=null + snapshotRecorded=false + message 注明。
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "claimed", Credit: 5, Message: "签到成功"}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{}, errors.New("upstream timeout"))

	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	item := resp.Results[0]
	if item.Kind != "claimed" {
		t.Fatalf("claim result must stay valid, got %+v", item)
	}
	if item.BalanceAfter != nil || item.SnapshotRecorded {
		t.Fatalf("degraded item = %+v", item)
	}
	if !strings.Contains(item.Message, "领后余额查询失败") || !strings.Contains(item.Message, "领取结果仍有效") {
		t.Fatalf("message must annotate degradation: %q", item.Message)
	}
	if snaps := fh.RecordedSnapshots(); len(snaps) != 0 {
		t.Fatal("failed balance query must not record a snapshot")
	}
}

func TestFreeHubClaimSnapshotWriteFailStillReportsBalance(t *testing.T) {
	// 快照落盘失败：余额已查到（balanceAfter 有值）但 snapshotRecorded=false，
	// message 注明——诚实报告，不谎报落盘。
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "claimed", Credit: 5}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{Total: 42}, nil)
	fh.SetRecordSnapshotErr(errors.New("disk full"))

	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	item := resp.Results[0]
	if item.Kind != "claimed" || item.SnapshotRecorded {
		t.Fatalf("item = %+v", item)
	}
	if item.BalanceAfter == nil || *item.BalanceAfter != 42 {
		t.Fatalf("balanceAfter = %+v (queried balance must still surface)", item.BalanceAfter)
	}
	if !strings.Contains(item.Message, "快照落盘失败") {
		t.Fatalf("message must annotate snapshot failure: %q", item.Message)
	}
}

func TestFreeHubClaimAlreadyClaimedIdempotent(t *testing.T) {
	// already-claimed 是正常结果项（幂等），不查余额、不落快照。
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "already-claimed", Message: "今日已签到"}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{Total: 999}, nil) // 若被误查会落 999 快照

	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	item := resp.Results[0]
	if item.Kind != "already-claimed" || item.Message != "今日已签到" {
		t.Fatalf("item = %+v", item)
	}
	if item.BalanceAfter != nil || item.SnapshotRecorded {
		t.Fatalf("non-claimed must not query balance or record: %+v", item)
	}
	if snaps := fh.RecordedSnapshots(); len(snaps) != 0 {
		t.Fatal("already-claimed must not record snapshots")
	}
}

func TestFreeHubClaimClaimErrorHonest(t *testing.T) {
	// 诚实失败：core 错误如实透传为 failed，不谎报 claimed。
	env := setupClaimEnv(t, testEnvOpts{})
	env.FH.QueueClaim(claimAccOK, ClaimOutcomeView{}, errors.New("minimax: 凭据已失效"))
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	item := resp.Results[0]
	if item.Kind != "failed" || !strings.Contains(item.Message, "凭据已失效") {
		t.Fatalf("item = %+v", item)
	}
}

func TestFreeHubClaimZcodeStructuredSkip(t *testing.T) {
	// 决策 c：zcode → 结构化 skipped（不是错误），message 引导面板手动。
	env := setupClaimEnv(t, testEnvOpts{})
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-zcode"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results = %+v", resp.Results)
	}
	item := resp.Results[0]
	if item.Kind != "skipped" || item.Reason != SkipReasonRequiresBrowserCarrier {
		t.Fatalf("item = %+v", item)
	}
	if !strings.Contains(item.Message, "Free Hub 面板") {
		t.Fatalf("skip message must guide to the panel: %q", item.Message)
	}
	if calls := env.FH.ClaimCalls(); len(calls) != 0 {
		t.Fatal("zcode skip must make zero upstream calls")
	}
}

func TestFreeHubClaimNoCapabilitySkip(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-cline"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	item := resp.Results[0]
	if item.Kind != "skipped" || item.Reason != SkipReasonNoClaimCapability {
		t.Fatalf("item = %+v", item)
	}
}

func TestFreeHubClaimGating(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})

	// 禁用 → 503 reason=disabled。
	_, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-trae"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("disabled claim err = %v", apiErr)
	}
	if d, ok := apiErr.Details.(map[string]any); !ok || d["reason"] != "disabled" {
		t.Fatalf("details = %#v", apiErr.Details)
	}
	// 未知 → 404。
	if _, e := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-nope"}); e == nil || e.Code != ErrCodeNotFound {
		t.Fatalf("unknown provider err = %v", e)
	}
	// 缺 providerId → 422。
	if _, e := env.Svc.FreeHubClaim(FreeHubClaimRequest{}); e == nil || e.Code != ErrCodeValidation {
		t.Fatalf("missing providerId err = %v", e)
	}
	// 账号不存在 → 404。
	if _, e := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: "ghost"}); e == nil || e.Code != ErrCodeNotFound {
		t.Fatalf("unknown account err = %v", e)
	}
	// 账号停用 → 结构化 skipped（非 4xx）。
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOff})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if resp.Results[0].Kind != "skipped" || resp.Results[0].Reason != SkipReasonAccountNotEnabled {
		t.Fatalf("disabled account item = %+v", resp.Results[0])
	}
	// 账号无凭据 → 结构化 skipped。
	resp, apiErr = env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccNoCred})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if resp.Results[0].Kind != "skipped" || resp.Results[0].Reason != SkipReasonNoCredential {
		t.Fatalf("no-credential account item = %+v", resp.Results[0])
	}
}

func TestFreeHubClaimNotGatedByReadOnlyOrJethubReady(t *testing.T) {
	// 决策 a + 设计 §4.2：claim 不受 harness.readOnly 拦（invoke/probe 先例）、
	// 不过 checkFreeHubWrite、不以 JethubReady 为前置（fake 默认 not ready）。
	env := setupClaimEnv(t, testEnvOpts{ReadOnly: true})
	fh := env.FH
	// JethubReady 保持默认 false（newFakeFreeHub 未 SetJethubReady）。
	if ready, _ := fh.JethubReady("jethub-minimax"); ready {
		t.Fatal("fixture must start not-ready to prove claim doesn't gate on it")
	}
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "already-claimed", Message: "今日已签到"}, nil)
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatalf("claim must not be blocked by readOnly/ready/write-guard: %v", apiErr)
	}
	if resp.Results[0].Kind != "already-claimed" {
		t.Fatalf("item = %+v", resp.Results[0])
	}
	// balance 同样不受 readOnly 拦（只读工具）。
	if _, e := env.Svc.FreeHubBalance(FreeHubBalanceRequest{}); e != nil {
		t.Fatalf("balance under readOnly: %v", e)
	}
}

func TestFreeHubClaimMultiAccountSerial(t *testing.T) {
	// 省略 accountId = 该渠道全部启用且有凭据账号串行：只有 acc1 可领
	//（acc2 停用、acc3 无凭据）。
	fastPacing(t, time.Hour)
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "claimed", Credit: 1}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{Total: 10}, nil)

	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if len(resp.Results) != 1 || resp.Results[0].AccountID != claimAccOK {
		t.Fatalf("results = %+v", resp.Results)
	}
	calls := fh.ClaimCalls()
	if len(calls) != 1 || calls[0].AccountID != claimAccOK {
		t.Fatalf("calls = %+v", calls)
	}
}

// ---------------------------------------------------------------------------
// freehub_claim_all
// ---------------------------------------------------------------------------

func TestFreeHubClaimAllScopeAndSkips(t *testing.T) {
	fastPacing(t, time.Hour)
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "claimed", Credit: 5, Message: "签到成功"}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{Total: 376.05}, nil)
	fh.QueueClaim(claimAccCodeart, ClaimOutcomeView{Kind: "already-claimed", Message: "今日已领取"}, nil)

	resp, apiErr := env.Svc.FreeHubClaimAll(FreeHubClaimAllRequest{})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	// 真跑：minimax acc1 claimed + codearts acc already-claimed（其余账号
	// 停用/无凭据不进遍历）。
	if len(resp.Results) != 2 {
		t.Fatalf("results = %+v", resp.Results)
	}
	byProvider := map[string]FreeHubClaimResultItem{}
	for _, r := range resp.Results {
		byProvider[r.ProviderID] = r
	}
	if byProvider["jethub-minimax"].Kind != "claimed" || byProvider["jethub-minimax"].AccountID != claimAccOK {
		t.Fatalf("minimax item = %+v", byProvider["jethub-minimax"])
	}
	if byProvider["jethub-codearts"].Kind != "already-claimed" {
		t.Fatalf("codearts item = %+v", byProvider["jethub-codearts"])
	}
	// skipped：zcode（载体）、cline（无能力）、qiniu（无能力）。trae 禁用
	// 不可见——不进 skipped。
	skipped := map[string]string{}
	for _, s := range resp.Skipped {
		skipped[s.ProviderID] = s.Reason
	}
	if _, ok := skipped["jethub-trae"]; ok {
		t.Fatal("disabled provider must be invisible (not in skipped)")
	}
	if skipped["jethub-zcode"] != SkipReasonRequiresBrowserCarrier {
		t.Fatalf("zcode skip = %q", skipped["jethub-zcode"])
	}
	if skipped["jethub-cline"] != SkipReasonNoClaimCapability || skipped["jethub-qiniu"] != SkipReasonNoClaimCapability {
		t.Fatalf("no-capability skips wrong: %+v", skipped)
	}
	// summary：部分成功是正常态。
	if resp.Summary.Claimed != 1 || resp.Summary.AlreadyClaimed != 1 || resp.Summary.SkippedProviders != len(resp.Skipped) {
		t.Fatalf("summary = %+v (skippedProviders=%d)", resp.Summary, len(resp.Skipped))
	}
	if resp.DurationMs < 0 || resp.GeneratedAt <= 0 {
		t.Fatalf("timing fields = %+v", resp)
	}
}

func TestFreeHubClaimAllDryRunZeroUpstream(t *testing.T) {
	fastPacing(t, time.Hour)
	env := setupClaimEnv(t, testEnvOpts{})
	resp, apiErr := env.Svc.FreeHubClaimAll(FreeHubClaimAllRequest{DryRun: true})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if !resp.DryRun {
		t.Fatal("dryRun flag lost")
	}
	planned := 0
	for _, r := range resp.Results {
		if r.Kind != "planned" {
			t.Fatalf("dryRun must only plan, got %+v", r)
		}
		planned++
	}
	if planned != 2 { // minimax acc1 + codearts acc
		t.Fatalf("planned = %d, want 2", planned)
	}
	if calls := env.FH.ClaimCalls(); len(calls) != 0 {
		t.Fatalf("dryRun must make zero upstream calls: %v", calls)
	}
	if resp.Summary.Planned != 2 || resp.Summary.Claimed != 0 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
}

func TestFreeHubClaimAllBudgetExhausted(t *testing.T) {
	// 预算耗尽：负预算确保所有可领渠道在启动前即 skipped（budget-exhausted），
	// 零上游调用；dryRun 不受预算约束。
	fastPacing(t, -1) // 负预算确保首次检查即超，避免时钟粒度致 elapsed=0 的间歇漏跳
	env := setupClaimEnv(t, testEnvOpts{})
	resp, apiErr := env.Svc.FreeHubClaimAll(FreeHubClaimAllRequest{})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if !resp.Summary.BudgetExhausted {
		t.Fatalf("budgetExhausted flag = false, summary = %+v", resp.Summary)
	}
	if len(resp.Results) != 0 {
		t.Fatalf("budget-exhausted run must claim nothing: %+v", resp.Results)
	}
	budgetSkips := 0
	for _, s := range resp.Skipped {
		if s.Reason == SkipReasonBudgetExhausted {
			budgetSkips++
		}
	}
	if budgetSkips < 2 { // minimax + codearts（zcode/cline/qiniu 仍按能力跳过）
		t.Fatalf("budget skips = %d, want >= 2: %+v", budgetSkips, resp.Skipped)
	}
	if calls := env.FH.ClaimCalls(); len(calls) != 0 {
		t.Fatal("budget-exhausted run must make zero upstream calls")
	}

	// dryRun + 预算耗尽：仍出计划（dryRun 零上游、不受预算约束）。
	resp2, apiErr := env.Svc.FreeHubClaimAll(FreeHubClaimAllRequest{DryRun: true})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if resp2.Summary.Planned != 2 || resp2.Summary.BudgetExhausted {
		t.Fatalf("dryRun under exhausted budget = %+v", resp2.Summary)
	}
}

func TestFreeHubClaimAllSingleFailureDoesNotBlock(t *testing.T) {
	fastPacing(t, time.Hour)
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	// minimax acc1 失败；codearts acc 成功——单账号失败不阻断整体。
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{}, errors.New("upstream 500"))
	fh.QueueClaim(claimAccCodeart, ClaimOutcomeView{Kind: "claimed", Credit: 2, Message: "签到成功"}, nil)
	fh.SetAccountBalance(claimAccCodeart, BalanceView{Total: 8}, nil)

	resp, apiErr := env.Svc.FreeHubClaimAll(FreeHubClaimAllRequest{})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	byAccount := map[string]FreeHubClaimResultItem{}
	for _, r := range resp.Results {
		byAccount[r.AccountID] = r
	}
	if byAccount[claimAccOK].Kind != "failed" || !strings.Contains(byAccount[claimAccOK].Message, "upstream 500") {
		t.Fatalf("minimax item = %+v", byAccount[claimAccOK])
	}
	ca := byAccount[claimAccCodeart]
	if ca.Kind != "claimed" || !ca.SnapshotRecorded || ca.BalanceAfter == nil || *ca.BalanceAfter != 8 {
		t.Fatalf("codearts item = %+v", ca)
	}
	if resp.Summary.Failed != 1 || resp.Summary.Claimed != 1 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
}

// ---------------------------------------------------------------------------
// REST 表面（mount + 信封 + 空 body 容忍）
// ---------------------------------------------------------------------------

func TestFreeHubClaimRESTRoutes(t *testing.T) {
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "already-claimed", Message: "今日已签到"}, nil)

	// GET /freehub/balance（query 参数）。
	w, out := doHarnessRequest(t, env, http.MethodGet, "/api/harness/freehub/balance", nil, "")
	if w.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("balance REST = %d %v", w.Code, out)
	}
	// POST /freehub/claim。
	w, out = doHarnessRequest(t, env, http.MethodPost, "/api/harness/freehub/claim",
		map[string]any{"providerId": "jethub-minimax", "accountId": claimAccOK}, "")
	if w.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("claim REST = %d %v", w.Code, out)
	}
	data, _ := out["data"].(map[string]any)
	results, _ := data["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("claim REST results = %v", out["data"])
	}
	// POST /freehub/claim-all 空 body 合法。
	w, out = doHarnessRequest(t, env, http.MethodPost, "/api/harness/freehub/claim-all", nil, "")
	if w.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("claim-all REST (empty body) = %d %v", w.Code, out)
	}
	// 门控错误也走 REST 信封：禁用渠道 → 503。
	w, out = doHarnessRequest(t, env, http.MethodPost, "/api/harness/freehub/claim",
		map[string]any{"providerId": "jethub-trae"}, "")
	if w.Code != http.StatusServiceUnavailable || errorCode(t, out) != ErrCodeFreeHubNotReady {
		t.Fatalf("disabled claim REST = %d %v", w.Code, out)
	}
}

// ---------------------------------------------------------------------------
// 既有守卫回归：checkFreeHubWrite 路径不变（claim 新路径不得误接）
// ---------------------------------------------------------------------------

func TestFreeHubClaimDoesNotTouchWriteGuards(t *testing.T) {
	// claim 系工具对 jethub provider 不产生 FREEHUB_READ_ONLY（checkFreeHubWrite
	// 只守配置写路径）；readOnly 开启也不拦（决策 a）。既有 7 条写路径的
	// 403 行为由 TestFreeHubAllWritesRejected 守住（本文件不重复）。
	env := setupClaimEnv(t, testEnvOpts{ReadOnly: true})
	fh := env.FH
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "already-claimed"}, nil)
	_, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil && apiErr.Code == ErrCodeFreeHubReadOnly {
		t.Fatal("claim must NOT be intercepted by checkFreeHubWrite")
	}
	if apiErr != nil && apiErr.Code == ErrCodeReadOnlyMode {
		t.Fatal("claim must NOT be intercepted by harness.readOnly (decision a)")
	}
	if apiErr != nil {
		t.Fatalf("claim unexpectedly failed: %v", apiErr)
	}
	// 对照（非 readOnly 环境）：配置写路径仍被 checkFreeHubWrite 拦 → 403。
	env2 := setupClaimEnv(t, testEnvOpts{})
	if _, e := env2.Svc.ProviderUpdate("jethub-minimax", ProviderPatch{Name: new("x")}); e == nil || e.Code != ErrCodeFreeHubReadOnly {
		t.Fatalf("config write guard regressed: %v", e)
	}
}

func TestFreeHubClaimDisabledDetached503(t *testing.T) {
	// P2-1（设计 §2.3）：禁用 provider 被摘桥（移出注册表），但桥（manager
	// 真相）还认得该产品——必须 503 reason=disabled，不是 404 NOT_FOUND（与
	// invoke 口径一致；AI 客户端不会把「被禁用」误读为「不存在」）。
	fh := newFakeFreeHub()
	fh.SetClaimMeta("jethub-minimax", ClaimMeta{Enabled: false, HasCredits: true, HasDailyClaim: true,
		Accounts: []AccountView{{ID: "minimax-x", Enabled: true, HasCredential: true}}})
	// 注册表无 jethub-minimax（模拟摘桥态）；只有一个无关 jethub provider。
	env := newTestEnv(t, testEnvOpts{FakeProxy: true, FreeHub: fh, Providers: []config.Provider{
		{ID: "jethub-cline", Name: "Cline (Jet Hub)", Prefix: "cl", APIType: "jethub", IsActive: true,
			Keys:   []config.Key{{ID: "k", Key: "cred-blob", Name: "account", IsActive: true}},
			Models: []config.ModelDef{{ID: "test-model"}}},
	}})
	// 前缀形：禁用+摘桥 → 503（非 404）。
	_, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("disabled+detached claim must be 503, got %v", apiErr)
	}
	if d, ok := apiErr.Details.(map[string]any); !ok || d["reason"] != "disabled" {
		t.Fatalf("details = %#v, want reason=disabled", apiErr.Details)
	}
	// 裸形：同样 503（P2-3 归一 × P2-1 摘桥）。
	_, apiErr = env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "minimax"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("bare disabled+detached claim must be 503, got %v", apiErr)
	}
	// balance 面：禁用+摘桥同样 503（非 404）。
	_, apiErr = env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if apiErr == nil || apiErr.Code != ErrCodeFreeHubNotReady {
		t.Fatalf("balance disabled+detached must be 503, got %v", apiErr)
	}
	// 对照：真不存在的产品仍 404（不被误判为禁用）。
	_, apiErr = env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-nope"})
	if apiErr == nil || apiErr.Code != ErrCodeNotFound {
		t.Fatalf("unknown provider must be 404, got %v", apiErr)
	}
}

func TestFreeHubProviderIDFormsConsistent(t *testing.T) {
	// P2-3：三工具 providerId 口径一致——jethub- 前缀与裸渠道 id 两形态都接受、
	// 内部归一，解析到同一渠道。
	env := setupClaimEnv(t, testEnvOpts{})

	// balance：裸形与前缀形解析到同一渠道。
	bare, e1 := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "minimax"})
	prefixed, e2 := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if e1 != nil || e2 != nil {
		t.Fatalf("balance forms: bare=%v prefixed=%v", e1, e2)
	}
	if len(bare.Providers) != 1 || bare.Providers[0].ProviderID != "jethub-minimax" {
		t.Fatalf("bare balance = %+v", bare.Providers)
	}
	if len(prefixed.Providers) != 1 || prefixed.Providers[0].ProviderID != "jethub-minimax" {
		t.Fatalf("prefixed balance = %+v", prefixed.Providers)
	}

	// claim：两形态到达同一渠道（dryRun 计划一致、零上游调用）。
	claimBare, e3 := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "minimax", DryRun: true})
	claimPrefixed, e4 := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", DryRun: true})
	if e3 != nil || e4 != nil {
		t.Fatalf("claim forms: bare=%v prefixed=%v", e3, e4)
	}
	if claimBare.ProviderID != "jethub-minimax" || claimPrefixed.ProviderID != "jethub-minimax" {
		t.Fatalf("claim providerId: bare=%q prefixed=%q", claimBare.ProviderID, claimPrefixed.ProviderID)
	}
	if len(claimBare.Results) == 0 || len(claimBare.Results) != len(claimPrefixed.Results) {
		t.Fatalf("claim results differ between forms: bare=%d prefixed=%d", len(claimBare.Results), len(claimPrefixed.Results))
	}
	if calls := env.FH.ClaimCalls(); len(calls) != 0 {
		t.Fatalf("dryRun must make zero upstream calls, got %v", calls)
	}
}

func TestFreeHubClaimSnapshotCarriesUnitCoversToday(t *testing.T) {
	// P2-2：claim 结果携带 unit/coversToday 时，落盘快照与读回 lastClaim 必须
	// 无损携带（如实映射；本测试用非空 unit=token + 显式 coversToday=false）。
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	covers := false
	fh.QueueClaim(claimAccOK, ClaimOutcomeView{Kind: "claimed", Credit: 100, Unit: "token", Message: "领到额度", CoversToday: &covers}, nil)
	fh.SetAccountBalance(claimAccOK, BalanceView{Total: 500}, nil)
	resp, apiErr := env.Svc.FreeHubClaim(FreeHubClaimRequest{ProviderID: "jethub-minimax", AccountID: claimAccOK})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	item := resp.Results[0]
	if item.Kind != "claimed" || item.Unit != "token" {
		t.Fatalf("claim result = %+v, want claimed/token", item)
	}
	if item.CoversToday == nil || *item.CoversToday != false {
		t.Fatalf("claim result coversToday = %v, want false", item.CoversToday)
	}
	snaps := fh.RecordedSnapshots()
	if len(snaps) != 1 || snaps[0].Unit != "token" || snaps[0].CoversToday == nil || *snaps[0].CoversToday != false {
		t.Fatalf("snapshot must carry unit+coversToday: %+v", snaps)
	}
	// lastClaim 读回：unit 原样、coversToday 透传。
	fh.SetBalanceSummary("jethub-minimax", BalanceSummaryView{Groups: []BalanceGroupView{{Unit: "token", Total: 500}}}, nil)
	balResp, apiErr := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	lc := balResp.Providers[0].LastClaim
	if lc == nil || lc.Unit != "token" || lc.CoversToday == nil || *lc.CoversToday != false {
		t.Fatalf("lastClaim = %+v, want unit=token coversToday=false", lc)
	}
}

func TestFreeHubBalanceLastClaimUnitNormalized(t *testing.T) {
	// P2-2 + coversToday 裁决续作（管理员裁决 a）：空 unit 快照（minimax 形态，
	// 无 unit / 无 coversToday 键）→ lastClaim.unit 归一为 credit（与
	// balance.groups[].unit 同口径）、coversToday 视图层按契约 nil→true 显式化
	// （存储层如实——jethub 仍落 nil，见 TestClaimSnapshotOldFormatDefaults）。
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	ba := 371.05
	fh.RecordClaimSnapshot(ClaimSnapshotView{AccountID: claimAccOK, Provider: "jethub-minimax", At: 2000, BalanceAfter: &ba, Delta: 29})
	fh.SetBalanceSummary("jethub-minimax", BalanceSummaryView{Groups: []BalanceGroupView{{Unit: "credit", Total: 371.05}}}, nil)
	resp, apiErr := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	lc := resp.Providers[0].LastClaim
	if lc == nil {
		t.Fatal("lastClaim = nil")
	}
	if lc.Unit != "credit" {
		t.Fatalf("lastClaim.unit = %q, want normalized credit", lc.Unit)
	}
	if lc.CoversToday == nil || !*lc.CoversToday {
		t.Fatalf("coversToday must be view-normalized to true when nil (contract nil=yes), got %v", lc.CoversToday)
	}
}

func TestFreeHubBalanceLastClaimCoversTodayExplicitFalsePreserved(t *testing.T) {
	// 裁决 a 的另一半：显式 false（如 qoder 跨天轮次）原样保留——视图层只
	// 归一 nil，不动显式值。
	env := setupClaimEnv(t, testEnvOpts{})
	fh := env.FH
	ba := 371.05
	false := false
	fh.RecordClaimSnapshot(ClaimSnapshotView{AccountID: claimAccOK, Provider: "jethub-minimax", At: 2000, BalanceAfter: &ba, Unit: "credit", Delta: 29, CoversToday: &false})
	fh.SetBalanceSummary("jethub-minimax", BalanceSummaryView{Groups: []BalanceGroupView{{Unit: "credit", Total: 371.05}}}, nil)
	resp, apiErr := env.Svc.FreeHubBalance(FreeHubBalanceRequest{ProviderID: "jethub-minimax"})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	lc := resp.Providers[0].LastClaim
	if lc == nil || lc.CoversToday == nil || *lc.CoversToday != false {
		t.Fatalf("explicit coversToday=false must be preserved, got %v", lc.CoversToday)
	}
}
