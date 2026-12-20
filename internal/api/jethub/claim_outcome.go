package jethub

// 签到（claim）后的渠道级余额强刷门控（ref 4bd15696 ①，上游独立对抗审计）。
//
// 上游缺陷：`if (supportsCreditBalance(provider))` 无条件强刷 ⇒ 今日已领 /
// 反复点也每次强制回源（连点 2 次签到、1 渠道 3 账号 = 9 次上游请求，TTL
// 完全不参与）。修法：强刷门控成「**本次真领到**」（kind === "claimed"）。
//
// 本地落点：
//   - 逐账号余额端点（Free Hub 面板）本就是活查询，无需强刷；
//   - 渠道级合计 BalanceSummaryOf 有 120s TTL 缓存——本轮真领到积分时
//     主动失效，Monitor 下一次轮询即见新余额；already-claimed / inactive /
//     failed 一律不触发回源。
//   - 上游 ④「自动签到也刷」本地无落点：Free Hub 没有自动签到功能
//     （officeace 的「余额查询前自动领取」是有意的渠道差异，另当别论）。

import (
	"context"
	"net/http"

	"github.com/tinylab/tinylab/internal/api/apibase"
	corejethub "github.com/tinylab/tinylab/internal/jethub"
)

// claimBalanceRefresh 本轮**真领到**积分时失效渠道级余额合计缓存。
// provider 从账号解析：minimax/minimaxintl、magicrew/magicrewintl、
// autoclaw/autoclawintl 等多站点渠道的 handler 不知道站点，账号知道。
func (h *Handler) claimBalanceRefresh(accountID string, actuallyEarned bool) {
	if !actuallyEarned {
		return
	}
	if acc, ok := h.d.Manager.FindAccount(accountID); ok {
		corejethub.InvalidateBalanceSummary(acc.Provider)
	}
}

// writeClaimOutcome 写出 `{"outcome": …}` 形式的领取结果，并在本轮真领到
// （outcome.Kind == "claimed"）时触发渠道级余额强刷（ref 4bd15696 ①），
// 同时经 RecordClaimOutcomeSnapshot 落「领后快照」（决策 e：web 面板每日
// claim 也进 lastClaim 数据面；领后余额查询失败则不记快照——与 harness
// 路径同降级语义，best-effort 不影响本响应）。
func (h *Handler) writeClaimOutcome(w http.ResponseWriter, accountID string, outcome *corejethub.ClaimOutcome) {
	actuallyEarned := outcome != nil && outcome.Kind == "claimed"
	h.claimBalanceRefresh(accountID, actuallyEarned)
	if actuallyEarned {
		h.d.Manager.RecordClaimOutcomeSnapshot(context.Background(), accountID, outcome)
	}
	apibase.WriteJSON(w, http.StatusOK, map[string]any{"outcome": outcome})
}