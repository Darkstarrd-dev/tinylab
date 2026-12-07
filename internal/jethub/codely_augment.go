package jethub

// Codely 推理出站：先换发 sk- CLI key，再按官方算法签名（ref
// src/codely-adapter.ts 的 HTTP 自签直连路径）。
//
// ⚠️ 签名 key 与 Bearer 必须**成对同源**：用 A 的 key 签名配 B 的 Bearer 会
// 401（ref 实测）。故每次推理都重新换发，不缓存跨账号。
//
// ⚠️ 换发端点失败要分档（ref 2026-10-22 A1）：401/403 是账号凭据真的坏了
// （重新登录）；网络/5xx/429 只是上游此刻不好 —— 后者**绝不能**记成账号冷却
// （一次 DNS 抖动曾把整池锁到次日 0 点）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/upstreamerr"
)

// codelyAugment implements RequestAugmenterFunc.
func (m *Manager) codelyAugment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	cred, err := m.codelyCredentialFor(keyID)
	if err != nil {
		return nil, err
	}
	result := m.FetchCodelyCLIKey(r.Context(), cred.AccessToken)
	// 换发遇 401/403 时若持有 refresh_token，先按需续期一次再重换（避免短时过期直接 502）。
	if result.Kind == "credential" && cred.RefreshToken != "" {
		if rerr := m.RefreshCodelyAccount(r.Context(), keyID); rerr == nil {
			if fresh, ferr := m.codelyCredentialFor(keyID); ferr == nil && fresh.AccessToken != "" {
				result = m.FetchCodelyCLIKey(r.Context(), fresh.AccessToken)
			}
		}
	}
	switch result.Kind {
	case "ok":
		headers := codelySignedHeaders(result.Key, r.URL.String(), codelySessionID(keyID), time.Now())
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		return body, nil
	case "credential":
		return nil, fmt.Errorf("Codely 凭据失效（HTTP %d）：请在 Free Hub 重新登录该账号", result.Status)
	case "malformed":
		return nil, fmt.Errorf("Codely 换发 CLI key 响应异常：%s（上游协议可能已变更）", result.Reason)
	default:
		return nil, fmt.Errorf("Codely 换发 CLI key 暂时失败：%s（上游/网络问题，请稍后重试；未记为账号冷却）",
			firstNonEmpty(result.Reason, fmt.Sprintf("HTTP %d", result.Status)))
	}
}

// codelySessionID derives a stable per-account LiteLLM session id (required
// header; not part of the signature).
func codelySessionID(keyID string) string {
	return chatSessionID("jethub-codely:" + keyID)
}

// ── 402 团队级 vs 账号级预算耗尽判别（ref 7ddf5029 / c18b3a03） ──

var (
	codelyReqIDRe  = regexp.MustCompile(`(?i)(?:request[_-]?id|trace[_-]?id|instance)\s*[:=]\s*["']?[a-z0-9._-]+["']?`)
	codelyFloatRe  = regexp.MustCompile(`\b\d+\.\d{2,}\b`)
	codely402Mu    sync.Mutex
	codelyLast402  struct {
		model     string
		accountID string
		signature string
		at        time.Time
	}
)

// normalizeCodely402Signature 剥离 request_id/instance 并将浮点归成 6 位有效数字，
// 用于比对两个不同账号是否撞到了同一堵团队级 budget_exceeded 墙。
func normalizeCodely402Signature(raw string) string {
	s := codelyReqIDRe.ReplaceAllString(strings.TrimSpace(raw), "")
	s = codelyFloatRe.ReplaceAllStringFunc(s, func(tok string) string {
		if f, err := strconv.ParseFloat(tok, 64); err == nil {
			return strconv.FormatFloat(f, 'g', 6, 64)
		}
		return tok
	})
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// codelyInterceptResponse classifies the inference response.
//
// 402 = points budget exhausted:
//   - 单账号命中 → BillingLockError 锁至 UTC+8 次日 24:00 并切号；
//   - 短时间内（60s）两个不同账号命中归一化一致的 `budget_exceeded` 报文
//     （ref 7ddf5029/c18b3a03）→ 判为团队级预算耗尽，停止继续锁号（归一化为 400 硬停），
//     并清除上一账号的误锁标记。
func (m *Manager) codelyInterceptResponse(resp *http.Response, keyID, upstreamModel string) (int64, error) {
	if resp.StatusCode != http.StatusPaymentRequired {
		return 0, nil
	}
	rawBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	bodyText := strings.TrimSpace(string(rawBytes))
	lower := strings.ToLower(bodyText)

	if strings.Contains(lower, "budget_exceeded") || strings.Contains(lower, "budget exceeded") {
		sig := normalizeCodely402Signature(bodyText)
		now := time.Now()
		codely402Mu.Lock()
		isTeam := codelyLast402.signature != "" &&
			codelyLast402.signature == sig &&
			codelyLast402.model == upstreamModel &&
			codelyLast402.accountID != keyID &&
			now.Sub(codelyLast402.at) <= 60*time.Second
		prevAcc := codelyLast402.accountID
		codelyLast402.model = upstreamModel
		codelyLast402.accountID = keyID
		codelyLast402.signature = sig
		codelyLast402.at = now
		codely402Mu.Unlock()

		if isTeam {
			if prevAcc != "" {
				_ = m.ClearAccountModelRateLimit(prevAcc, upstreamModel)
			}
			// 归一化为 400 pass-through，避免连坐锁死整个账号池。
			resp.StatusCode = http.StatusBadRequest
			resp.Header.Set("Content-Type", "application/json")
			resp.Header.Del("Content-Length")
			msg := fmt.Sprintf("codely: 团队级积分预算已耗尽（多账号命中同一 budget_exceeded 响应，不会继续锁定其余账号）：%.200s", bodyText)
			payload, _ := json.Marshal(map[string]any{"error": map[string]any{"message": msg, "type": "team_budget_exceeded"}})
			resp.Body = io.NopCloser(bytes.NewReader(payload))
			return 0, nil
		}
	}

	return 0, &upstreamerr.BillingLockError{
		Until:  time.UnixMilli(NextUtc8DayStartMs(nowMillis())),
		Reason: fmt.Sprintf("codely: 积分预算已用尽（402）→ 标记 %s 至 UTC+8 次日 24:00 并切号", upstreamModel),
	}
}
