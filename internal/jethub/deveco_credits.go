package jethub

// DevEco 积分/配额查询（ref deveco-credits.ts）。
//
// 两级端点（第一方客户端同款）：
//   ① POST /codeGenie/credit/query → {code:200, data:{availableCredit,
//      totalUsedCredit, totalGrantedCredit}}（内置积分）；
//   ② 积分不可用（404/501/409/特定 401）时回退 POST /sse/codeGenie/queryUsageQuota
//      → {windows:[{name,used,total,nextResetTime}]}（旧 token 配额窗口）。
//      ⚠️ 配额端点在 /sse/ 网关下：**必带 Chat-Id**（缺它回 HTTP 400
//      "SSE request missing header:Chat-Id"）。
//
// 回退判据（shouldFallbackToQuota 同款）：404/501/409 一律回退；200 + 业务码
// 409 回退；401 且（无业务码或业务码 124002）回退。业务码逐个数字/字符串都认，
// 不做数字强转——假命中会把 5xx 故障藏进回退。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const devecoCreditsTimeout = 15 * time.Second

// DevecoBalance 查询账号的积分余额（积分优先，配额窗口回退）。
func (m *Manager) DevecoBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, err := m.devecoCredentialFor(accountID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cred.AccessToken) == "" {
		return nil, fmt.Errorf("deveco: 凭据缺少 access_token，请重新登录账号 %s", accountID)
	}

	// ① 积分查询。
	creditStatus, creditBody, creditErr := m.devecoPostJSON(ctx, devecoAPIBase+devecoCreditQueryPath, cred, nil)
	if creditErr != nil {
		return nil, fmt.Errorf("deveco: 积分查询网络失败：%v", creditErr)
	}
	if !devecoShouldFallbackToQuota(creditStatus, creditBody) {
		balance := devecoParseCreditBalance(creditBody)
		if balance == nil {
			return nil, fmt.Errorf("deveco: 积分响应无效（HTTP %d）：%s", creditStatus, devecoBodyErrorText(creditBody))
		}
		return balance, nil
	}

	// ② 配额窗口回退（/sse/ 网关下必带 Chat-Id）。
	quotaStatus, quotaBody, quotaErr := m.devecoPostJSON(ctx, devecoAPIBase+devecoUsageQuotaPath, cred, map[string]string{
		"Chat-Id": devecoNewChatID(),
	})
	if quotaErr != nil {
		return nil, fmt.Errorf("deveco: 配额查询网络失败：%v", quotaErr)
	}
	if quotaStatus < 200 || quotaStatus >= 300 {
		return nil, fmt.Errorf("deveco: 积分不可用（HTTP %d），配额查询也失败（HTTP %d）：%s",
			creditStatus, quotaStatus, devecoBodyErrorText(quotaBody))
	}
	balance := devecoParseQuotaBalance(quotaBody)
	if balance == nil {
		return nil, fmt.Errorf("deveco: 积分不可用（HTTP %d），配额响应无效", creditStatus)
	}
	return balance, nil
}

// devecoPostJSON POST 一个 JSON 请求（devecoAuthHeaders + 可选附加头），返回
// 状态码与解析后的 body（解析失败 = nil，不抛——错误形态交给调用方判）。
func (m *Manager) devecoPostJSON(ctx context.Context, url string, cred *DevecoCredential, extra map[string]string) (int, map[string]any, error) {
	tctx, cancel := context.WithTimeout(ctx, devecoCreditsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, url, strReader("{}"))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range devecoAuthHeaders(cred) {
		req.Header.Set(k, v)
	}
	// 积分端点的实测头形态：lang=cn + charset 后缀的 Content-Type。
	req.Header.Set("lang", "cn")
	req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("deveco").Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return resp.StatusCode, nil, nil
	}
	return resp.StatusCode, payload, nil
}

// devecoShouldFallbackToQuota 积分查询是否应回退到配额窗口（上游同款判据）。
func devecoShouldFallbackToQuota(status int, body map[string]any) bool {
	if status == http.StatusNotFound || status == http.StatusNotImplemented || status == http.StatusConflict {
		return true
	}
	code := devecoReadUpstreamCode(body)
	codeIs := func(expected string) bool { return code != "" && code == expected }
	if status == http.StatusOK && codeIs("409") {
		return true
	}
	if status == http.StatusUnauthorized {
		return code == "" || codeIs("124002")
	}
	return false
}

// devecoReadUpstreamCode 读业务码（数字/字符串都认；不做数字强转）。
func devecoReadUpstreamCode(body map[string]any) string {
	if body == nil {
		return ""
	}
	switch v := body["code"].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strings.TrimSuffix(strings.TrimSuffix(jsonNumberStr(v), ".0"), ".")
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	}
	return ""
}

// devecoParseCreditBalance 解析积分响应 → CreditBalance（积分单位）。
func devecoParseCreditBalance(body map[string]any) *CreditBalance {
	if body == nil {
		return nil
	}
	if code := devecoReadUpstreamCode(body); code != "" && code != "200" {
		return nil
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		return nil
	}
	available := devecoFiniteAmount(data["availableCredit"])
	if available == nil {
		return nil
	}
	pkg := CreditPackage{
		Name:      "DevEco 内置积分",
		Remaining: *available,
		Active:    true,
	}
	if granted := devecoFiniteAmount(data["totalGrantedCredit"]); granted != nil && *granted >= *available {
		pkg.Total = *granted
	}
	if used := devecoFiniteAmount(data["totalUsedCredit"]); used != nil {
		pkg.Used = *used
	}
	return &CreditBalance{
		Total:    *available,
		Packages: []CreditPackage{pkg},
		IsCredit: true,
	}
}

// devecoParseQuotaBalance 解析配额窗口响应 → CreditBalance（token 单位）。
// 各窗口是同一消耗的不同粒度计数：取**最宽窗口**做总数，避免把多个窗口相加
// 成数倍配额（上游同款）。
func devecoParseQuotaBalance(body map[string]any) *CreditBalance {
	if body == nil {
		return nil
	}
	windowsRaw, ok := body["windows"].([]any)
	if !ok || len(windowsRaw) == 0 {
		return nil
	}
	out := &CreditBalance{Packages: []CreditPackage{}}
	var widestRemaining, widestTotal float64
	found := false
	for _, item := range windowsRaw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := devecoTrimmedString(entry["name"])
		used := devecoFiniteAmount(entry["used"])
		total := devecoFiniteAmount(entry["total"])
		if used == nil || total == nil {
			continue
		}
		remaining := *total - *used
		pkg := CreditPackage{
			Name:      name + " Token 配额",
			Unit:      "token",
			Remaining: remaining,
			Total:     *total,
			Used:      *used,
			Active:    true,
		}
		if reset := devecoTrimmedString(entry["nextResetTime"]); reset != "" {
			pkg.CycleEndTime = reset
		}
		out.Packages = append(out.Packages, pkg)
		if !found || *total > widestTotal {
			widestTotal = *total
			widestRemaining = remaining
			found = true
		}
	}
	if !found {
		return nil
	}
	out.Total = widestRemaining
	return out
}

// devecoFiniteAmount 非负有限数（数字或纯数字串）；其它 nil。
func devecoFiniteAmount(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		var parsed float64
		if _, err := fmt.Sscanf(s, "%g", &parsed); err != nil {
			return nil
		}
		f = parsed
	default:
		return nil
	}
	if f != f || f < 0 { // NaN 或负数
		return nil
	}
	return &f
}

// devecoBodyErrorText 从响应体提取可读错误文案（错误透出用，d82e01ce 同款：
// 透出真实原因而不是「查询失败」四个字）。
func devecoBodyErrorText(body map[string]any) string {
	if body == nil {
		return "响应为空"
	}
	if e := devecoNormalizeError(body, 0); e != nil && e.Message != "" {
		return e.Message
	}
	if msg := devecoTrimmedString(body["message"]); msg != "" {
		return msg
	}
	if msg := devecoTrimmedString(body["errorMsg"]); msg != "" {
		return msg
	}
	return "响应不含错误详情"
}
