package jethub

// ModelScope 每日魔粒签到（对齐 ref src/modelscope-checkin.ts，R12）。
//
// 流程：
//   1. GET {siteBase}/openapi/v1/magicubes/transactions?page_number=1&page_size=50 读取当日 EARN 流水；
//   2. 若当日未命中 daily_active / aliyun_bindlogin 发放记录，调 GET {siteBase}/api/v1/users/login/info
//      触发服务端每日登录魔粒发放，再重读流水按差额算本次领到额度；
//   3. ⚠️ 双头并给（Authorization: Bearer ms-... + cookie: m_session_id=ms-...）；
//   4. ⚠️ HTML 优先拦截（排在 401/403 之前）：SPA 登录失效可能回 200 + text/html；
//   5. ⚠️ rule_key 过白名单正则 `^[a-z][a-z0-9_]{0,39}$` 后才能进可见文案（防回显 Key）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var (
	modelscopeRuleKeyRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	modelscopeDailyRules  = map[string]bool{"daily_active": true, "aliyun_bindlogin": true}
	modelscopeLocalTimeRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})(\.\d+)?$`)
)

type modelscopeTxRecord struct {
	Type        string
	RuleKey     string
	TotalAmount float64
	CreatedMs   int64
	ExpireMs    int64
}

func modelscopeUtc8Date(ms int64) string {
	loc := time.FixedZone("UTC+8", 8*3600)
	return time.UnixMilli(ms).In(loc).Format("2006-01-02")
}

func modelscopeParseTimestamp(raw any) (int64, bool) {
	switch v := raw.(type) {
	case float64:
		if v <= 0 {
			return 0, false
		}
		if v > 1e12 {
			return int64(v), true
		}
		return int64(v * 1000), true
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false
		}
		if m := modelscopeLocalTimeRe.FindStringSubmatch(s); m != nil {
			iso := m[1] + "T" + m[2] + m[3] + "+08:00"
			if t, err := time.Parse(time.RFC3339Nano, iso); err == nil {
				ms := t.UnixMilli()
				if modelscopeUtc8Date(ms) == m[1] {
					return ms, true
				}
			}
			return 0, false
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

func (m *Manager) readModelscopeWeb(ctx context.Context, path, apiKey, region string) (map[string]any, error) {
	site := modelscopeSiteOf(region)
	apiKey = strings.TrimSpace(apiKey)
	if !strings.HasPrefix(apiKey, "ms-") || len(apiKey) < 16 {
		return nil, errors.New("没有可用的魔搭访问令牌")
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, site.SiteBase+path, nil)
	if err != nil {
		return nil, err
	}
	// 双认证头并给（ref modelscope-checkin.ts PR #83 正向审计 P1-1）
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Cookie", "m_session_id="+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", site.SiteBase+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/140.0.0.0 Safari/537.36")

	// 禁止自动跟随重定向（302 跳登录页直接视为登录态失效）
	baseClient := m.httpClient("modelscope")
	noRedir := &http.Client{
		Transport: baseClient.Transport,
		Timeout:   baseClient.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := noRedir.Do(req)
	if err != nil {
		return nil, fmt.Errorf("魔搭网络请求失败：%w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, errors.New("魔搭重定向到登录页 —— 登录态可能已失效，请重新粘贴访问令牌")
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return nil, errors.New("魔搭返回了网页而不是接口数据 —— 登录态可能已失效，请重新粘贴访问令牌")
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errors.New("魔搭登录态无效，请检查访问令牌")
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, errors.New("魔搭拒绝了请求，请到官网检查账号状态")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("魔搭请求失败（HTTP %d）", resp.StatusCode)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("魔搭响应不是 JSON（HTTP %d）", resp.StatusCode)
	}
	success := false
	if v, ok := doc["success"].(bool); ok {
		success = v
	} else if v, ok := doc["Success"].(bool); ok {
		success = v
	} else if fmt.Sprintf("%v", doc["code"]) == "200" || fmt.Sprintf("%v", doc["Code"]) == "200" {
		success = true
	}
	if !success {
		return nil, errors.New("魔搭未确认请求成功，请到官网检查账号状态")
	}
	if d, ok := doc["data"].(map[string]any); ok {
		return d, nil
	}
	if d, ok := doc["Data"].(map[string]any); ok {
		return d, nil
	}
	return map[string]any{}, nil
}

func modelscopeExtractTodayDailyEarns(data map[string]any, today string, nowMs int64) (float64, []string, error) {
	records, _ := data["records"].([]any)
	var sum float64
	var otherRules []string
	seenRule := map[string]bool{}
	for _, item := range records {
		rec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ := strings.ToUpper(strings.TrimSpace(fmt.Sprintf("%v", rec["type"])))
		if typ != "EARN" {
			continue
		}
		amt := looseAmount(rec["total_amount"])
		if amt == nil {
			continue
		}
		if *amt < 0 {
			return 0, nil, errors.New("魔搭返回了负金额发放记录（上游数据异常）")
		}
		ts, ok := modelscopeParseTimestamp(rec["gmt_created"])
		if !ok || ts > nowMs+5*60*1000 {
			continue // 双边界丢弃非法或未来日期
		}
		if modelscopeUtc8Date(ts) != today {
			continue
		}
		rk := strings.TrimSpace(fmt.Sprintf("%v", rec["rule_key"]))
		if modelscopeDailyRules[rk] {
			sum += *amt
		} else if modelscopeRuleKeyRe.MatchString(rk) && !seenRule[rk] {
			seenRule[rk] = true
			otherRules = append(otherRules, rk)
		}
	}
	return roundCredits(sum), otherRules, nil
}

// ClaimModelscopeDaily 领取魔搭每日登录魔粒（对齐 ref src/modelscope-checkin.ts）。
func (m *Manager) ClaimModelscopeDaily(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	cred, err := m.modelscopeCredentialFor(accountID)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	nowMs := nowMillis()
	today := modelscopeUtc8Date(nowMs)
	txPath := "/openapi/v1/magicubes/transactions?page_number=1&page_size=50"

	beforeData, err := m.readModelscopeWeb(ctx, txPath, cred.AccessToken, cred.Region)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	beforeSum, _, err := modelscopeExtractTodayDailyEarns(beforeData, today, nowMs)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	if beforeSum > 0 {
		return &ClaimOutcome{
			Kind:    "already-claimed",
			Credit:  beforeSum,
			Message: fmt.Sprintf("今日已领取 %.0f 魔粒", beforeSum),
		}, nil
	}
	// 触发登录态活跃事件发放每日魔粒
	if _, err := m.readModelscopeWeb(ctx, "/api/v1/users/login/info", cred.AccessToken, cred.Region); err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	afterData, err := m.readModelscopeWeb(ctx, txPath, cred.AccessToken, cred.Region)
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	afterSum, otherRules, err := modelscopeExtractTodayDailyEarns(afterData, today, nowMillis())
	if err != nil {
		return &ClaimOutcome{Kind: "failed", Message: err.Error()}, nil
	}
	if delta := roundCredits(afterSum - beforeSum); delta > 0 {
		return &ClaimOutcome{
			Kind:    "claimed",
			Credit:  delta,
			Message: fmt.Sprintf("签到成功，获得 %.0f 魔粒", delta),
		}, nil
	}
	msg := "登录请求成功，但今日发放记录暂未新增魔粒"
	if len(otherRules) > 0 {
		msg += "（今日其他发放规则：" + strings.Join(otherRules, ", ") + "）"
	}
	return &ClaimOutcome{Kind: "inactive", Message: msg}, nil
}
