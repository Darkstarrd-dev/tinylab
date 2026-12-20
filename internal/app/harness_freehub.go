// harness_freehub.go — app 层为 internal/harness 提供的 FreeHub 就绪视图 +
// claim/余额数据面桥接实现（harness 包绝不 import internal/jethub，结构边界
// 由本文件收敛：jethub 类型 → harness 本地类型转换）。
//
// ⚠️ 就绪/余额查询只读：绝不触发登录/浏览器（浏览器只由用户在 Free Hub 面板
// 明确操作时打开）。claim 系方法是**显式上游操作**（AI 面 freehub_claim*
// 工具触发）：走与 web handler 同一套 core claim 函数，继承 already-claimed
// 幂等/设备代次/Cap PoW/时区/refresh 前置；zcode 不在分发面（浏览器载体）。
package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/jethub"
)

// claim/余额桥接调用的兜底超时（各渠道 core 函数自带内部 HTTP 超时；这里是
// 编排层保险丝，防上游 hang 死住 harness 请求）。
const (
	harnessClaimTimeout   = 120 * time.Second
	harnessBalanceTimeout = 30 * time.Second
	harnessSummaryTimeout = 35 * time.Second
)

// freeHubView 是 harness.FreeHubView 的 app 实现（nil 依赖安全：manager
// 未接线时查询返回未就绪）。
type freeHubView struct {
	jethubMgr *jethub.Manager
}

// newFreeHubView 组装视图；参数可空。
func newFreeHubView(jm *jethub.Manager) *freeHubView {
	if jm == nil {
		return nil
	}
	return &freeHubView{jethubMgr: jm}
}

// jethubProductOf 从桥接 provider ID（jethub-{provider}）提取产品 id；
// 非 jethub- 前缀 ID 按原样返回（桥接 ID 约定之外的容错）。
func jethubProductOf(providerID string) string {
	product := strings.TrimPrefix(providerID, "jethub-")
	if product == "" || product == providerID {
		product = providerID
	}
	return product
}

// JethubEnabled 报告 provider 级启用开关（manager 真相）。harness 枚举路径
// 用它复核注册表里的 jethub- provider，防 SyncKeys 异步 hook 的毫秒级旧数据
// 窗口（禁用后注册表短暂残留）。
func (v *freeHubView) JethubEnabled(providerID string) bool {
	if v.jethubMgr == nil {
		return false
	}
	return v.jethubMgr.IsProviderEnabled(jethubProductOf(providerID))
}

// JethubReady 报告 jethub Provider 可否调用：manager 已接线、provider 已启用、
// 且有至少一个**可路由**账号（SyncKeys 选号池口径——收紧自旧的
// AccountCount > 0：停用/受限/无凭据的账号不算就绪）。只读查询，绝不触发
// 登录/浏览器。
func (v *freeHubView) JethubReady(providerID string) (bool, string) {
	if v.jethubMgr == nil {
		return false, "jet hub is not wired"
	}
	product := jethubProductOf(providerID)
	if !v.jethubMgr.IsProviderEnabled(product) {
		return false, "jet hub provider " + product + " is disabled (enable it in the Free Hub panel)"
	}
	if v.jethubMgr.AccountCount(product) == 0 {
		return false, "jet hub product " + product + " has no accounts (add one in the Free Hub panel)"
	}
	if !v.jethubMgr.HasRoutableAccount(product) {
		return false, "jet hub product " + product + " has no routable account (check credentials / limits)"
	}
	return true, ""
}

// ---------------------------------------------------------------------------
// claim/余额数据面桥接（harness claim/credit 轮）
// ---------------------------------------------------------------------------

// ProviderClaimMeta 返回渠道 claim 能力元数据 + 账号清单（**非凭据**视图：
// AccountView 只含 id/nickname/enabled/hasCredential，红线 1）。
func (v *freeHubView) ProviderClaimMeta(providerID string) (harness.ClaimMeta, bool) {
	if v.jethubMgr == nil {
		return harness.ClaimMeta{}, false
	}
	product := jethubProductOf(providerID)
	var meta jethub.ProviderMeta
	found := false
	for _, p := range jethub.Providers() {
		if p.ID == product {
			meta = p
			found = true
			break
		}
	}
	if !found {
		return harness.ClaimMeta{}, false
	}
	capability := jethub.ClaimCapabilityOf(product)
	var accounts []harness.AccountView
	for _, acc := range v.jethubMgr.Accounts(product) {
		accounts = append(accounts, harness.AccountView{
			ID: acc.ID, Nickname: acc.Nickname, Enabled: acc.Enabled, HasCredential: acc.HasCredential,
		})
	}
	return harness.ClaimMeta{
		Enabled:            v.jethubMgr.IsProviderEnabled(product),
		HasCredits:         meta.HasCredits,
		HasBalance:         meta.HasBalance,
		SupportsOnboarding: jethub.SupportsOnboardingTasks(product),
		HasDailyClaim:      capability == jethub.ClaimCapabilityDaily,
		BrowserCarrierOnly: capability == jethub.ClaimCapabilityBrowserCarrier,
		Accounts:           accounts,
	}, true
}

// ProviderBalanceSummary 返回渠道级余额聚合（manager.BalanceSummaryOf 的
// 120s/15s TTL 缓存口径；error 只有一种：渠道无账号）。
func (v *freeHubView) ProviderBalanceSummary(providerID string) (harness.BalanceSummaryView, error) {
	if v.jethubMgr == nil {
		return harness.BalanceSummaryView{}, fmt.Errorf("jet hub is not wired")
	}
	ctx, cancel := context.WithTimeout(context.Background(), harnessSummaryTimeout)
	defer cancel()
	sum, err := v.jethubMgr.BalanceSummaryOf(ctx, jethubProductOf(providerID))
	if err != nil {
		return harness.BalanceSummaryView{}, err
	}
	out := harness.BalanceSummaryView{OKCount: sum.OKCount, FailedCount: sum.FailedCount}
	for _, g := range sum.Groups {
		out.Groups = append(out.Groups, harness.BalanceGroupView{Unit: g.Unit, Total: g.Total})
	}
	return out, nil
}

// ClaimDaily 执行单账号每日 claim（统一分发入口 ClaimDailyForAccount——与
// web handler 同一套 core 函数）。真领到时负责渠道级余额缓存失效副作用
// （与 web 侧 claimBalanceRefresh 同口径）。includeOnboarding 附加一次性
// 新人任务子结果（onboarding 失败不反噬每日结果，子结果如实 failed）。
func (v *freeHubView) ClaimDaily(providerID, accountID string, includeOnboarding bool) (harness.ClaimOutcomeView, error) {
	if v.jethubMgr == nil {
		return harness.ClaimOutcomeView{}, fmt.Errorf("jet hub is not wired")
	}
	acc, ok := v.jethubMgr.FindAccount(accountID)
	if !ok {
		return harness.ClaimOutcomeView{}, jethub.ErrNotFound
	}
	if jethubProductOf(providerID) != acc.Provider {
		return harness.ClaimOutcomeView{}, fmt.Errorf("account %s does not belong to provider %s", accountID, providerID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), harnessClaimTimeout)
	outcome, err := v.jethubMgr.ClaimDailyForAccount(ctx, accountID, "")
	cancel()
	if err != nil {
		return harness.ClaimOutcomeView{}, err
	}
	view := harness.ClaimOutcomeView{
		Kind: outcome.Kind, Credit: outcome.Credit, Unit: outcome.Unit,
		Message: outcome.Message, CoversToday: outcome.CoversToday,
	}
	if outcome.Kind == "claimed" {
		jethub.InvalidateBalanceSummary(acc.Provider)
	}
	if includeOnboarding && jethub.SupportsOnboardingTasks(acc.Provider) {
		ictx, icancel := context.WithTimeout(context.Background(), harnessClaimTimeout)
		onb, onbErr := v.jethubMgr.ClaimOnboardingForAccount(ictx, accountID)
		icancel()
		// ⚠️ 先判 error 再取消息：ClaimOnboardingForAccount 的成功路径恒返回
		// nil error，若在其为 nil 时调 onbErr.Error() 会必然 panic（且 panic 在
		// 上游奖励可能已发放之后）。onb==nil 分支纯防御（三家 core 在 err==nil
		// 时恒返回非 nil outcome）。
		onbView := harness.OnboardingView{Kind: "failed"}
		if onbErr != nil {
			onbView.Message = onbErr.Error()
		} else if onb != nil {
			onbView = harness.OnboardingView{Kind: onb.Kind, Earned: onb.Credit, Message: onb.Message}
		}
		view.Onboarding = &onbView
	}
	return view, nil
}

// AccountBalance 查询单账号余额——manager.AccountBalance 是 balanceForAccount
// 单点分发的**活查询**（无缓存），保证领后快照拿到的是领后值。
func (v *freeHubView) AccountBalance(providerID, accountID string) (harness.BalanceView, error) {
	if v.jethubMgr == nil {
		return harness.BalanceView{}, fmt.Errorf("jet hub is not wired")
	}
	acc, ok := v.jethubMgr.FindAccount(accountID)
	if !ok {
		return harness.BalanceView{}, jethub.ErrNotFound
	}
	if jethubProductOf(providerID) != acc.Provider {
		return harness.BalanceView{}, fmt.Errorf("account %s does not belong to provider %s", accountID, providerID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), harnessBalanceTimeout)
	defer cancel()
	bal, err := v.jethubMgr.AccountBalance(ctx, accountID)
	if err != nil {
		return harness.BalanceView{}, err
	}
	return harness.BalanceView{Total: bal.Total, ExpiredTotal: bal.ExpiredTotal}, nil
}

// RecordClaimSnapshot 持久化领后快照（账号 provider 真相以 manager 为准，
// 调用方声明的 Provider 仅作 hint）。
func (v *freeHubView) RecordClaimSnapshot(snap harness.ClaimSnapshotView) error {
	if v.jethubMgr == nil {
		return fmt.Errorf("jet hub is not wired")
	}
	acc, ok := v.jethubMgr.FindAccount(snap.AccountID)
	if !ok {
		return jethub.ErrNotFound
	}
	if snap.BalanceAfter == nil {
		// 输入契约：快照必须带领后余额（调用方只在余额查询成功后调用）。
		return fmt.Errorf("snapshot requires balanceAfter")
	}
	return v.jethubMgr.RecordClaimSnapshot(snap.AccountID, jethub.ClaimSnapshot{
		Provider:     acc.Provider,
		At:           snap.At,
		BalanceAfter: *snap.BalanceAfter,
		Unit:         snap.Unit,
		Delta:        snap.Delta,
		CoversToday:  snap.CoversToday,
	})
}

// LastClaimSnapshots 返回渠道全部账号的最近一次真领到快照（At 降序）。
func (v *freeHubView) LastClaimSnapshots(providerID string) []harness.ClaimSnapshotView {
	if v.jethubMgr == nil {
		return nil
	}
	entries := v.jethubMgr.LastClaimSnapshots(jethubProductOf(providerID))
	out := make([]harness.ClaimSnapshotView, 0, len(entries))
	for _, e := range entries {
		balanceAfter := e.Snapshot.BalanceAfter
		out = append(out, harness.ClaimSnapshotView{
			AccountID: e.AccountID, Provider: e.Snapshot.Provider, At: e.Snapshot.At,
			BalanceAfter: &balanceAfter, Unit: e.Snapshot.Unit, Delta: e.Snapshot.Delta,
			CoversToday: e.Snapshot.CoversToday,
		})
	}
	return out
}
