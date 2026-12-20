// freehub_credit.go — FreeHub claim/credit AI 控制面（harness claim/credit 轮）：
// freehub_balance / freehub_claim / freehub_claim_all 三工具的服务端实现。
//
// 红线（设计 §4，违反即返工）：
//  1. 响应不含任何 key 材料字段（仅 accountId/nickname/credit 数值/余额）；
//     不复用 internal/api/keys 的明文 DTO。
//  2. 余额响应不含任何模型可用性字段——**两维度分离**：渠道级 credit ≠
//     模型级可用性（minimax 聚合余额与个别模型 402 并存是正常上游行为）；
//     note 字段明示口径，模型可用性沿用 availability_overview 既有口径。
//  3. claim **不过 checkFreeHubWrite**（它防「写 TinyLab 配置」，claim 是上游
//     「领取收益」操作、不写 config.yaml；过了会恒 403 误杀全部目标渠道），
//     也**不受 harness.readOnly 拦**（与 invoke/probe 有真实副作用不拦的
//     既有先例一致——决策 a）。
//  4. 门控 = JethubEnabled + 账号级 enabled∧有凭据；**不用 JethubReady**
//     前置（HasRoutableAccount 口径过严：永久锁/policyBlocked 账号不能推理
//     但可能可 claim）。禁用 provider 在 balance 面不可见、claim 面 503
//     reason=disabled（与 invoke 口径一致）。
//  5. 诚实失败：不谎报 claimed（上游 message 如实透传；modelscope delta=0 →
//     inactive 先例）；already-claimed 是正常结果项（幂等），不是错误。
//  6. 日志只记 accountId（本文件不打日志；桥接层遵守同一纪律）。

package harness

import (
	"sort"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

// claim 节奏与预算（包级变量仅供测试改短——balanceTTL 同款先例）。
var (
	// freeHubClaimPacing 是账号间最小间隔（串行限速）。
	freeHubClaimPacing = 500 * time.Millisecond
	// freeHubClaimBudget 是 claim_all / 多账号 claim 的总预算：超预算后
	// 剩余渠道/账号 skipped（reason=budget-exhausted），在途 claim 不腰斩。
	freeHubClaimBudget = 120 * time.Second
)

// skipped reason 词表（结构化跳过，不是错误）。
const (
	SkipReasonNoClaimCapability      = "no-claim-capability"    // 渠道无每日 claim 端点（cline/opencode/deveco/qurwork/accio/qiniu）
	SkipReasonRequiresBrowserCarrier = "requiresBrowserCarrier" // zcode：claim 需真实浏览器载体页过阿里云验证
	SkipReasonBudgetExhausted        = "budget-exhausted"       // claim_all 总预算耗尽
	SkipReasonNoEnabledAccount       = "no-enabled-account"     // 渠道无启用且有凭据的账号
	SkipReasonAccountNotEnabled      = "account-not-enabled"    // 显式 accountId 的账号被停用
	SkipReasonNoCredential           = "no-credential"          // 显式 accountId 的账号无凭据
)

// zcodeSkipMessage 是 zcode 结构化跳过的引导文案（决策 c：AI 应能解释并引导
// 主人去 Free Hub 面板手动操作）。
const zcodeSkipMessage = "zcode 每日领取需真实浏览器打开载体页完成阿里云验证，请在 Free Hub 面板手动操作"

// freeHubBalanceNote 明示两维度口径（防止 AI 把渠道级余额误读为「列出的模型
// 都可用」）。
const freeHubBalanceNote = "余额是渠道级 credit 维度；模型可用性是独立维度，用 availability_overview 查询"

// ---------------------------------------------------------------------------
// FreeHubView 本地类型（harness 不 import internal/jethub；app 层桥接转换）
// ---------------------------------------------------------------------------

// AccountView 是一个 jethub 账号的**非凭据**视图（红线 1：绝不含凭据材料）。
type AccountView struct {
	ID            string `json:"accountId"`
	Nickname      string `json:"nickname,omitempty"`
	Enabled       bool   `json:"enabled"`
	HasCredential bool   `json:"hasCredential"`
}

// ClaimMeta 是一个 jethub 渠道的 claim 能力元数据（ProviderClaimMeta 的返回）。
type ClaimMeta struct {
	Enabled            bool
	HasCredits         bool // manager ProviderMeta.HasCredits
	HasBalance         bool
	SupportsOnboarding bool // loomy/raccoon/magicrew 的一次性新人任务
	HasDailyClaim      bool // 统一分发表有 core 函数（AI 可控）
	BrowserCarrierOnly bool // zcode：claim 存在但需真实浏览器载体页
	Accounts           []AccountView
}

// BalanceGroupView 是一个归一单位分组的渠道级余额小计。
type BalanceGroupView struct {
	Unit  string  `json:"unit"`
	Total float64 `json:"total"`
}

// BalanceSummaryView 是渠道级余额聚合（复用 manager.BalanceSummary 的
// 120s/15s TTL 缓存口径）。
type BalanceSummaryView struct {
	Groups      []BalanceGroupView `json:"groups"`
	OKCount     int                `json:"okCount"`
	FailedCount int                `json:"failedCount"`
}

// BalanceView 是单账号余额读数（领后快照用）。
type BalanceView struct {
	Total        float64 `json:"total"`
	ExpiredTotal float64 `json:"expiredTotal,omitempty"`
}

// OnboardingView 是一次性新人任务的子结果（仅 includeOnboardingTasks 且渠道
// 支持时出现）。
type OnboardingView struct {
	Kind    string  `json:"kind"`
	Earned  float64 `json:"earned,omitempty"`
	Message string  `json:"message,omitempty"`
}

// ClaimOutcomeView 是一次每日 claim 的归一结果（harness 本地类型，
// 镜像 jethub.ClaimOutcome + onboarding 子结果）。
type ClaimOutcomeView struct {
	Kind        string          `json:"kind"` // claimed | already-claimed | inactive | failed
	Credit      float64         `json:"credit,omitempty"`
	Unit        string          `json:"unit,omitempty"`
	Message     string          `json:"message,omitempty"`
	CoversToday *bool           `json:"coversToday,omitempty"`
	Onboarding  *OnboardingView `json:"onboarding,omitempty"`
}

// ClaimSnapshotView 是一个账号最近一次真领到的快照（领后余额 + 增量）。
type ClaimSnapshotView struct {
	AccountID    string   `json:"accountId"`
	Provider     string   `json:"provider"`
	At           int64    `json:"at"`
	BalanceAfter *float64 `json:"balanceAfter"`
	Unit         string   `json:"unit,omitempty"`
	Delta        float64  `json:"delta,omitempty"`
	CoversToday  *bool    `json:"coversToday,omitempty"`
}

// ---------------------------------------------------------------------------
// 响应类型
// ---------------------------------------------------------------------------

// FreeHubBalanceRequest 是 freehub_balance 的入参。
type FreeHubBalanceRequest struct {
	ProviderID string `json:"providerId"`
}

// FreeHubBalanceCacheView 是余额缓存口径透明化（渠道级合计的 TTL）。
type FreeHubBalanceCacheView struct {
	TTLSuccessSec int `json:"ttlSuccessSec"`
	TTLFailureSec int `json:"ttlFailureSec"`
}

// FreeHubBalanceAggregateView 是渠道级余额聚合读数。
type FreeHubBalanceAggregateView struct {
	Groups      []BalanceGroupView `json:"groups"`
	OKCount     int                `json:"okCount"`
	FailedCount int                `json:"failedCount"`
}

// FreeHubLastClaimView 是该渠道最近一次真领到快照（跨账号取最近）。
type FreeHubLastClaimView struct {
	AccountID    string   `json:"accountId"`
	At           int64    `json:"at"`
	BalanceAfter *float64 `json:"balanceAfter"`
	Delta        float64  `json:"delta,omitempty"`
	Unit         string   `json:"unit,omitempty"`
	CoversToday  *bool    `json:"coversToday,omitempty"`
}

// FreeHubBalanceProviderView 是一个渠道的余额 + claim 能力视图。
// ⚠️ 无任何模型可用性字段（红线 2：两维度分离）。
type FreeHubBalanceProviderView struct {
	ProviderID              string                       `json:"providerId"`
	DisplayName             string                       `json:"displayName"`
	Claimable               bool                         `json:"claimable"`
	SupportsOnboardingTasks bool                         `json:"supportsOnboardingTasks,omitempty"`
	BrowserCarrierOnly      bool                         `json:"browserCarrierOnly,omitempty"`
	Balance                 *FreeHubBalanceAggregateView `json:"balance"`
	// BalanceError 仅在聚合查询失败时出现（无账号/上游失败——null balance
	// 不区分原因会误导，诚实给出原因）。
	BalanceError string                `json:"balanceError,omitempty"`
	LastClaim    *FreeHubLastClaimView `json:"lastClaim"`
	Note         string                `json:"note"`
}

// FreeHubBalanceResponse 是 freehub_balance 的响应。
type FreeHubBalanceResponse struct {
	GeneratedAt int64                        `json:"generatedAt"`
	Cache       FreeHubBalanceCacheView      `json:"cache"`
	Providers   []FreeHubBalanceProviderView `json:"providers"`
}

// FreeHubClaimRequest 是 freehub_claim 的入参。
type FreeHubClaimRequest struct {
	ProviderID             string `json:"providerId"`
	AccountID              string `json:"accountId,omitempty"`
	IncludeOnboardingTasks bool   `json:"includeOnboardingTasks,omitempty"`
	DryRun                 bool   `json:"dryRun,omitempty"`
}

// FreeHubClaimResultItem 是逐账号 claim 结果（freehub_claim 与
// freehub_claim_all 共用；claim_all 额外填 ProviderID）。
type FreeHubClaimResultItem struct {
	ProviderID string `json:"providerId,omitempty"`
	AccountID  string `json:"accountId"`
	Nickname   string `json:"nickname,omitempty"`
	// Kind: claimed | already-claimed | inactive | failed | skipped | planned。
	// skipped/planned 无 credit（planned 仅 dryRun）。
	Kind             string          `json:"kind"`
	Reason           string          `json:"reason,omitempty"` // skipped 原因
	Credit           float64         `json:"credit,omitempty"`
	Unit             string          `json:"unit,omitempty"`
	Message          string          `json:"message,omitempty"`
	CoversToday      *bool           `json:"coversToday,omitempty"`
	BalanceAfter     *float64        `json:"balanceAfter,omitempty"` // 仅 kind=claimed 且领后余额查询成功
	SnapshotRecorded bool            `json:"snapshotRecorded"`       // 快照是否落盘
	Onboarding       *OnboardingView `json:"onboarding,omitempty"`
}

// FreeHubClaimResponse 是 freehub_claim 的响应。
type FreeHubClaimResponse struct {
	ProviderID string                   `json:"providerId"`
	DryRun     bool                     `json:"dryRun"`
	Results    []FreeHubClaimResultItem `json:"results"`
	Note       string                   `json:"note,omitempty"`
}

// FreeHubClaimAllRequest 是 freehub_claim_all 的入参。
type FreeHubClaimAllRequest struct {
	DryRun                 bool `json:"dryRun,omitempty"`
	IncludeOnboardingTasks bool `json:"includeOnboardingTasks,omitempty"`
}

// FreeHubSkippedView 是渠道级结构化跳过（不是错误）。
type FreeHubSkippedView struct {
	ProviderID string `json:"providerId"`
	Reason     string `json:"reason"`
	Message    string `json:"message,omitempty"`
}

// FreeHubClaimAllSummary 是批量结果汇总（部分成功是正常态）。
type FreeHubClaimAllSummary struct {
	Planned          int  `json:"planned"`          // dryRun 计划数（真跑为 0）
	Claimed          int  `json:"claimed"`          // 本次真领到
	AlreadyClaimed   int  `json:"alreadyClaimed"`   // 今日已领（幂等）
	Inactive         int  `json:"inactive"`         // 上游判不可领
	Failed           int  `json:"failed"`           // 上游/本地失败（message 如实）
	SkippedAccounts  int  `json:"skippedAccounts"`  // 账号级跳过（预算/停用/无凭据）
	SkippedProviders int  `json:"skippedProviders"` // 渠道级跳过（能力/载体/预算/无账号）
	BudgetExhausted  bool `json:"budgetExhausted"`  // 是否触发过预算耗尽
}

// FreeHubClaimAllResponse 是 freehub_claim_all 的响应。
type FreeHubClaimAllResponse struct {
	DryRun      bool                     `json:"dryRun"`
	Results     []FreeHubClaimResultItem `json:"results"`
	Skipped     []FreeHubSkippedView     `json:"skipped"`
	Summary     FreeHubClaimAllSummary   `json:"summary"`
	GeneratedAt int64                    `json:"generatedAt"`
	DurationMs  int64                    `json:"durationMs"`
}

// ---------------------------------------------------------------------------
// 门控解析
// ---------------------------------------------------------------------------

// freeHubResolveForClaim 解析 claim 系工具的 providerId：必须是 FreeHub
// provider 且 JethubEnabled（禁用 → 503 FREEHUB_NOT_READY reason=disabled，
// 与 invoke 口径一致）。providerId 接受 jethub- 前缀与裸渠道 id 两形态
// （内部归一，P2-3）；禁用 provider 会被摘桥（移出注册表），故经 FreeHubView
// （manager 真相）区分「禁用 → 503」与「真不存在 → 404」（P2-1）。返回注册表
// provider 与 claim 元数据。
func (s *Service) freeHubResolveForClaim(providerID string) (config.Provider, ClaimMeta, *APIError) {
	if s.deps.FreeHub == nil {
		return config.Provider{}, ClaimMeta{}, NewAPIError(ErrCodeFreeHubNotReady, "free hub is not wired")
	}
	providerID = s.freeHubCanonicalProviderID(providerID)
	var p config.Provider
	found := false
	for _, cand := range s.deps.Reg.Config().Providers {
		if cand.ID == providerID {
			p = cand
			found = true
			break
		}
	}
	if !found {
		// 摘桥态（P2-1，设计 §2.3）：禁用的 provider 会被摘桥、从注册表移除，
		// 注册表查无。FreeHubView（manager 真相，摘桥态仍可用）还认得该产品——
		// 已知产品且禁用 → 503 reason=disabled（与 invoke 口径一致，AI 客户端
		// 不会把「被禁用」误读为「不存在」）；其余（未知/非 jethub）→ 404。
		if meta, ok := s.deps.FreeHub.ProviderClaimMeta(providerID); ok && !meta.Enabled {
			return config.Provider{}, ClaimMeta{}, NewAPIError(ErrCodeFreeHubNotReady,
				"jet hub provider "+providerID+" is disabled (enable it in the Free Hub panel)").
				WithDetails(map[string]any{"reason": "disabled", "providerId": providerID})
		}
		return config.Provider{}, ClaimMeta{}, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if !IsFreeHubProvider(p) {
		return config.Provider{}, ClaimMeta{}, NewAPIError(ErrCodeValidation,
			"provider "+providerID+" is not a Free Hub provider")
	}
	if !s.deps.FreeHub.JethubEnabled(p.ID) {
		return config.Provider{}, ClaimMeta{}, NewAPIError(ErrCodeFreeHubNotReady,
			"jet hub provider "+providerID+" is disabled (enable it in the Free Hub panel)").
			WithDetails(map[string]any{"reason": "disabled", "providerId": providerID})
	}
	meta, ok := s.deps.FreeHub.ProviderClaimMeta(p.ID)
	if !ok {
		return p, ClaimMeta{}, NewAPIError(ErrCodeNotFound,
			"unknown jethub product for provider "+providerID)
	}
	return p, meta, nil
}

// freeHubCanonicalProviderID 把 providerId 归一到注册表的 jethub- 前缀形
// （P2-3：前缀/裸渠道 id 两形态都接受、三工具统一口径）。无前缀时尝试前缀形
// （注册表命中，或 FreeHubView 认得该产品——含摘桥/禁用态）；否则原样返回，
// 交给后续 404/422。
func (s *Service) freeHubCanonicalProviderID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || strings.HasPrefix(id, "jethub-") {
		return id
	}
	prefixed := "jethub-" + id
	for _, cand := range s.deps.Reg.Config().Providers {
		if cand.ID == prefixed {
			return prefixed
		}
	}
	if s.deps.FreeHub != nil {
		if _, ok := s.deps.FreeHub.ProviderClaimMeta(prefixed); ok {
			return prefixed
		}
	}
	return id
}

// effectiveClaimUnit 把快照增量单位归一到展示口径（P2-2）："" 即默认积分
// （与 balance 层 normalizeUnit 同口径——同一响应里 balance.groups[].unit
// 恒为归一后的 "credit"/"token"），避免 lastClaim 与 balance 分组单位口径
// 不一致。非空单位（如 "token"）原样返回。
func effectiveClaimUnit(unit string) string {
	if strings.TrimSpace(unit) == "" {
		return "credit"
	}
	return unit
}

// effectiveCoversToday 在**视图层**把 nil 解析为 ClaimOutcome 契约的显式含义
// （coversToday 裁决续作，2026-12-21，管理员裁决 a）：nil = 属今日（契约缺省），
// 视图显式化为 true——面向 AI 消费，显式 true/false 比「字段缺失+约定」更不易
// 误读，与 unit ""→"credit" 是同一视图层归一模式（把契约缺省显式化）。
// ⚠️ 归一**仅在 harness 视图层**：jethub 存储层保持如实（nil 原样落盘、
// ClaimSnapshot 存储语义不变、各家 core claim 函数不动）；显式 false（如 qoder
// 跨天轮次）原样保留。
func effectiveCoversToday(c *bool) *bool {
	if c == nil {
		t := true
		return &t
	}
	return c
}

// freeHubEnabledProviders 返回注册表中已启用的 jethub provider（枚举门控，
// 与 freehub_list/availability_overview 同口径；禁用的不可见）。
func (s *Service) freeHubEnabledProviders() []config.Provider {
	var out []config.Provider
	for _, p := range s.deps.Reg.Config().Providers {
		if !IsFreeHubProvider(p) {
			continue
		}
		if s.deps.FreeHub != nil && !s.deps.FreeHub.JethubEnabled(p.ID) {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ---------------------------------------------------------------------------
// freehub_balance
// ---------------------------------------------------------------------------

// FreeHubBalance 实现工具 freehub_balance（只读；providerId 省略 = 全部
// 已启用且有余额数据面的渠道）。
func (s *Service) FreeHubBalance(req FreeHubBalanceRequest) (*FreeHubBalanceResponse, *APIError) {
	if s.deps.FreeHub == nil {
		return nil, NewAPIError(ErrCodeFreeHubNotReady, "free hub is not wired")
	}
	out := &FreeHubBalanceResponse{
		GeneratedAt: time.Now().UnixMilli(),
		Cache:       FreeHubBalanceCacheView{TTLSuccessSec: 120, TTLFailureSec: 15},
		Providers:   []FreeHubBalanceProviderView{},
	}
	var providers []config.Provider
	if pid := strings.TrimSpace(req.ProviderID); pid != "" {
		p, _, apiErr := s.freeHubResolveForClaim(pid)
		if apiErr != nil {
			return nil, apiErr
		}
		providers = []config.Provider{p}
	} else {
		providers = s.freeHubEnabledProviders()
	}
	for _, p := range providers {
		meta, ok := s.deps.FreeHub.ProviderClaimMeta(p.ID)
		if !ok {
			continue // 注册表残留（SyncKeys 窗口）：不可见，与枚举门控一致
		}
		if strings.TrimSpace(req.ProviderID) == "" && !meta.HasBalance {
			continue // 无余额数据面的渠道（qiniu）不可见
		}
		view := FreeHubBalanceProviderView{
			ProviderID:              p.ID,
			DisplayName:             p.Name,
			Claimable:               meta.HasCredits && (meta.HasDailyClaim || meta.BrowserCarrierOnly),
			SupportsOnboardingTasks: meta.SupportsOnboarding,
			BrowserCarrierOnly:      meta.BrowserCarrierOnly,
			Note:                    freeHubBalanceNote,
		}
		if meta.HasBalance {
			summary, err := s.deps.FreeHub.ProviderBalanceSummary(p.ID)
			if err != nil {
				view.BalanceError = err.Error()
			} else {
				view.Balance = &FreeHubBalanceAggregateView{
					Groups: summary.Groups, OKCount: summary.OKCount, FailedCount: summary.FailedCount,
				}
			}
		}
		// lastClaim：该渠道最近一次真领到快照（manager 已按 At 降序）。
		if snaps := s.deps.FreeHub.LastClaimSnapshots(p.ID); len(snaps) > 0 {
			latest := snaps[0]
			view.LastClaim = &FreeHubLastClaimView{
				AccountID: latest.AccountID, At: latest.At, BalanceAfter: latest.BalanceAfter,
				Delta: latest.Delta, Unit: effectiveClaimUnit(latest.Unit), CoversToday: effectiveCoversToday(latest.CoversToday),
			}
		}
		out.Providers = append(out.Providers, view)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// freehub_claim
// ---------------------------------------------------------------------------

// FreeHubClaim 实现工具 freehub_claim（单渠道；accountId 省略 = 该渠道全部
// 启用且有凭据账号串行）。dryRun 零上游调用。
func (s *Service) FreeHubClaim(req FreeHubClaimRequest) (*FreeHubClaimResponse, *APIError) {
	providerID := strings.TrimSpace(req.ProviderID)
	if providerID == "" {
		return nil, NewAPIError(ErrCodeValidation, "providerId is required")
	}
	p, meta, apiErr := s.freeHubResolveForClaim(providerID)
	if apiErr != nil {
		return nil, apiErr
	}
	out := &FreeHubClaimResponse{ProviderID: p.ID, DryRun: req.DryRun, Results: []FreeHubClaimResultItem{}}

	// zcode：结构化跳过（不是错误，决策 c）。
	if meta.BrowserCarrierOnly {
		out.Results = append(out.Results, FreeHubClaimResultItem{
			AccountID: "", Kind: "skipped", Reason: SkipReasonRequiresBrowserCarrier, Message: zcodeSkipMessage,
		})
		return out, nil
	}
	if !meta.HasCredits || !meta.HasDailyClaim {
		out.Results = append(out.Results, FreeHubClaimResultItem{
			AccountID: "", Kind: "skipped", Reason: SkipReasonNoClaimCapability,
			Message: "该渠道没有每日领取端点",
		})
		return out, nil
	}

	// 目标账号解析（账号级 enabled∧有凭据；显式 accountId 的不可领状态给
	// 结构化 skipped，比 4xx 更贴合「幂等批量」语义）。
	var targets []AccountView
	if accID := strings.TrimSpace(req.AccountID); accID != "" {
		var acc *AccountView
		for i := range meta.Accounts {
			if meta.Accounts[i].ID == accID {
				acc = &meta.Accounts[i]
				break
			}
		}
		if acc == nil {
			return nil, NewAPIError(ErrCodeNotFound, "account "+accID+" not found for provider "+p.ID)
		}
		if !acc.Enabled {
			out.Results = append(out.Results, freeHubSkippedAccount(*acc, SkipReasonAccountNotEnabled, "账号已停用"))
			return out, nil
		}
		if !acc.HasCredential {
			out.Results = append(out.Results, freeHubSkippedAccount(*acc, SkipReasonNoCredential, "账号无凭据（请重新登录）"))
			return out, nil
		}
		targets = append(targets, *acc)
	} else {
		for _, a := range meta.Accounts {
			if a.Enabled && a.HasCredential {
				targets = append(targets, a)
			}
		}
		if len(targets) == 0 {
			out.Note = "该渠道没有启用且有凭据的账号"
			return out, nil
		}
	}

	if req.DryRun {
		for _, a := range targets {
			out.Results = append(out.Results, FreeHubClaimResultItem{
				AccountID: a.ID, Nickname: a.Nickname, Kind: "planned",
			})
		}
		return out, nil
	}

	start := time.Now()
	var lastClaimAt time.Time
	for _, a := range targets {
		if !lastClaimAt.IsZero() {
			if d := freeHubClaimPacing - time.Since(lastClaimAt); d > 0 {
				time.Sleep(d)
			}
		}
		if time.Since(start) > freeHubClaimBudget {
			// 预算耗尽：剩余账号结构化跳过（在途/已完成的不反噬）。
			for _, rest := range remainingTargets(targets, a) {
				out.Results = append(out.Results, freeHubSkippedAccount(rest, SkipReasonBudgetExhausted, "claim 总预算耗尽"))
			}
			break
		}
		out.Results = append(out.Results, s.freeHubClaimOne(p.ID, a, req.IncludeOnboardingTasks))
		lastClaimAt = time.Now()
	}
	return out, nil
}

// remainingTargets 返回 targets 中从 from（含）起的剩余账号。
func remainingTargets(targets []AccountView, from AccountView) []AccountView {
	for i := range targets {
		if targets[i].ID == from.ID {
			return targets[i:]
		}
	}
	return nil
}

// freeHubSkippedAccount 构造账号级结构化跳过结果项。
func freeHubSkippedAccount(acc AccountView, reason, message string) FreeHubClaimResultItem {
	return FreeHubClaimResultItem{AccountID: acc.ID, Nickname: acc.Nickname, Kind: "skipped", Reason: reason, Message: message}
}

// freeHubClaimOne 执行单账号 claim + 领后余额 + 快照（freehub_claim 与
// freehub_claim_all 共用；单账号失败不阻断整体——调用方逐条收集）。
//
// 仅 kind=claimed 才查领后余额并落快照；余额查询失败降级：claim 结果仍有效，
// balanceAfter=null + snapshotRecorded=false + message 注明（不反噬领取结果）。
func (s *Service) freeHubClaimOne(providerID string, acc AccountView, includeOnboarding bool) FreeHubClaimResultItem {
	item := FreeHubClaimResultItem{AccountID: acc.ID, Nickname: acc.Nickname, Kind: "failed"}
	view, err := s.deps.FreeHub.ClaimDaily(providerID, acc.ID, includeOnboarding)
	if err != nil {
		// 诚实失败：上游/本地错误如实透传，不谎报 claimed。
		item.Message = err.Error()
		return item
	}
	item.Kind = view.Kind
	item.Credit = view.Credit
	item.Unit = view.Unit
	item.Message = view.Message
	item.CoversToday = view.CoversToday
	item.Onboarding = view.Onboarding
	if view.Kind != "claimed" {
		return item
	}
	// 领后余额：AccountBalance 是活查询（无缓存），保证是领后值。
	bal, balErr := s.deps.FreeHub.AccountBalance(providerID, acc.ID)
	if balErr != nil {
		item.Message = appendClaimNote(item.Message, "领后余额查询失败："+balErr.Error()+"（领取结果仍有效）")
		return item
	}
	balanceAfter := bal.Total
	snapErr := s.deps.FreeHub.RecordClaimSnapshot(ClaimSnapshotView{
		AccountID: acc.ID, Provider: providerID, At: time.Now().UnixMilli(),
		BalanceAfter: &balanceAfter, Unit: view.Unit, Delta: view.Credit, CoversToday: view.CoversToday,
	})
	item.BalanceAfter = &balanceAfter
	if snapErr != nil {
		item.Message = appendClaimNote(item.Message, "快照落盘失败："+snapErr.Error())
		return item
	}
	item.SnapshotRecorded = true
	return item
}

// appendClaimNote 把降级说明追加到 message（分号连接，不覆盖上游原文）。
func appendClaimNote(message, note string) string {
	if strings.TrimSpace(message) == "" {
		return note
	}
	return message + "；" + note
}

// ---------------------------------------------------------------------------
// freehub_claim_all
// ---------------------------------------------------------------------------

// FreeHubClaimAll 实现工具 freehub_claim_all（全部已启用且有 claim 能力渠道
// 批量；串行 + 账号间 ≥500ms + 总预算 120s；dryRun 零上游调用）。
//
// 遍历范围与枚举门控一致：已启用的 jethub provider；禁用渠道不可见（不进
// skipped）。无 claim 能力渠道与 zcode 列入 skipped；单账号失败不阻断；
// already-claimed 幂等。
func (s *Service) FreeHubClaimAll(req FreeHubClaimAllRequest) (*FreeHubClaimAllResponse, *APIError) {
	if s.deps.FreeHub == nil {
		return nil, NewAPIError(ErrCodeFreeHubNotReady, "free hub is not wired")
	}
	start := time.Now()
	out := &FreeHubClaimAllResponse{
		DryRun:  req.DryRun,
		Results: []FreeHubClaimResultItem{},
		Skipped: []FreeHubSkippedView{},
	}
	var lastClaimAt time.Time
	waitPacing := func() {
		if lastClaimAt.IsZero() {
			return
		}
		if d := freeHubClaimPacing - time.Since(lastClaimAt); d > 0 {
			time.Sleep(d)
		}
	}
	budgetHit := false

	for _, p := range s.freeHubEnabledProviders() {
		meta, ok := s.deps.FreeHub.ProviderClaimMeta(p.ID)
		if !ok {
			continue // 注册表残留：不可见
		}
		switch {
		case meta.BrowserCarrierOnly:
			out.Skipped = append(out.Skipped, FreeHubSkippedView{
				ProviderID: p.ID, Reason: SkipReasonRequiresBrowserCarrier, Message: zcodeSkipMessage,
			})
			continue
		case !meta.HasCredits || !meta.HasDailyClaim:
			out.Skipped = append(out.Skipped, FreeHubSkippedView{
				ProviderID: p.ID, Reason: SkipReasonNoClaimCapability,
			})
			continue
		}
		var targets []AccountView
		for _, a := range meta.Accounts {
			if a.Enabled && a.HasCredential {
				targets = append(targets, a)
			}
		}
		if len(targets) == 0 {
			out.Skipped = append(out.Skipped, FreeHubSkippedView{
				ProviderID: p.ID, Reason: SkipReasonNoEnabledAccount,
			})
			continue
		}
		if req.DryRun {
			// dryRun：只出计划，零上游调用、零限速、不受预算约束。
			for _, a := range targets {
				out.Results = append(out.Results, FreeHubClaimResultItem{
					ProviderID: p.ID, AccountID: a.ID, Nickname: a.Nickname, Kind: "planned",
				})
			}
			continue
		}
		if time.Since(start) > freeHubClaimBudget {
			out.Skipped = append(out.Skipped, FreeHubSkippedView{
				ProviderID: p.ID, Reason: SkipReasonBudgetExhausted,
			})
			budgetHit = true
			continue
		}
		for _, a := range targets {
			waitPacing()
			if time.Since(start) > freeHubClaimBudget {
				// 预算在渠道中途耗尽：该渠道剩余账号逐条跳过（账号信息
				// 比渠道级一条更诚实）。
				for _, rest := range remainingTargets(targets, a) {
					item := freeHubSkippedAccount(rest, SkipReasonBudgetExhausted, "claim 总预算耗尽")
					item.ProviderID = p.ID
					out.Results = append(out.Results, item)
				}
				budgetHit = true
				break
			}
			item := s.freeHubClaimOne(p.ID, a, req.IncludeOnboardingTasks)
			item.ProviderID = p.ID
			out.Results = append(out.Results, item)
			lastClaimAt = time.Now()
		}
	}

	out.Summary = summarizeClaimAll(out.Results, out.Skipped, budgetHit)
	out.GeneratedAt = time.Now().UnixMilli()
	out.DurationMs = time.Since(start).Milliseconds()
	return out, nil
}

// summarizeClaimAll 按 results/skipped 汇总（部分成功是正常态：顶层 error
// 只用于协议/门控错误）。
func summarizeClaimAll(results []FreeHubClaimResultItem, skipped []FreeHubSkippedView, budgetHit bool) FreeHubClaimAllSummary {
	sum := FreeHubClaimAllSummary{SkippedProviders: len(skipped), BudgetExhausted: budgetHit}
	for _, r := range results {
		switch r.Kind {
		case "planned":
			sum.Planned++
		case "claimed":
			sum.Claimed++
		case "already-claimed":
			sum.AlreadyClaimed++
		case "inactive":
			sum.Inactive++
		case "failed":
			sum.Failed++
		case "skipped":
			sum.SkippedAccounts++
		}
	}
	return sum
}
