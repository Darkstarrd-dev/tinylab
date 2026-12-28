package jethub

// Buddy（CodeBuddy / WorkBuddy）响应侧判据。
//
// ⚠️ 本文件的存在理由是一条**真实的用户可见缺陷**（ref 29a42ea）：buddy 的
// 「模型饱和」业务码 `14003` 也是 **HTTP 429**，而代理的通用 429 分支对任何
// 429 都会给当前 key 写一条限流标记并换号 ⇒ 一个模型级信号把**整个账号池**
// 逐个锁死（上游实测：4 个互不相干的腾讯 uid 在 20 秒内全部被写 `space-bunny`
// 标记，解禁时刻全是「写入 + 兜底 1 小时」，而服务端对该模型完全可用）。
//
// 报文自己就否证了「账号问题」：
//
//	{"code":14003,"msg":"too many requests",
//	 "displayMsg":{"zh":"模型繁忙，请换模型或稍后重试"},
//	 "displayTips":{"zh":"这个模型当前请求量饱和，与你的网络无关。…"},
//	 "actions":["SWITCH_MODEL","SUBMIT_FEEDBACK","RETRY"]}
//
// `actions` 里**只有** `SWITCH_MODEL`，没有换号选项。与账号额度限流
// （`6004`，带「将在…重置」时刻）的动作正好相反：
//
//	|              | 额度限流 6004      | 模型饱和 14003        |
//	|--------------|--------------------|-----------------------|
//	| 换号         | 有效               | **无益**（同一堵墙）  |
//	| 写限流标记   | 必须               | **绝对不许**（锁整池）|
//	| 建议         | 等解禁 / 换账号    | **换模型** / 稍后重试 |
//
// 与 zcode `3009 model concurrency limit exceeded` 同型（那边同样是「退避重试、
// 不换号、不标记」）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// buddyModelSaturationCode is the Tencent gateway's model-saturation business
// code (HTTP 429). ⚠️ **不得**并进任何「账号额度」判据：两者动作相反。
const (
	buddyModelSaturationCode = 14003
	// buddyAccountRestrictedCode 是腾讯网关账号级安全策略拦截/受限业务码（第五族 11140）。
	buddyAccountRestrictedCode = 11140
	// buddyInvalidParamsCode 是参数非法业务码（11133；仅当 msg 为 Invalid request parameters
	// 时指示会话历史工具调用配对损坏）。
	buddyInvalidParamsCode = 11133
)

var (
	buddyCode11133Re               = regexp.MustCompile(`\b11133\b`)
	buddyInvalidRequestParamsMsgRe = regexp.MustCompile(`(?i)invalid\s+request\s+parameters`)
)

// buddyExtractBusinessCode 从 JSON 响应体中提取整型业务码（兼容数字与字符串形态）。
func buddyExtractBusinessCode(body string) (int, bool) {
	var probe struct {
		Code json.RawMessage `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &probe); err != nil || len(probe.Code) == 0 {
		return 0, false
	}
	var num float64
	if json.Unmarshal(probe.Code, &num) == nil {
		return int(num), true
	}
	var str string
	if json.Unmarshal(probe.Code, &str) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(str)); err == nil {
			return n, true
		}
	}
	return 0, false
}

// buddyExtractDisplayText 从腾讯网关错误体提取面向用户的本地化提示文案：
// displayMsg.zh → displayMsg.en → displayTips.zh → displayTips.en → msg。
// 第五族 11140（账号受限）报文通常只有 displayTips.zh、没有 displayMsg。
func buddyExtractDisplayText(body string) string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc == nil {
		return ""
	}
	pickLocalized := func(key string) string {
		m, ok := doc[key].(map[string]any)
		if !ok || m == nil {
			return ""
		}
		if zh, ok := m["zh"].(string); ok && strings.TrimSpace(zh) != "" {
			return strings.TrimSpace(zh)
		}
		if en, ok := m["en"].(string); ok && strings.TrimSpace(en) != "" {
			return strings.TrimSpace(en)
		}
		return ""
	}
	if s := pickLocalized("displayMsg"); s != "" {
		return s
	}
	if s := pickLocalized("displayTips"); s != "" {
		return s
	}
	if msg, ok := doc["msg"].(string); ok && strings.TrimSpace(msg) != "" {
		return strings.TrimSpace(msg)
	}
	return ""
}

// buddyUnescapeGatewayJSON 还原 Go json.Marshal 对 < > & 的 HTML 转义序列。
func buddyUnescapeGatewayJSON(body string) string {
	if !strings.Contains(body, `\u00`) {
		return body
	}
	r := strings.NewReplacer(
		`\u003c`, "<", `\u003C`, "<",
		`\u003e`, ">", `\u003E`, ">",
		`\u0026`, "&",
	)
	return r.Replace(body)
}

// buddyIsAccountRestricted 判断是否为第五族 11140（账号安全策略受限）并提取可读原因。
// 严格锚定 code == 11140，避免误命中 11128 渠道校验或其他业务码。
func buddyIsAccountRestricted(status int, body string) (string, bool) {
	if status > 0 && status < 400 {
		return "", false
	}
	if body == "" {
		return "", false
	}
	code, ok := buddyExtractBusinessCode(body)
	if !ok || code != buddyAccountRestrictedCode {
		return "", false
	}
	detail := buddyExtractDisplayText(body)
	if detail == "" {
		detail = "账号存在异常行为，已被限制使用"
	}
	return detail, true
}

// buddyIsCorruptToolHistory11133 判断是否为 HTTP 400 + code 11133 + "Invalid request parameters"
// （ref buddy-adapter.ts historyCorruptFailure，GitHub #213）：仅匹配该特定子原因，
// 不泛化到 reasoning_effort 非法（model_param_invalid）等其它 11133 报文。
func buddyIsCorruptToolHistory11133(status int, body string) bool {
	if status != http.StatusBadRequest || body == "" {
		return false
	}
	text := buddyUnescapeGatewayJSON(body)
	code, hasCode := buddyExtractBusinessCode(text)
	codeMatched := (hasCode && code == buddyInvalidParamsCode) || (!hasCode && buddyCode11133Re.MatchString(text))
	if !codeMatched {
		return false
	}
	return buddyInvalidRequestParamsMsgRe.MatchString(text)
}

// buddySaturationRetryAfter is the first backoff for a saturated model
// (ref 29a42ea: 2s → 4s linear, always the same credential).
const buddySaturationRetryAfter = 2 * time.Second

// buddyModelSaturationTexts is the **narrow** natural-language fallback for the
// saturation code (ref MODEL_SATURATION_PATTERN 逐字同值). ⚠️ 泛词（`busy` /
// `saturated` 单独出现）不认 —— 模型正文里正常讨论「服务器繁忙」会被误判。
var buddyModelSaturationTexts = []string{
	"模型繁忙", "请求量饱和", "model busy", "currently saturated",
}

// buddyIsModelSaturation reports whether a failed response is MODEL-level
// backpressure rather than account-level quota exhaustion.
//
// ⚠️ 判据要求 `status >= 400`：状态码已知且 < 400 时正文里的字样不算错误
// （ref isModelSaturationError 同口径）。业务码分支不受此限（JSON 里带
// `code:14003` 本身就是服务端在报错）。
func buddyIsModelSaturation(status int, body string) bool {
	if status > 0 && status < 400 {
		return false
	}
	if body == "" {
		return false
	}
	// ① 业务码（可解析 JSON 且 code 为 14003，数字或字符串两种形态）。
	var probe struct {
		Code json.RawMessage `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &probe); err == nil && len(probe.Code) > 0 {
		var num float64
		if json.Unmarshal(probe.Code, &num) == nil && num == buddyModelSaturationCode {
			return true
		}
		var str string
		if json.Unmarshal(probe.Code, &str) == nil && str == fmt.Sprint(buddyModelSaturationCode) {
			return true
		}
	}
	// ② 窄文案兜底（上游可能改用别的码值表达同一语义）。
	lower := strings.ToLower(body)
	for _, t := range buddyModelSaturationTexts {
		if strings.Contains(lower, strings.ToLower(t)) {
			return true
		}
	}
	return false
}

// buddyInterceptResponse is the buddy-family response hook (dispatched from
// Manager.InterceptResponse). It runs **before** the generic 429 handling
// (that is the whole point — 14003 satisfies "429", so a later check would
// never be reached; the upstream commit calls the ordering "判据顺序就是修复
// 本体").
//
// Only non-2xx responses are inspected: a 200 streaming body may legitimately
// contain the word 「模型繁忙」 in its content.
func (m *Manager) buddyInterceptResponse(resp *http.Response, upstreamModel string) (io.Reader, int64, error) {
	if resp == nil || resp.StatusCode < 400 {
		return nil, 0, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, 0, nil // 读不出正文 → 交给通用分类，不猜
	}
	body := string(raw)
	if buddyIsModelSaturation(resp.StatusCode, body) {
		_ = resp.Body.Close()
		model := upstreamModel
		if model == "" {
			model = "该模型"
		}
		return nil, 0, &upstreamerr.ModelSaturationError{
			RetryAfter: buddySaturationRetryAfter,
			Reason: fmt.Sprintf("模型 %s 当前请求量饱和（与账号额度无关）——请换模型或稍后重试",
				model),
		}
	}
	// 第五族 11140（账号受限）：提取 displayTips.zh / displayMsg.zh 返回清晰原因。
	if detail, ok := buddyIsAccountRestricted(resp.StatusCode, body); ok {
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("buddy: 账号受限（code=%d）：%s（请切换/添加其它账号或检查该账号状态）",
			buddyAccountRestrictedCode, detail)
	}
	// 11133 + Invalid request parameters（R14, ref bce0444 / Gitee IL4INH）：
	// 同一个 11133 至少有超窗、工具配对损坏、其它未知成因三种可能，不再无条件断言「历史坏了」：
	// ① 若上游正文含 `prompt is too long: N tokens > M maximum`（排除 100k 图片预算）⇒ 明确报超窗；
	// ② 否则给出不武断的诊断提示，避免误导用户无谓换号或重建会话。
	if buddyIsCorruptToolHistory11133(resp.StatusCode, body) {
		_ = resp.Body.Close()
		if limit, ok := buddyExtractTooLongLimit(body); ok && limit != 100000 {
			return nil, 0, fmt.Errorf("buddy: 本轮请求的 prompt + max_tokens 超过该模型上下文窗口（code=%d，上限 %d token）；请调小 max_tokens、换更大窗口模型或新建会话",
				buddyInvalidParamsCode, limit)
		}
		return nil, 0, fmt.Errorf("buddy: 上游以 code=%d Invalid request parameters 拒绝本次请求（可能原因：prompt+max_tokens 超出上下文窗口、会话历史工具调用不成对，或其它参数校验失败）；请优先检查上下文预算与工具调用配对",
			buddyInvalidParamsCode)
	}
	// 其它错误：把正文还回 resp.Body，让通用分类照常处理
	// （6004 额度限流的换号 + 标记行为不得回退）。
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return nil, 0, nil
}

var buddyTooLongLimitRe = regexp.MustCompile(`(?i)prompt\s+is\s+too\s+long:\s*[\d,]+\s+tokens\s*>\s*([\d,]+)\s+maximum`)

func buddyExtractTooLongLimit(body string) (int, bool) {
	m := buddyTooLongLimitRe.FindStringSubmatch(buddyUnescapeGatewayJSON(body))
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
