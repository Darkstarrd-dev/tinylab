package jethub

// 统一 claim 分发入口（harness claim/credit 轮）：provider → 各家 core claim
// 函数。web 面板的 per-provider handler 直调各自 core 函数（行为不变），
// harness 路径经本入口——两边最终调用**同一套 core 函数**，从而继承：
// already-claimed 各家判定、trae 9074 设备代次轮换、baizhi/monkeycode 本地
// Cap PoW、minimax timezone_id、autoclaw 签到前 refresh 前置（core 内部）、
// 以及调用方的余额缓存失效副作用。
//
// zcode 是**唯一** AI 不可控的 claim：每 plan 强制阿里云 captcha，只能真实
// 浏览器加载本地载体页产出（jethub/zcode_captcha.go）。它不在分发表里；
// ClaimCapabilityOf 单独给出 "browser-carrier" 分类，调用方（harness 工具面）
// 据此产出结构化 skipped（reason=requiresBrowserCarrier）并引导面板手动操作。

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Claim 能力分类（ClaimCapabilityOf 的返回值）。
const (
	// ClaimCapabilityDaily：存在 core 每日 claim 函数，AI 可控。
	ClaimCapabilityDaily = "daily"
	// ClaimCapabilityBrowserCarrier：claim 路由存在但需真实浏览器载体页
	// （zcode 的阿里云 captcha）——AI 面只能结构化跳过。
	ClaimCapabilityBrowserCarrier = "browser-carrier"
	// ClaimCapabilityNone：无每日 claim 端点（cline/opencode/deveco/
	// qurwork/accio/qiniu——原因注释见 defaultProviders 与 inventory 报告）。
	ClaimCapabilityNone = "none"
)

// dailyClaimFunc 把一个账号的每日 claim 分发到该渠道的 core 函数。
// timezoneID 仅 minimax 族消费（其余忽略）；"" 经 MinimaxTimezoneID 回落
// "UTC"——与 web 面板行为一致（前端从不上送 timezoneId）。
type dailyClaimFunc func(ctx context.Context, m *Manager, accountID, timezoneID string) (*ClaimOutcome, error)

// dailyClaimDispatch 是 provider → core 每日 claim 函数分发表（21 家；
// zcode 见 ClaimCapabilityOf 的 browser-carrier 分类）。**新增渠道的 claim
// 路由时同步本表**——harness 工具面的可 claim 判据以本表为准。
var dailyClaimDispatch = map[string]dailyClaimFunc{
	"autoclaw": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimAutoclawDaily(ctx, id)
	},
	"autoclawintl": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimAutoclawDaily(ctx, id)
	},
	"baizhi": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimBaizhiDaily(ctx, id)
	},
	"buddy": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimBuddyDaily(ctx, "buddy", id)
	},
	"workbuddy": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimBuddyDaily(ctx, "workbuddy", id)
	},
	"codearts": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimCodeArtsDaily(ctx, id)
	},
	"codely": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimCodelyDailyCheckIn(ctx, id)
	},
	"lobsterai": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimLobsteraiDaily(ctx, id)
	},
	"loomy": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimLoomyDaily(ctx, id)
	},
	"magicrew": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimMagicrewDaily(ctx, id)
	},
	"magicrewintl": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimMagicrewDaily(ctx, id)
	},
	"minimax": func(ctx context.Context, m *Manager, id, tz string) (*ClaimOutcome, error) {
		return m.ClaimMinimaxDaily(ctx, id, tz)
	},
	"minimaxintl": func(ctx context.Context, m *Manager, id, tz string) (*ClaimOutcome, error) {
		return m.ClaimMinimaxDaily(ctx, id, tz)
	},
	"modelscope": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimModelscopeDaily(ctx, id)
	},
	"monkeycode": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimMonkeycodeDaily(ctx, id)
	},
	"monkeycodeintl": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimMonkeycodeDaily(ctx, id)
	},
	"officeace": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		out, err := m.OfficeaceClaimDaily(ctx, id)
		return &out, err
	},
	"qoder": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimQoderDailyCheckin(ctx, "qoder", id)
	},
	"qodercn": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimQoderDailyCheckin(ctx, "qodercn", id)
	},
	"raccoon": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimRaccoonDaily(ctx, id)
	},
	"trae": func(ctx context.Context, m *Manager, id, _ string) (*ClaimOutcome, error) {
		return m.ClaimTraeDaily(ctx, id)
	},
}

// ClaimCapabilityOf 分类一个渠道的每日 claim AI 可控性（见常量注释）。
func ClaimCapabilityOf(provider string) string {
	if _, ok := dailyClaimDispatch[provider]; ok {
		return ClaimCapabilityDaily
	}
	if provider == "zcode" {
		return ClaimCapabilityBrowserCarrier
	}
	return ClaimCapabilityNone
}

// ErrClaimRequiresBrowserCarrier 标记「claim 存在但需真实浏览器载体页」
// （zcode）。分发表对 zcode 账号返回本哨兵；正常调用方应先经
// ClaimCapabilityOf 预判并产出结构化 skipped，本哨兵是分发层的兜底语义。
var ErrClaimRequiresBrowserCarrier = errors.New("jethub: claim requires a real browser carrier page (open the Free Hub panel)")

// ClaimDailyForAccount 统一每日 claim 分发入口：解析账号 → 查分发表 → 调
// 该渠道 core claim 函数。账号不存在返回 ErrNotFound；渠道无 claim 端点 /
// 需浏览器载体分别返回描述性错误 / ErrClaimRequiresBrowserCarrier。
//
// ⚠️ 本函数**不**做余额缓存失效（那是调用方职责：web 经
// writeClaimOutcome→claimBalanceRefresh，harness 桥接在 ClaimDaily 里做）——
// 保持分发层与副作用解耦，与 web handler 的现有分层一致。
func (m *Manager) ClaimDailyForAccount(ctx context.Context, accountID, timezoneID string) (*ClaimOutcome, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return nil, ErrNotFound
	}
	fn, ok := dailyClaimDispatch[acc.Provider]
	if !ok {
		if ClaimCapabilityOf(acc.Provider) == ClaimCapabilityBrowserCarrier {
			return nil, ErrClaimRequiresBrowserCarrier
		}
		return nil, fmt.Errorf("jethub: provider %s has no daily claim endpoint", acc.Provider)
	}
	return fn(ctx, m, accountID, timezoneID)
}

// ---------------------------------------------------------------------------
// 一次性 onboarding/benefit 任务（opt-in；harness 面 includeOnboardingTasks）
// ---------------------------------------------------------------------------

// onboardingTaskProviders 镜像 api 层 register.go 的同名集合（ref
// CREDITS_CAPABILITIES.onboardingTasks）：**一次性**奖励渠道。两处各自独立
// 维护（api 层供面板渲染，本处供 harness 分发）；jethub 包内有守卫测试钉住
// 集合一致。
var onboardingTaskProviders = map[string]bool{
	"loomy": true, "raccoon": true, "magicrew": true,
}

// SupportsOnboardingTasks 报告渠道是否有一一次性新人任务端点。
func SupportsOnboardingTasks(provider string) bool {
	return onboardingTaskProviders[provider]
}

// ClaimOnboardingForAccount 分发一次性 onboarding claim 并把三家的异构响应
// 归一为 ClaimOutcome（诚实透传：magicrew 的 first_ai_work 上游判人工，
// core 自动进 manualRequired 不代领；loomy/raccoon 已领时 already-claimed）。
// 无 onboarding 端点的渠道返回描述性错误。
func (m *Manager) ClaimOnboardingForAccount(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return nil, ErrNotFound
	}
	switch acc.Provider {
	case "loomy":
		claimed, skipped, earned, _, err := m.ClaimLoomyOnboarding(ctx, accountID)
		if err != nil {
			return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
		}
		if earned > 0 {
			return &ClaimOutcome{
				Kind: "claimed", Credit: roundCredits(earned), Unit: "credit",
				Message: fmt.Sprintf("新人任务：完成 %d 项，跳过 %d 项，获得 %.2f 积分", len(claimed), len(skipped), earned),
			}, nil
		}
		return &ClaimOutcome{
			Kind:    "already-claimed",
			Message: fmt.Sprintf("新人任务已全部完成（%d 项已完成，%d 项跳过）", len(claimed), len(skipped)),
		}, nil
	case "raccoon":
		out, err := m.ClaimRaccoonOnboarding(ctx, accountID)
		if err != nil {
			return nil, err
		}
		if out == nil {
			// web 端同形约定：nil outcome = 未开通/已领取（claimed 为空）。
			return &ClaimOutcome{Kind: "already-claimed", Message: "登录奖励未开通或已领取"}, nil
		}
		return out, nil
	case "magicrew":
		return m.claimMagicrewOnboardingNormalized(ctx, accountID)
	default:
		return nil, fmt.Errorf("jethub: provider %s has no onboarding tasks", acc.Provider)
	}
}

// claimMagicrewOnboardingNormalized 把 ClaimMagicrewOnboarding 的
// map 响应归一为 ClaimOutcome：真领到（claimed>0 ∨ earned>0）才 claimed；
// 无任务 → inactive（透传 core message）；其余 → already-claimed。
// manualRequired（first_ai_work 人工任务）与部分失败如实写进 message。
func (m *Manager) claimMagicrewOnboardingNormalized(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	result, err := m.ClaimMagicrewOnboarding(ctx, accountID)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	claimedN, _ := result["claimed"].(int)
	skippedN, _ := result["skipped"].(int)
	totalN, _ := result["total"].(int)
	earned, _ := result["earned"].(float64)
	manual, _ := result["manualRequired"].([]string)
	errs, _ := result["errors"].([]string)
	msg, _ := result["message"].(string)

	note := ""
	if len(manual) > 0 {
		note += "；" + strings.Join(manual, "、") + " 需人工完成"
	}
	if len(errs) > 0 {
		note += "；部分失败：" + strings.Join(errs, "；")
	}
	if totalN == 0 {
		if msg == "" {
			msg = "当前账号无可用新手引导任务"
		}
		return &ClaimOutcome{Kind: "inactive", Message: msg}, nil
	}
	if claimedN > 0 || earned > 0 {
		return &ClaimOutcome{
			Kind: "claimed", Credit: roundCredits(earned), Unit: "credit",
			Message: fmt.Sprintf("新手引导任务：领取 %d 项，跳过 %d 项，获得 %.2f 积分%s", claimedN, skippedN, earned, note),
		}, nil
	}
	return &ClaimOutcome{
		Kind:    "already-claimed",
		Message: fmt.Sprintf("新手引导任务：共 %d 项均已完成%s", totalN, note),
	}, nil
}
