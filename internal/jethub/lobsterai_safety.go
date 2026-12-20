package jethub

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LobsterAI 账号保护（ref lobsterai-safety.ts，1710a0c / c86d0dd / a47852c /
// dd7878f）：识别上游**账号级限制**（40302 / accountAccess.state / 受限文案），
// 记录 policyBlockedAtMs（**绝不再看/改写 enabled**），暂停该账号的访问与
// 续期；并发续期按账号合并；错误输出正则脱敏。
//
// ⚠️ 判据（40302 / TEMP_RESTRICTED / BANNED / PERM_RESTRICTED / restrictedUntil /
// 中文 warning）目前**全部是推断**：上游全仓没有对应的真机取证与 fixture，
// 未在真实受限账号上验证过（上游 lobsterai-safety.ts 同款警示）。真机取证后
// 按本文件锚点修订。

// lobsteraiRestrictionWarningRe 上游受限账号的中文提示话术（只认这些**窄**组合；
// 普通 403 与「订阅不足」都不触发停用——它们不是账号级限制）。
var lobsteraiRestrictionWarningRe = regexp.MustCompile(
	`账号暂时无法使用相关服务|账号已被永久停用|因.{0,20}异常行为.{0,20}账号已被限制使用|账号存在异常行为[，, ]*已被限制使用`)

// lobsteraiRestrictedUntilInTextRe 文案里的恢复时刻（**只认带时区的**，不按
// 本机时区猜测）：「预计于 2026-12-21 08:00:00 (UTC+08:00) 恢复」。
var lobsteraiRestrictedUntilInTextRe = regexp.MustCompile(
	`预计于\s*(\d{4}-\d\d-\d\d) (\d\d:\d\d:\d\d)\s*\(UTC([+-]\d\d:\d\d)\)\s*恢复`)

// lobsteraiRestrictionError 是「上游账号受限」的结构化错误：Reason 已是安全
// 文案（**不含服务端原文**），调用方据此标 policyBlockedAtMs 并暂停访问。
type lobsteraiRestrictionError struct {
	Reason string
}

func (e *lobsteraiRestrictionError) Error() string { return e.Reason }

// lobsteraiRecordStr 安全取字符串字段。
func lobsteraiRecordStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

// lobsteraiRestrictionReason 从业务信封/错误帧识别账号级限制；未命中返回 ""。
//
// 判据（全部命中任一即受限）：
//   - 业务码 40302（顶层 / error 行 / data 两层都读——信封与 data 混用）；
//   - accountAccess.state ∈ {TEMP_RESTRICTED, BANNED, PERM_RESTRICTED}；
//   - 受限中文话术（lobsteraiRestrictionWarningRe）。
//
// ⚠️ 只处理业务信封或错误帧：正常生成文本、普通 403 和订阅不足都**不能**
// 触发停用。返回的 Reason 不透传服务端原文，仅接受标有时区的恢复时刻。
func lobsteraiRestrictionReason(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	root := payload
	errRow, _ := root["error"].(map[string]any)
	row := root
	if len(errRow) > 0 {
		row = errRow
	}
	data, _ := row["data"].(map[string]any)
	rootData, _ := root["data"].(map[string]any)
	// accountAccess：data.accountAccess → root.data.accountAccess → row.accountAccess。
	var access map[string]any
	if data != nil {
		access, _ = data["accountAccess"].(map[string]any)
	}
	if access == nil && rootData != nil {
		access, _ = rootData["accountAccess"].(map[string]any)
	}
	if access == nil {
		access, _ = row["accountAccess"].(map[string]any)
	}
	// message：row.message / row.msg / root.message / root.msg 都读——服务端
	// 既有 message 也有 msg 形态（外层 root 与 error 行都可能是它），只读
	// 一条会漏判 `{code:40302,msg:'账号…'}`。
	message := firstNonEmpty(
		lobsteraiRecordStr(row, "message"), lobsteraiRecordStr(row, "msg"),
		lobsteraiRecordStr(root, "message"), lobsteraiRecordStr(root, "msg"),
	)
	// 业务码：row.code / root.code / data.code / rootData.code（String 化后比对）。
	codeHit := false
	for _, src := range []map[string]any{row, root, data, rootData} {
		if src == nil {
			continue
		}
		switch v := src["code"].(type) {
		case string:
			if strings.TrimSpace(v) == "40302" {
				codeHit = true
			}
		case float64:
			if int64(v) == 40302 {
				codeHit = true
			}
		}
	}
	state := lobsteraiRecordStr(access, "state")
	warning := lobsteraiRestrictionWarningRe.MatchString(message)
	if !codeHit && state != "TEMP_RESTRICTED" && state != "BANNED" && state != "PERM_RESTRICTED" && !warning {
		return ""
	}
	// 恢复时刻：只接受**标有时区**的值（restrictedUntil 的 Z/±HH:MM 结尾，
	// 或文案里的 (UTC±HH:MM)），不按本机时区猜测。
	when := ""
	raw := lobsteraiRecordStr(access, "restrictedUntil")
	iso := ""
	if raw != "" && (strings.HasSuffix(raw, "Z") || regexp.MustCompile(`[+-]\d\d:\d\d$`).MatchString(raw)) {
		iso = raw
	} else if m := lobsteraiRestrictedUntilInTextRe.FindStringSubmatch(message); m != nil {
		iso = m[1] + "T" + m[2] + m[3]
	}
	if iso != "" {
		if at, err := time.Parse(time.RFC3339, iso); err == nil && at.After(time.Now()) {
			when = "，预计 " + at.UTC().Format("2006-01-02 15:04:05") + " UTC 恢复"
		}
	}
	return "LobsterAI 账号受限" + when + "。已暂停访问，请通过官方客户端或官网核实。"
}

// --- 错误输出脱敏（ref lobsteraiSafeMessage） ---

// lobsteraiRestrictionReasonFromText 是 lobsteraiRestrictionReason 的文本入口：
// 解析 JSON 字符串（SSE 错误帧 / HTTP 错误体），非 JSON 或解析失败返回 ""。
func lobsteraiRestrictionReasonFromText(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var parsed map[string]any
	if err := jsonUnmarshal([]byte(trimmed), &parsed); err != nil || parsed == nil {
		return ""
	}
	return lobsteraiRestrictionReason(parsed)
}

const lobsteraiSensitiveKeys = `access_token|refresh_token|accessToken|refreshToken|id_token|token|authorization|cookie|set-cookie|api_key|apiKey|secret|device_secret|deviceSecret|password|passwd|uid|user_id|userId|uuid|openid|unionid|session_id|sessionId|install_id|installId|device_id|deviceId`

var (
	lobsteraiSafeHTMLRe = regexp.MustCompile(`(?i)^\s*<!doctype\s+html\b|<\s*html\b|<\s*body\b|<\s*head\b`)
	// JSON 形态："key": "value"（键名命中敏感表 ⇒ 值打码）。
	lobsteraiSafeJSONQuotedRe = regexp.MustCompile(`(` + lobsteraiSensitiveKeys + `)"\s*:\s*"[^"]*"`)
	// JSON 形态（非字符串值）："key": value。
	lobsteraiSafeJSONRawRe = regexp.MustCompile(`(` + lobsteraiSensitiveKeys + `)"\s*:\s*[^,\s}\]]+`)
	// key=value / key:value 形态（RE2 无环视 ⇒ 用 (^|[^字符类]) 前缀模拟负向断言）。
	lobsteraiSafeKVRe = regexp.MustCompile(`(^|[^A-Za-z0-9_-])(` + lobsteraiSensitiveKeys + `)\s*([:=])\s*(?:Bearer\s+[^\s,;'"&}]+|[^\s,;'"&}]+)`)
	lobsteraiSafeBearerRe  = regexp.MustCompile(`Bearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	lobsteraiSafeJWTRe     = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	lobsteraiSafeEmailRe   = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	lobsteraiSafePhoneRe   = regexp.MustCompile(`(^|\D)(1[3-9]\d{9})(\D|$)`)
	lobsteraiSafeLongTokRe = regexp.MustCompile(`(^|[^A-Za-z0-9_-])([A-Za-z0-9_=-]{32,})([^A-Za-z0-9_-]|$)`)
	lobsteraiSafeCtrlRe    = regexp.MustCompile(`[\x00-\x1f\x7f]+`)
)

// lobsteraiSafeMessage 把上游错误文本翻成**可安全外显**的摘要：
//   - 非字符串/空/HTML 页 ⇒ fallback；
//   - JSON 信封 ⇒ 只取 code/message/msg/error 字段拼装（不透传整包）；
//   - 正则脱敏：控制字符、Bearer token、JWT、敏感键值（token/cookie/
//     api_key/secret/uid/user_id/uuid/session_id/device_id…）、email、
//     中国手机号、32+ 字符长令牌；
//   - 超长截断（默认 160 + 省略号）。
func lobsteraiSafeMessage(text, fallback string, maxLength int) string {
	if maxLength <= 0 {
		maxLength = 160
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return fallback
	}
	if lobsteraiSafeHTMLRe.MatchString(trimmed) {
		return fallback
	}
	source := trimmed
	if strings.HasPrefix(trimmed, "{") {
		var parsed map[string]any
		if err := jsonUnmarshal([]byte(trimmed), &parsed); err != nil || parsed == nil {
			return fallback
		}
		var parts []string
		if c, ok := parsed["code"]; ok {
			switch v := c.(type) {
			case string:
				parts = append(parts, "code="+v)
			case float64:
				parts = append(parts, "code="+strconv.FormatInt(int64(v), 10))
			}
		}
		if errRow, ok := parsed["error"].(map[string]any); ok {
			if em := lobsteraiRecordStr(errRow, "message"); em != "" {
				parts = append(parts, em)
			}
		}
		if es := lobsteraiRecordStr(parsed, "error"); es != "" {
			parts = append(parts, es)
		}
		if ms := lobsteraiRecordStr(parsed, "message"); ms != "" {
			parts = append(parts, ms)
		}
		if ms := lobsteraiRecordStr(parsed, "msg"); ms != "" {
			parts = append(parts, ms)
		}
		if len(parts) == 0 {
			return fallback
		}
		source = strings.Join(parts, " ")
	}
	sanitized := lobsteraiSafeCtrlRe.ReplaceAllString(source, " ")
	sanitized = strings.Join(strings.Fields(sanitized), " ")
	sanitized = lobsteraiSafeBearerRe.ReplaceAllString(sanitized, "Bearer [REDACTED]")
	sanitized = lobsteraiSafeJWTRe.ReplaceAllString(sanitized, "[REDACTED_TOKEN]")
	sanitized = lobsteraiSafeJSONQuotedRe.ReplaceAllString(sanitized, `"$1":"[REDACTED]"`)
	sanitized = lobsteraiSafeJSONRawRe.ReplaceAllString(sanitized, `"$1":"[REDACTED]"`)
	sanitized = lobsteraiSafeKVRe.ReplaceAllString(sanitized, `$1$2$3[REDACTED]`)
	sanitized = lobsteraiSafeEmailRe.ReplaceAllString(sanitized, "[REDACTED_EMAIL]")
	sanitized = lobsteraiSafePhoneRe.ReplaceAllString(sanitized, "$1[REDACTED_PHONE]$3")
	sanitized = lobsteraiSafeLongTokRe.ReplaceAllString(sanitized, "$1[REDACTED]$3")
	sanitized = strings.TrimSpace(sanitized)
	if sanitized == "" {
		return fallback
	}
	if len(sanitized) > maxLength {
		// 按 rune 截断，避免截在 UTF-8 序列中间。
		runes := []rune(sanitized)
		if len(runes) > maxLength {
			runes = runes[:maxLength]
		}
		sanitized = string(runes) + "…"
	}
	return sanitized
}

// --- policyBlocked 标记与访问门控 ---

// markLobsteraiPolicyBlocked 记录「上游账号受限」：写 policyBlockedAtMs /
// policyBlockedMessage（**绝不改写 Enabled**——手动停用是用户意图，上游
// 受限是服务端事实，两者不得互相覆盖），并触发桥接 Key 重同步（把该账号
// 移出选号池）。重复标记只更新消息、不重置时间戳。
func (m *Manager) markLobsteraiPolicyBlocked(accountID, reason string) {
	if accountID == "" || reason == "" {
		return
	}
	_ = m.UpdateAccount(accountID, func(a *Account) {
		if a.PolicyBlockedAtMs == 0 {
			a.PolicyBlockedAtMs = nowMillis()
		}
		a.PolicyBlockedMessage = reason
	})
	// 触发桥接重同步（与凭据写入同款钩子）：SyncKeys 会跳过受限账号。
	if m.onAccountCredentialed != nil {
		m.onAccountCredentialed("lobsterai")
	}
	if m.logger != nil {
		m.logger.Warn("[jethub] lobsterai 账号 %s 被上游标记受限：%s", accountID, reason)
	}
}

// handleLobsteraiRestriction 是受限错误的统一处理点：命中 ⇒ 标 policyBlocked
// 并返回安全文案错误；未命中 ⇒ 原样返回。err 里的服务端原文绝不外显。
func (m *Manager) handleLobsteraiRestriction(accountID string, err error) error {
	if err == nil {
		return nil
	}
	var re *lobsteraiRestrictionError
	if !errors.As(err, &re) {
		return err
	}
	m.markLobsteraiPolicyBlocked(accountID, re.Reason)
	return fmt.Errorf("%s", re.Reason)
}

// lobsteraiPolicyBlockedReason 返回账号的受限文案（未受限返回 ""）。
// ⚠️ 只看 policyBlockedAtMs——**绝不再看 enabled**：enabled=false 是用户
// 手动停用，只该影响自动选号；手动停用的账号仍要能查余额/签到/重测/后台
// 续期（这些入口不经过本门控）。
func lobsteraiPolicyBlockedReason(acc Account) string {
	if acc.PolicyBlockedAtMs > 0 && acc.PolicyBlockedMessage != "" {
		return acc.PolicyBlockedMessage
	}
	if acc.PolicyBlockedAtMs > 0 {
		return "LobsterAI 账号受限，已暂停访问。"
	}
	return ""
}

// --- 并发续期合并（ref a47852c runRefresh） ---

// lobsteraiRefreshGate 按 credentialRef 合并并发续期：同一账号的第二个续期
// 请求不重复发 HTTP，等第一个的结果；第一个成功 ⇒ 直接复用（合并），失败
// ⇒ 自己再走一次。Manager 级单例（Manager 生命周期内常驻）。
type lobsteraiRefreshGate struct {
	mu       sync.Mutex
	inflight map[string]*lobsteraiGateWait
}

var lobsteraiRefreshGates = &lobsteraiRefreshGate{inflight: map[string]*lobsteraiGateWait{}}

// lobsteraiGateWait 是一次在途续期的等待点：err 在 close(done) **之前**写入，
// 等待方在 <-done 之后读取（channel close 的 happens-before 保证可见性）。
// ⚠️ 必须用 close 广播而不是「单 send 多 receive」——多个等待方只有一个能
// 收到值，其余会永久阻塞（实测踩坑）。
type lobsteraiGateWait struct {
	done chan struct{}
	err  error
}

// do 合并执行 refresh：已有在途 ⇒ 等待其结果（成功则复用，不再发请求）。
func (g *lobsteraiRefreshGate) do(ref string, refresh func() error) error {
	g.mu.Lock()
	if ch, ok := g.inflight[ref]; ok {
		g.mu.Unlock()
		<-ch.done
		if ch.err == nil {
			return nil // 合并在途续期的成功结果
		}
		// 在途失败 ⇒ 自己再走一次（不直接抛，给本次调用一次机会）。
		return g.do(ref, refresh)
	}
	ch := &lobsteraiGateWait{done: make(chan struct{})}
	g.inflight[ref] = ch
	g.mu.Unlock()

	ch.err = refresh()

	g.mu.Lock()
	delete(g.inflight, ref)
	g.mu.Unlock()
	close(ch.done)
	return ch.err
}
