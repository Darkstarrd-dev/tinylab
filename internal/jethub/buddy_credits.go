package jethub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Buddy credits (ref credits.ts & workbuddy-intl-activity.ts): check-in status / daily claim / balance.
// All three endpoints are POST-with-empty-body on the product endpoint with
// the checkin header family.
const (
	buddyCheckinStatusPath = "/v2/billing/meter/checkin-activity-status"
	buddyDailyCheckinPath  = "/v2/billing/meter/daily-checkin"
	buddyUserResourcePath  = "/v2/billing/meter/get-user-resource"

	// WorkBuddy 国际版每日活跃上报与连登天数回读端点（ref workbuddy-intl-activity.ts）。
	workbuddyIntlReportPath  = "/v2/report"
	workbuddyIntlStreakPath  = "/activity/growth/streak"
	workbuddyIntlReqTimeout  = 15 * time.Second
	workbuddyIntlTotalBudget = 45 * time.Second

	buddyCodeAlreadyClaimed         = 10001
	buddyCodeAlreadyClaimedAlt      = 1001
	buddyCodeNoQualification        = 1002
	buddyCodeActivityEnded          = 1003
	buddyCodeIntlActivityNotStarted = 41000
	buddyCodeIntlTaskUnavailable    = 40901
	buddyPackageStatusExpired       = 3
)

// buddyAlreadyClaimedTextRes 是未知业务码上「今天已签到」的整句锚定兜底正则（对齐 ref credits.ts），
// 绝不用宽子串，避免把「今日已签到记录写入失败」等真实失败误翻成 already-claimed。
var buddyAlreadyClaimedTextRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(今天|今日)?已(经)?签到(过|了|过了|过的)?[。.!！]?$`),
	regexp.MustCompile(`(?i)^(今天|今日)?已(经)?领取(过|了|过了|过的)?[。.!！]?$`),
	regexp.MustCompile(`(?i)^already (checked in|claimed)( today)?[.!]?$`),
}

// buddyCheckinHeaders builds the checkin/balance request headers. X-Domain
// takes the PRODUCT value first (credential.domain is a stale snapshot).
func buddyCheckinHeaders(cred *BuddyCredential, p *BuddyProduct) map[string]string {
	headers := map[string]string{
		"Authorization":        "Bearer " + cred.AccessToken,
		"Accept":               "application/json",
		"Content-Type":         "application/json",
		buddyHeaderDomain:      firstNonEmpty(p.APIDomain, cred.Domain),
		buddyHeaderProduct:     buddyDeploymentType,
		buddyHeaderProductCode: p.ProductCode,
		"User-Agent":           p.UserAgent,
	}
	if cred.UserID != "" {
		headers["X-User-Id"] = cred.UserID
	}
	if cred.EnterpriseID != "" {
		headers[buddyHeaderEnterpriseID] = cred.EnterpriseID
		headers[buddyHeaderTenantID] = cred.EnterpriseID
	}
	return headers
}

// buddyPostCredit performs a signed-in POST and returns the parsed body.
// Non-JSON responses (gateway HTML error pages on expired credentials) are
// reported with the HTTP status so "re-login" surfaces clearly.
func (m *Manager) buddyPostCredit(ctx context.Context, cred *BuddyCredential, p *BuddyProduct, path string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint+path, strReader("{}"))
	if err != nil {
		return nil, err
	}
	for k, v := range buddyCheckinHeaders(cred, p) {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient(p.ID).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			// ⚠️ 读 WWW-Authenticate 的 error_description（ref a783d35e）：
			// 会话被撤销时那句「Session has been revoked」只在这个响应头里，
			// 响应体是个 HTML 页——不读头就会把「被撤销」误报成「过期」。
			return nil, fmt.Errorf("%s", describeCredentialFailure(resp.StatusCode, resp.Header.Get("WWW-Authenticate")))
		}
		snippet := strings.Join(strings.Fields(string(data[:minInt(len(data), 80)])), " ")
		return nil, fmt.Errorf("服务端返回了非 JSON 响应（HTTP %d）：%s", resp.StatusCode, snippet)
	}
	return parsed, nil
}

// minInt returns the smaller of two ints.
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// buddyCreditBusinessCode 解析签到/余额接口的业务码（兼容 number 与字符串形态如 "41000"/"0"）；
// 缺失或非数字返回 -1。
func buddyCreditBusinessCode(body map[string]any) int {
	if body == nil {
		return -1
	}
	switch v := body["code"].(type) {
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return -1
}

func buddyMatchesAlreadyClaimedText(msg string) bool {
	trimmed := strings.TrimSpace(msg)
	if trimmed == "" {
		return false
	}
	for _, re := range buddyAlreadyClaimedTextRes {
		if re.MatchString(trimmed) {
			return true
		}
	}
	return false
}

// ClaimBuddyDaily executes the daily check-in claim for a buddy-family
// account. Judgement order: business-code non-fatal classes first, then
// success, then failed — the response body code is authoritative (duplicate
// claims arrive as HTTP 400).
// For workbuddy (international), code 41000/40901 maps to inactive; after
// claimed or already-claimed, best-effort reports chat_request_send activity
// and reads the growth streak within a bounded budget without failing the main outcome.
func (m *Manager) ClaimBuddyDaily(ctx context.Context, provider, accountID string) (*ClaimOutcome, error) {
	p, ok := BuddyProducts()[provider]
	if !ok {
		return nil, fmt.Errorf("jethub: unknown buddy product %q", provider)
	}
	cred, err := m.buddyCredentialFor(provider, accountID)
	if err != nil {
		return nil, err
	}
	body, err := m.buddyPostCredit(ctx, cred, p, buddyDailyCheckinPath)
	if err != nil {
		return nil, err
	}
	code := buddyCreditBusinessCode(body)
	message := firstNonEmpty(jsonStringField(body, "msg"), jsonStringField(body, "message"))
	var out *ClaimOutcome
	switch {
	case code == buddyCodeAlreadyClaimed || code == buddyCodeAlreadyClaimedAlt:
		out = &ClaimOutcome{Kind: "already-claimed", Message: firstNonEmpty(message, "今天已签到")}
	case code == buddyCodeNoQualification || code == buddyCodeActivityEnded ||
		code == buddyCodeIntlActivityNotStarted || code == buddyCodeIntlTaskUnavailable:
		fallbackMsg := "当前无领取资格"
		if code == buddyCodeIntlActivityNotStarted {
			fallbackMsg = "活动未开始或已结束"
		}
		return &ClaimOutcome{Kind: "inactive", Message: firstNonEmpty(message, fallbackMsg)}, nil
	case code != 0 && buddyMatchesAlreadyClaimedText(message):
		out = &ClaimOutcome{Kind: "already-claimed", Message: message}
	case code != 0:
		return &ClaimOutcome{Kind: "failed", Message: firstNonEmpty(message, "领取失败")}, nil
	default:
		data := bodyData(body)
		if data == nil {
			return &ClaimOutcome{Kind: "failed", Message: "领取响应缺少 data 字段"}, nil
		}
		out = &ClaimOutcome{
			Kind:   "claimed",
			Credit: jsonNumberField(data, "credit"),
		}
		if delayed := jsonStringField(data, "message"); delayed != "" {
			out.Message = delayed
		}
	}

	// WorkBuddy 国际版：签到成功或已签后 best-effort 上报活跃并回读连登天数
	// （不阻塞/不影响主结果，总预算 45s 内短超时）。
	if provider == "workbuddy" && (out.Kind == "claimed" || out.Kind == "already-claimed") {
		if note := m.reportWorkBuddyIntlActivity(ctx, cred, p); note != "" {
			if out.Message != "" {
				out.Message += " · " + note
			} else {
				out.Message = note
			}
		}
	}
	return out, nil
}

// workbuddyIntlReportHeaders 构造 WorkBuddy 国际版活跃上报/连登回读请求头（不带 X-Product-Code）。
func workbuddyIntlReportHeaders(cred *BuddyCredential, p *BuddyProduct) map[string]string {
	headers := map[string]string{
		"Authorization":    "Bearer " + cred.AccessToken,
		"Accept":           "application/json",
		"Content-Type":     "application/json",
		buddyHeaderDomain:  firstNonEmpty(p.APIDomain, cred.Domain),
		buddyHeaderProduct: buddyDeploymentType,
		"User-Agent":       p.UserAgent,
	}
	if cred.UserID != "" {
		headers["X-User-Id"] = cred.UserID
	}
	return headers
}

// workbuddyIntlReportEvent 构造官方客户端 chat_request_send 活跃事件载荷（对齐 ref workbuddy-intl-activity.ts）。
func workbuddyIntlReportEvent(uid string, nowMs int64) map[string]any {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	convID := "wbintl-" + hex.EncodeToString(buf)
	return map[string]any{
		"eventCode":             "chat_request_send",
		"timestamp":             nowMs,
		"reportDelay":           0,
		"mode":                  "craft",
		"conversationId":        convID,
		"requestId":             convID,
		"inputLength":           12,
		"requestModelId":        "deepseek-v4.1-flash",
		"requestModelName":      "DeepSeek V4.1 Flash",
		"isPlan":                false,
		"isAutoExecuteTerminal": false,
		"isAutoModify":          false,
		"codebaseEnable":        false,
		"maxToken":              0,
		"maxSteps":              0,
		"temperature":           0,
		"maxRetries":            0,
		"mentionContexts":       []any{},
		"knowledgeId":           []any{},
		"knowledgeName":         []any{},
		"codebaseId":            "",
		"mentionContextCount":   0,
		"command":               "",
		"expertId":              "",
		"recommendId":           "",
		"skillId":               "",
		"skillCount":            0,
		"totalCount":            0,
		"fileUri":               "",
		"presentAt":             nowMs,
		"traceId":               "",
		"rootRequestId":         convID,
		"parentConversationId":  convID,
		"agentName":             "default",
		"agentType":             "conversation",
		"userId":                uid,
	}
}

// reportWorkBuddyIntlActivity best-effort 上报 chat_request_send 并回读连登天数。
// 永不抛错、不影响签到主结果；受 45s 总预算与单发短超时约束。
func (m *Manager) reportWorkBuddyIntlActivity(ctx context.Context, cred *BuddyCredential, p *BuddyProduct) string {
	if cred == nil || strings.TrimSpace(cred.UserID) == "" || strings.TrimSpace(cred.AccessToken) == "" {
		return ""
	}
	budgetCtx, cancelBudget := context.WithTimeout(ctx, workbuddyIntlTotalBudget)
	defer cancelBudget()

	headers := workbuddyIntlReportHeaders(cred, p)
	payload, err := json.Marshal([]map[string]any{workbuddyIntlReportEvent(cred.UserID, nowMillis())})
	if err != nil {
		return ""
	}

	reqCtx, cancelReq := context.WithTimeout(budgetCtx, workbuddyIntlReqTimeout)
	_, reportBody, reportErr := buddyPostJSON(reqCtx, m.httpClient(p.ID), p.Endpoint+workbuddyIntlReportPath, headers, string(payload))
	cancelReq()
	if reportErr != nil {
		return fmt.Sprintf("活跃上报失败：%v", reportErr)
	}
	if code := buddyCreditBusinessCode(reportBody); code != 0 {
		return fmt.Sprintf("活跃上报未确认（code=%d）", code)
	}

	streakCtx, cancelStreak := context.WithTimeout(budgetCtx, workbuddyIntlReqTimeout)
	_, streakBody, streakErr := buddyGetJSON(streakCtx, m.httpClient(p.ID), p.Endpoint+workbuddyIntlStreakPath, headers)
	cancelStreak()
	if streakErr == nil {
		if data := bodyData(streakBody); data != nil {
			if streak, ok := data["streak"].(map[string]any); ok && streak != nil {
				if days, ok := streak["days"].(float64); ok && !math.IsNaN(days) && !math.IsInf(days, 0) {
					return fmt.Sprintf("活跃已上报（连登 %d 天）", int(days))
				}
			}
		}
	}
	return "活跃已上报（连登天数回读失败）"
}

// BuddyBalance queries the credit balance (get-user-resource). The data is
// double-nested: data.Response.Data.Accounts[].
func (m *Manager) BuddyBalance(ctx context.Context, provider, accountID string) (*CreditBalance, error) {
	p, ok := BuddyProducts()[provider]
	if !ok {
		return nil, fmt.Errorf("jethub: unknown buddy product %q", provider)
	}
	cred, err := m.buddyCredentialFor(provider, accountID)
	if err != nil {
		return nil, err
	}
	body, err := m.buddyPostCredit(ctx, cred, p, buddyUserResourcePath)
	if err != nil {
		return nil, err
	}
	if int(bodyCode(body)) != 0 {
		return nil, fmt.Errorf("jethub: buddy balance code=%d: %s", bodyCode(body), bodyMessage(body))
	}
	outer := bodyData(body)
	if outer == nil {
		return nil, fmt.Errorf("jethub: buddy balance missing data")
	}
	response, _ := outer["Response"].(map[string]any)
	if response == nil {
		return nil, fmt.Errorf("jethub: buddy balance missing data.Response")
	}
	inner, _ := response["Data"].(map[string]any)
	if inner == nil {
		return nil, fmt.Errorf("jethub: buddy balance missing data.Response.Data")
	}
	accounts, _ := inner["Accounts"].([]any)
	out := &CreditBalance{Packages: []CreditPackage{}}
	var total, expired float64
	for _, item := range accounts {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := firstNonEmpty(
			jsonStringField(entry, "PackageName"),
			jsonStringField(entry, "SubProductName"),
			jsonStringField(entry, "PackageCode"),
		)
		status := int(jsonNumberField(entry, "Status"))
		deductionEnd := int64(jsonNumberField(entry, "DeductionEndTime"))
		expiredTime := jsonStringField(entry, "ExpiredTime")
		expiredAt := parseISOTime(strings.Replace(expiredTime, " ", "T", 1))
		active := status != buddyPackageStatusExpired &&
			!(expiredAt > 0 && time.Now().UnixMilli() >= expiredAt) &&
			!(deductionEnd > 0 && time.Now().UnixMilli() >= deductionEnd)
		pkg := CreditPackage{
			Name:      name,
			Unit:      firstNonEmpty(jsonStringField(entry, "CapacityUnit"), jsonStringField(entry, "OriginUnit")),
			Remaining: readPreciseNumber(entry, "CycleCapacityRemain"),
			Total:     readPreciseNumber(entry, "CycleCapacitySize"),
			Used:      readPreciseNumber(entry, "CycleCapacityUsed"),
			Active:    active,
			// ⚠️ 到期字段必须透传，不能只用来判 active 就丢掉：面板的
			// 「临时 / 长期」分桶与资源包 hover 明细都靠它。判「会不会近期作废」
			// 只能看 DeductionEndTime（扣费截止），**不是** ExpiredTime（有效包里
			// 恒为空串，只在真失效后回填）也不是 CycleEndTime（套餐是月度周期，
			// 实测「Free Plan」的周期剩 2 天而扣费截止在 8 年后 —— 取错字段会把
			// 长期积分说成快作废）。
			DeductionEndTime: deductionEnd,
			ExpiresAt:        expiredTime,
		}
		out.Packages = append(out.Packages, pkg)
		if active {
			total += pkg.Remaining
		} else {
			expired += pkg.Remaining
		}
	}
	out.Total = roundCredits(total)
	out.IsCredit = true
	// 已失效包的剩余额度**单独给出**而不是并进 Total：服务端仍会返回那部分，
	// 但实际扣不到。面板据此显示「另有 N 已失效」。
	out.ExpiredTotal = roundCredits(expired)
	return out, nil
}

// buddyCredentialFor resolves + parses a buddy-family credential.
func (m *Manager) buddyCredentialFor(provider, accountID string) (*BuddyCredential, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok || acc.Provider != provider {
		return nil, errAccountNotFound(accountID)
	}
	raw, ok := m.Credential(provider, acc.CredentialRef)
	if !ok {
		return nil, errCredentialMissing(accountID)
	}
	var cred BuddyCredential
	if err := jsonUnmarshal(raw, &cred); err != nil {
		return nil, fmt.Errorf("jethub: parse %s credential %s: %w", provider, accountID, err)
	}
	if cred.AccessToken == "" {
		return nil, errCredentialMissing(accountID)
	}
	return &cred, nil
}

// roundCredits normalizes to two decimals.
func roundCredits(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }

// readPreciseNumber prefers the `Precise` string variant (IDE shows two
// decimals: "247.87"); falls back to the integer field for old responses.
// 实测：CycleCapacityRemain=247（截断）、CycleCapacityRemainPrecise="247.87"。
func readPreciseNumber(source map[string]any, baseKey string) float64 {
	if p, ok := source[baseKey+"Precise"].(string); ok {
		if f, err := strconv.ParseFloat(strings.TrimSpace(p), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	}
	if f, ok := source[baseKey+"Precise"].(float64); ok {
		return f
	}
	return jsonNumberField(source, baseKey)
}
