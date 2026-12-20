package jethub

// QuWork 积分查询（ref qurwork-credits.ts buildQurworkBalance +
// qurwork.ts parseQurworkSelf）。
//
// 端点：`GET {accountBase}/api/user/self`（Bearer llm_token）。响应形状：
// `{data:{id, display_name, phone, activated, points_entitlement:{
// total_points, limited_points, permanent_points,
// active_subscription:{plan_name, total_points, used_points, remaining_points, expires_at}}}}`。
//
// 分桶纪律（上游同款）：订阅积分 / 长期积分 / 临时积分各成一包；总额 =
// total_points，缺省 = 三桶之和。remaining <= 0 的包不进列表。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// QurworkBalance 查询账号积分余额。
func (m *Manager) QurworkBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, err := m.qurworkCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	tctx, cancel := context.WithTimeout(ctx, qurworkRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, qurworkSelfURL(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cred.LLMToken)
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpClient("qurwork").Do(req)
	if err != nil {
		return nil, fmt.Errorf("qurwork: 积分查询网络失败：%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 失败如实透出真实原因（d82e01ce 同款：不用「查询失败」四个字糊弄）。
		return nil, fmt.Errorf("qurwork: 积分查询失败（HTTP %d）：%s", resp.StatusCode, qurworkErrorText(raw))
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("qurwork: 积分响应不是 JSON（HTTP %d）：%s", resp.StatusCode, qurworkErrorText(raw))
	}
	balance := buildQurworkBalance(payload)
	if balance == nil {
		return nil, fmt.Errorf("qurwork: 积分响应缺少 points_entitlement（账号可能未激活）")
	}
	return balance, nil
}

// qurworkErrorText 从错误响应体提取可读文案（透出真实原因）。
func qurworkErrorText(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "响应为空"
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err == nil {
		for _, key := range []string{"message", "msg", "error"} {
			if s, ok := payload[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	if len(text) > 160 {
		text = text[:160]
	}
	return text
}

// qurworkSelfInfo parseQurworkSelf 的本地形状（只列读到的字段）。
type qurworkSelfInfo struct {
	TotalPoints     *float64
	LimitedPoints   *float64
	PermanentPoints *float64
	Subscription    *qurworkSubscription
}

type qurworkSubscription struct {
	PlanName        string
	TotalPoints     *float64
	UsedPoints      *float64
	RemainingPoints *float64
	ExpiresAt       string
}

// buildQurworkBalance 解析 /api/user/self 响应 → CreditBalance。
// 四个桶全缺 ⇒ nil（「查不到」与「余额为 0」分开，不把网络/形状故障显示成 0）。
func buildQurworkBalance(body map[string]any) *CreditBalance {
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil
	}
	entitlement, ok := data["points_entitlement"].(map[string]any)
	if !ok {
		return nil
	}
	info := &qurworkSelfInfo{
		TotalPoints:     qurworkReadNumber(entitlement["total_points"]),
		LimitedPoints:   qurworkReadNumber(entitlement["limited_points"]),
		PermanentPoints: qurworkReadNumber(entitlement["permanent_points"]),
	}
	if sub, ok := entitlement["active_subscription"].(map[string]any); ok {
		info.Subscription = &qurworkSubscription{
			PlanName:        qurworkTrimmedString(sub["plan_name"]),
			TotalPoints:     qurworkReadNumber(sub["total_points"]),
			UsedPoints:      qurworkReadNumber(sub["used_points"]),
			RemainingPoints: qurworkReadNumber(sub["remaining_points"]),
			ExpiresAt:       qurworkTrimmedString(sub["expires_at"]),
		}
	}
	if info.TotalPoints == nil && info.PermanentPoints == nil && info.LimitedPoints == nil && info.Subscription == nil {
		return nil
	}

	permanent := 0.0
	if info.PermanentPoints != nil {
		permanent = *info.PermanentPoints
	}
	limited := 0.0
	if info.LimitedPoints != nil {
		limited = *info.LimitedPoints
	}
	subscriptionRemaining := 0.0
	if info.Subscription != nil && info.Subscription.RemainingPoints != nil {
		subscriptionRemaining = *info.Subscription.RemainingPoints
	}
	total := info.TotalPoints
	if total == nil {
		sum := permanent + limited + subscriptionRemaining
		total = &sum
	}

	out := &CreditBalance{Total: roundQurworkCredits(*total), IsCredit: true}
	push := func(pkg CreditPackage) {
		if pkg.Remaining <= 0 {
			return
		}
		out.Packages = append(out.Packages, pkg)
	}
	if info.Subscription != nil && subscriptionRemaining > 0 {
		pkg := CreditPackage{
			Name:      "QuWork 订阅积分",
			Unit:      "积分",
			Remaining: roundQurworkCredits(subscriptionRemaining),
			Active:    true,
		}
		if info.Subscription.PlanName != "" {
			pkg.Name = "QuWork " + info.Subscription.PlanName
		}
		if info.Subscription.TotalPoints != nil {
			pkg.Total = roundQurworkCredits(*info.Subscription.TotalPoints)
		} else {
			pkg.Total = pkg.Remaining
		}
		if info.Subscription.UsedPoints != nil {
			pkg.Used = roundQurworkCredits(*info.Subscription.UsedPoints)
		}
		pkg.CycleEndTime = info.Subscription.ExpiresAt
		push(pkg)
	}
	if permanent > 0 {
		push(CreditPackage{Name: "QuWork 长期积分", Unit: "积分", Remaining: roundQurworkCredits(permanent), Total: roundQurworkCredits(permanent), Active: true})
	}
	if limited > 0 {
		push(CreditPackage{Name: "QuWork 临时积分", Unit: "积分", Remaining: roundQurworkCredits(limited), Total: roundQurworkCredits(limited), Active: true})
	}
	return out
}

// qurworkReadNumber 有限数（数字或数字串）；其它 nil。
func qurworkReadNumber(v any) *float64 {
	switch x := v.(type) {
	case float64:
		if x != x {
			return nil
		}
		return &x
	case int:
		f := float64(x)
		return &f
	case int64:
		f := float64(x)
		return &f
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		var parsed float64
		if _, err := fmt.Sscanf(s, "%g", &parsed); err != nil || parsed != parsed {
			return nil
		}
		return &parsed
	}
	return nil
}

func qurworkTrimmedString(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// roundQurworkCredits 两位小数（上游 roundCredits 同款）。
func roundQurworkCredits(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}
