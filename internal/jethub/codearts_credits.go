package jethub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CodeArts snap-access ops endpoints (1:1 from ref codearts-credits.ts).
const (
	codeartsOpsDeliveryPath  = "/v1/ops/delivery?channel=IDE"
	codeartsOpsClaimPath     = "/v1/ops/claim"
	codeartsOpsConfirmPath   = "/v1/ops/confirm"
	codeartsPackageInfoPath  = "/snap-manager/v1/statistics/plugin"
	codeartsBenefitClaimPath = "/api/v1/benefit/claim"
	// Daily check-in activity type (USER_LOGIN only; invite/newcomer/student
	// activities are not daily check-ins).
	codeartsDailyLoginType = "USER_LOGIN"
	// codeartsAlreadyClaimedCode 是重复领取每日签到时的服务端幂等业务码（ref codearts-credits.ts）。
	codeartsAlreadyClaimedCode = 40001
)

// codeartsSnapBase is the snap-access gateway base URL shared by the
// statistics/ops endpoints (same host as the inference base). Variable to
// allow tests to point it at a mock server.
var codeartsSnapBase = func() string { return "https://snap-access.cn-north-4.myhuaweicloud.com" }

// setSnapBase overrides the snap-access base (test hook).
func setSnapBase(u string) { codeartsSnapBase = func() string { return u } }

// codeartsOpengwBase 是华为 opengw 网关基址（benefit 领取 + gateway/config 目录共用）。
var codeartsOpengwBase = func() string { return "https://opengw.developer.huaweicloud.com" }

// setOpengwBase overrides the opengw base (test hook).
func setOpengwBase(u string) { codeartsOpengwBase = func() string { return u } }

// CreditBalance is the provider-agnostic balance snapshot for the UI.
type CreditBalance struct {
	Total    float64         `json:"total"`
	Packages []CreditPackage `json:"packages"`
	IsCredit bool            `json:"isCreditPackage"`
	// ExpiredTotal is the remaining credit sitting in INACTIVE packages.
	//
	// ⚠️ 单独给出而不是并进 Total：服务端仍会把它们下发，但那部分扣不到。
	// 面板据此显示「另有 N 已失效」——既不误导（不并进总额）也不丢信息。
	// （ref src/credits.ts 的 CreditBalance.expiredTotal；本端原先算了又丢掉。）
	ExpiredTotal float64        `json:"expiredTotal"`
	Detail       map[string]any `json:"detail,omitempty"`
}

// CreditPackage is one credit package entry.
//
// 三个到期字段的分工（与 ref src/credits.ts 的 CreditPackage 逐字段对应）：
//   - DeductionEndTime：**扣费截止**（ms）。这才是「这批额度什么时候作废」的
//     判据，前端拿它分「临时 / 长期」两桶。实测有效包的 ExpiredTime 一律为空，
//     只有真失效后才回填；而 CycleEndTime 是套餐的月度周期，用它会把
//     「每月刷新、8 年后才扣费截止」的套餐误判成快作废。
//   - ExpiresAt：包自身的失效时间（ISO 字符串，"" = 无固定失效时间）。
//   - CycleEndTime：本计费周期结束（显示用字符串；配额窗口（gemini）放
//     「重置于」的时刻）。
//
// 三者都可缺省；**_缺省 = 没有该概念**，调用方不得当成「已过期」。
type CreditPackage struct {
	Name      string  `json:"name"`
	Unit      string  `json:"unit,omitempty"`
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total"`
	Used      float64 `json:"used"`
	Active    bool    `json:"active"`
	// DeductionEndTime is the instant after which this package's credit can no
	// longer be spent (ms since epoch; 0 = server sent none ⇒ 长期).
	DeductionEndTime int64 `json:"deductionEndTime,omitempty"`
	// ExpiresAt is the package's own expiry (ISO-ish display string; "" = none).
	ExpiresAt string `json:"expiresAt,omitempty"`
	// CycleEndTime is the current billing period end / quota window reset time
	// (display string; "" = none).
	CycleEndTime string `json:"cycleEndTime,omitempty"`
}

// ClaimOutcome mirrors the plugin's ClaimOutcome union for the UI.
type ClaimOutcome struct {
	Kind   string  `json:"kind"` // claimed | already-claimed | inactive | failed
	Credit float64 `json:"credit,omitempty"`
	// Unit qualifies the credit: "" = 积分 (default), "token" = 额度制渠道
	// （ZCode）. 前端据此格式化，绝不把 1 亿 token 显示成 1 亿积分。
	Unit    string `json:"unit,omitempty"`
	Message string `json:"message,omitempty"`
	// CoversToday reports whether this outcome belongs to TODAY'S round
	// (nil = yes). Qoder's daily campaign refreshes at 10:00 UTC+8: before
	// that instant a CLAIMED row / a successful claim belongs to yesterday's
	// round (ref 1b65a5c) — reporting it as "today" makes users miss a whole
	// day's credits.
	CoversToday *bool `json:"coversToday,omitempty"`
}

// codeartsSignedGet performs a signed GET returning the parsed JSON object.
func (m *Manager) codeartsSignedGet(ctx context.Context, cred *CodeArtsCredential, url string, extraUnsigned map[string]string) (map[string]any, error) {
	signed, err := SignHuaweiRequest(cred.AccessKeyID, cred.SecretAccessKey, cred.SecurityToken, "GET", url, nil, nil)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	ApplySignedHeaders(req.Header.Set, signed)
	for k, v := range extraUnsigned {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient("codearts").Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("jethub: unparsable response: %w", err)
	}
	return out, nil
}

// codeartsSignedPost performs a signed POST with a JSON body and optional
// unsigned headers appended AFTER signing (never inside canonical headers).
func (m *Manager) codeartsSignedPost(ctx context.Context, cred *CodeArtsCredential, url, body string, extraUnsigned ...map[string]string) (map[string]any, error) {
	signed, err := SignHuaweiRequest(cred.AccessKeyID, cred.SecretAccessKey, cred.SecurityToken, "POST", url, []byte(body), nil)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strReader(body))
	if err != nil {
		return nil, err
	}
	ApplySignedHeaders(req.Header.Set, signed)
	req.Header.Set("Content-Type", "application/json")
	for _, extra := range extraUnsigned {
		for k, v := range extra {
			req.Header.Set(k, v)
		}
	}
	resp, err := m.httpClient("codearts").Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(data)}
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("jethub: unparsable response: %w", err)
	}
	return out, nil
}

// codeartsAccountInfo queries the package info endpoint and returns account
// package flags, metrics slice, and top-level end_date raw value.
func (m *Manager) codeartsAccountInfo(ctx context.Context, cred *CodeArtsCredential) (isCredit, isToken bool, metrics any, endDateRaw any, err error) {
	data, err := m.codeartsSignedGet(ctx, cred, codeartsSnapBase()+codeartsPackageInfoPath, map[string]string{
		"Agent-Type": "PromptCenter", // appended AFTER signing (never inside)
		"X-Language": "zh-cn",
	})
	if err != nil {
		return false, false, nil, nil, err
	}
	pkg, _ := data["package"].(map[string]any)
	isCredit = boolOf(pkg["is_credit_package"])
	isToken = boolOf(pkg["is_token_package"])
	return isCredit, isToken, data["metrics"], data["end_date"], nil
}

// codeartsEnvelopeCode 从 ops 信封响应中读取整型业务码（兼容数字与数字字符串）；无 code 字段返回 (0, false)。
func codeartsEnvelopeCode(doc map[string]any) (int, bool) {
	if doc == nil {
		return 0, false
	}
	v, ok := doc["code"]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case float64:
		return int(t), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// codeartsStrictCode 严格解析业务码：只认 JSON 数值与**整数数字字符串**
// （ref 38387b4：Number.isSafeInteger 口径）；其它形态（浮点字符串、
// 布尔、对象等）一律非法。
func codeartsStrictCode(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		if t != math.Trunc(t) || math.IsInf(t, 0) || math.IsNaN(t) {
			return 0, false
		}
		return int(t), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// codeartsCheckEnvelope 严格校验 ops 活动信封（ref 38387b4 unwrapSnapEnvelope
// 的 requireEnvelope 形态）：活动/领取/确认**必须**有合法 code 与对象 data。
//
// ⚠️ 只有账户查询（statistics/plugin 裸对象）允许无 code；领取/确认缺
// code 不能退化成裸对象成功——那会把「活动未开始/异常业务码」误报成
// 「领取成功」。
//
// 返回：code（即便 !ok 也给出，供 40001 幂等判定）、data、失败文案、ok。
func codeartsCheckEnvelope(doc map[string]any) (int, map[string]any, string, bool) {
	if doc == nil {
		return -1, nil, "响应不是对象", false
	}
	rawCode, present := doc["code"]
	if !present || rawCode == nil {
		return -1, nil, "响应缺少 code 字段", false
	}
	code, valid := codeartsStrictCode(rawCode)
	if !valid {
		return -1, nil, "响应 code 字段无效", false
	}
	if code != 0 {
		msg := firstNonEmpty(strOf(doc["message"]), strOf(doc["msg"]), fmt.Sprintf("业务码 %d", code))
		return code, nil, msg, false
	}
	dataMap, ok := doc["data"].(map[string]any)
	if !ok {
		return 0, nil, "响应缺少 data 字段", false
	}
	return 0, dataMap, "", true
}

// ClaimCodeArtsDaily executes the full daily check-in flow for one account:
// 1) account-type info; 2) activity list; 3) claimable check; 4) claim (40001 → already-claimed);
// 5) confirm when the response carries an id.
func (m *Manager) ClaimCodeArtsDaily(ctx context.Context, accountID string) (*ClaimOutcome, error) {
	cred, err := m.credentialForAccount("codearts", accountID)
	if err != nil {
		return nil, err
	}
	isCredit, isToken, _, _, err := m.codeartsAccountInfo(ctx, cred)
	if err != nil {
		return nil, fmt.Errorf("账户信息查询失败：%v", err)
	}

	activities, err := m.codeartsSignedGet(ctx, cred, codeartsSnapBase()+codeartsOpsDeliveryPath, map[string]string{
		"Agent-Type": "PromptCenter",
		"X-Language": "zh-cn",
	})
	if err != nil {
		return nil, fmt.Errorf("活动列表查询失败：%v", err)
	}
	var items []any
	if dataMap, _ := activities["data"].(map[string]any); dataMap != nil {
		items, _ = dataMap["items"].([]any)
	}
	var daily map[string]any
	for _, it := range items {
		item, ok := it.(map[string]any)
		if !ok || strOf(item["type"]) != codeartsDailyLoginType {
			continue
		}
		daily = item
		break
	}
	if daily == nil {
		if !isCredit {
			msg := "非积分计费账户，不在积分活动范围"
			if isToken {
				msg = "Token 计费账户，不在积分活动范围"
			}
			return &ClaimOutcome{Kind: "inactive", Message: msg}, nil
		}
		return &ClaimOutcome{Kind: "inactive", Message: "未找到每日签到活动"}, nil
	}
	if !boolOf(daily["claimable"]) {
		status := strOf(daily["status"])
		if status == "CLAIMED" || status == "CONFIRMED" || status == "CONSUMED" {
			return &ClaimOutcome{Kind: "already-claimed", Message: "今天已领取"}, nil
		}
		return &ClaimOutcome{Kind: "inactive", Message: "当前不可领取（status=" + status + "）"}, nil
	}
	campaignID := identifierOf(daily["campaignId"])
	if campaignID == "" {
		return &ClaimOutcome{Kind: "failed", Message: "活动缺少 campaignId，无法领取"}, nil
	}

	snapExtras := map[string]string{
		"Agent-Type": "PromptCenter",
		"X-Language": "zh-cn",
	}
	claimBody := fmt.Sprintf(`{"campaignId":%q,"channel":"IDE"}`, campaignID)
	claimResult, err := m.codeartsSignedPost(ctx, cred, codeartsSnapBase()+codeartsOpsClaimPath, claimBody, snapExtras)
	if err != nil {
		// 非 2xx 下若响应体仍带业务码 40001，同样判为 already-claimed。
		if he, ok := err.(*HTTPError); ok {
			var errDoc map[string]any
			if json.Unmarshal([]byte(he.Body), &errDoc) == nil {
				if code, has := codeartsEnvelopeCode(errDoc); has && code == codeartsAlreadyClaimedCode {
					return &ClaimOutcome{Kind: "already-claimed", Message: "今天已领取"}, nil
				}
			}
		}
		return nil, err
	}
	// ⚠️ 领取响应严格校验（ref 38387b4）：必须有合法 code 与对象 data。
	// 缺 code / 非法 code / 缺 data 一律 failed——绝不退化成「领取成功」。
	code, dataMap, msg, ok := codeartsCheckEnvelope(claimResult)
	if !ok {
		if code == codeartsAlreadyClaimedCode {
			return &ClaimOutcome{Kind: "already-claimed", Message: "今天已领取"}, nil
		}
		return &ClaimOutcome{Kind: "failed", Message: msg}, nil
	}
	// 服务端要求确认时才补 confirm（IDE 判据：benefit.id !== null）。
	// ⚠️ 请求受理不等于已经到账（ref 38387b4）：确认失败必须如实透出，
	// 不得计入领取收益或今日完成；本次**不**自动重发 claim（结果不确定
	// 时不重复执行写操作）。
	if id, hasID := dataMap["id"]; hasID && id != nil {
		confirmBody := fmt.Sprintf(`{"campaignId":%q}`, campaignID)
		confirmResult, cerr := m.codeartsSignedPost(ctx, cred, codeartsSnapBase()+codeartsOpsConfirmPath, confirmBody, snapExtras)
		if cerr != nil {
			return &ClaimOutcome{Kind: "failed", Message: fmt.Sprintf("领取请求已受理，但积分确认失败，尚不能确认到账：%v。请在官方客户端核对待确认权益。", cerr)}, nil
		}
		if _, _, cmsg, cok := codeartsCheckEnvelope(confirmResult); !cok {
			return &ClaimOutcome{Kind: "failed", Message: fmt.Sprintf("领取请求已受理，但积分确认失败，尚不能确认到账：%s。请在官方客户端核对待确认权益。", cmsg)}, nil
		}
	}
	return &ClaimOutcome{Kind: "claimed", Credit: claimCreditOf(claimResult, daily)}, nil
}

// ClaimCodeArtsBenefit 领取 CodeArts 限时福利包（opengw POST /api/v1/benefit/claim，幂等）。
// 对齐 ref codearts-credits.ts claimCodeArtsBenefit：成功判据为 HTTP 2xx 且 error_code == "0000"。
// X-Language 在签名后追加（不参与 SDK-HMAC-SHA256 签名计算）。
func (m *Manager) ClaimCodeArtsBenefit(ctx context.Context, accountID string) error {
	cred, err := m.credentialForAccount("codearts", accountID)
	if err != nil {
		return err
	}
	url := codeartsOpengwBase() + codeartsBenefitClaimPath
	resp, err := m.codeartsSignedPost(ctx, cred, url, "{}", map[string]string{
		"X-Language": "zh-cn",
	})
	if err != nil {
		return fmt.Errorf("jethub: codearts benefit claim failed: %w", err)
	}
	if errCode := strOf(resp["error_code"]); errCode != "0000" {
		errMsg := firstNonEmpty(strOf(resp["error_msg"]), strOf(resp["message"]), "unknown error")
		return fmt.Errorf("jethub: codearts benefit claim rejected (error_code=%q): %s", errCode, errMsg)
	}
	return nil
}

// parseCodeArtsEndDateMs 解析 statistics/plugin 顶层 end_date 为毫秒时间戳：
// 支持纯日期 YYYY-MM-DD（按 UTC 00:00:00，对齐 JS Date.parse）、RFC3339 / 常见日期时间、
// 以及秒/毫秒数字时间戳；解析不出返回 0（未知 ⇒ 归长期桶）。
func parseCodeArtsEndDateMs(raw any) int64 {
	switch v := raw.(type) {
	case float64:
		if v <= 0 {
			return 0
		}
		n := int64(v)
		if n > 1_000_000_000_000 {
			return n
		}
		return n * 1000
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if isAllDigits(s) {
			n := parsePositiveInt(s)
			if n <= 0 {
				return 0
			}
			if n > 1_000_000_000_000 {
				return n
			}
			return n * 1000
		}
		for _, layout := range []string{
			time.RFC3339,
			time.RFC3339Nano,
			"2006-01-02T15:04:05",
			"2006-01-02 15:04:05",
			"2006-01-02",
		} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC().UnixMilli()
			}
		}
	}
	return 0
}

// CodeArtsBalance queries the credit balance for the UI.
func (m *Manager) CodeArtsBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	cred, err := m.credentialForAccount("codearts", accountID)
	if err != nil {
		return nil, err
	}
	_, _, metrics, endDateRaw, err := m.codeartsAccountInfo(ctx, cred)
	if err != nil {
		return nil, err
	}
	packageEndMs := parseCodeArtsEndDateMs(endDateRaw)
	out := &CreditBalance{Packages: []CreditPackage{}}
	items, _ := metrics.([]any)
	var total float64
	saw := false
	for _, it := range items {
		item, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name := strOf(item["name"])
		if name != "usageTotalPackageCredit" && name != "usageBasicPackageCredit" &&
			name != "usageOnDemandPackageCredit" && name != "usageBonusPackageCredit" {
			continue
		}
		saw = true
		remain := numOf(item["package_credit_remain"])
		if name == "usageTotalPackageCredit" {
			total = remain
			continue
		}
		amount := numOf(item["package_credit_amount"])
		if amount <= 0 && remain <= 0 {
			continue
		}
		pkg := CreditPackage{
			Name:      name,
			Unit:      "credit",
			Remaining: remain,
			Total:     amount,
			Used:      numOf(item["package_credit_used"]),
			Active:    true,
		}
		// 仅基础积分包随套餐周期（顶层 end_date）到期；赠送包与按需包不套用套餐周期。
		if name == "usageBasicPackageCredit" && packageEndMs > 0 {
			pkg.DeductionEndTime = packageEndMs
			pkg.ExpiresAt = time.UnixMilli(packageEndMs).UTC().Format(time.RFC3339)
		}
		out.Packages = append(out.Packages, pkg)
	}
	if !saw {
		return nil, fmt.Errorf("jethub: 账户无积分口径")
	}
	out.Total = total
	out.IsCredit = true
	return out, nil
}

// --- small typed readers (JSON numbers arrive as float64) ---

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func boolOf(v any) bool {
	b, _ := v.(bool)
	return b
}

func numOf(v any) float64 {
	f, _ := v.(float64)
	return f
}

// identifierOf renders a numeric-or-string campaignId. The server sends a
// NUMBER (实测 campaignId = 1); a string-only reader missed it entirely.
func identifierOf(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return ""
	}
}

// claimCreditOf extracts the granted credit with the documented fallback
// chain (benefitAmount → credit → credits → creditAmount → amount → the
// activity's advertised amount).
func claimCreditOf(claimResult, activity map[string]any) float64 {
	data, _ := claimResult["data"].(map[string]any)
	for _, src := range []map[string]any{data, activity} {
		if src == nil {
			continue
		}
		for _, key := range []string{"benefitAmount", "credit", "credits", "creditAmount", "amount"} {
			if v := numOf(src[key]); v > 0 {
				return v
			}
		}
	}
	return 0
}
