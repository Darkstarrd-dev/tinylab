package jethub

// 续期失败的结构化终态判据 + 通用 per-(provider, credentialRef) 串行锁 +
// 动态模型目录缓存失效注册表（对齐上游 src/refresh-failure.ts 与 catalog-refresher）。
//
// 为什么必须收口为单点实现：
//   1. 早期 qoder/cline/codely/buddy 各自手写终态判断，把任意非 2xx（含 502/503/429/
//      证书抖动）直接写死 Refreshable=false（单向门），一次抖动永久废号；
//   2. 只有 codearts/officeace/accio 有 per-ref 串行锁，其余 12 家并发刷新必撞
//      一次性 refresh_token 竞争；
//   3. 每新增一家动态目录都要手改两处 switch（RefreshAllCatalogs + API ?refresh=1），
//      导致 codely 漏接线。改为注册表后结构性免疫漏接。

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
)

// refreshLockFor 返回指定 (provider, credentialRef) 的独占互斥锁，防止并发续期
// 消费同一枚一次性 refresh_token 导致 "1 成功 N invalid_grant"。
func (m *Manager) refreshLockFor(provider, ref string) *sync.Mutex {
	key := provider + "\x00" + ref
	actual, _ := m.refreshLocks.LoadOrStore(key, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

// isRefreshTransportError 判断是否为传输层失败（连不上 / DNS / 证书 / 超时 / 取消）。
// 传输层失败**绝不可**被判定为 refresh_token 终态失效（例如 `certificate has expired`
// 虽含 `expired` 字样，实为代理/证书故障）。
func isRefreshTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"connection reset", "connection refused", "no such host",
		"eof", "broken pipe", "certificate", "self-signed",
		"unable to verify", "tls handshake", "i/o timeout",
		"context canceled", "context deadline exceeded",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// extractOAuthErrorCode 从 OAuth / 业务 JSON 响应体中提取结构化错误码字符串。
func extractOAuthErrorCode(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return ""
	}
	for _, key := range []string{"error", "error_code", "code"} {
		switch v := doc[key].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			if v != 0 {
				return strings.TrimSuffix(strings.TrimSuffix(jsonNumberStr(v), ".0"), ".")
			}
		}
	}
	return ""
}

func jsonNumberStr(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// isTerminalRefreshHTTP 按上游 src/refresh-failure.ts 判据判断一次 HTTP 续期响应
// 是否确凿属于 refresh_token 终态失效（宁可漏判，绝不误判标死健康账号）：
//   1. 5xx / 429 / 408 ⇒ 一律非终态（服务端/网关/限流抖动）；
//   2. 401（客户端认证或瞬态鉴权异常）默认非终态，除非带明确的额外终态码；
//   3. 400/403 下识别标准 OAuth `invalid_grant` 或调用方声明的渠道专属终态业务码。
func isTerminalRefreshHTTP(status int, body []byte, extraTerminalCodes ...string) bool {
	if status >= 500 || status == 429 || status == 408 || status < 400 {
		return false
	}
	code := strings.ToLower(extractOAuthErrorCode(body))
	if code == "invalid_grant" || code == "expiredrefreshtoken" || code == "sts5.1806" {
		return true
	}
	for _, extra := range extraTerminalCodes {
		if extra == "" {
			continue
		}
		el := strings.ToLower(extra)
		if code != "" && code == el {
			return true
		}
		// 仅对明确的非泛词业务码（非 401 时）允许正文结构化子串兜底
		if status != 401 && len(el) >= 5 && strings.Contains(strings.ToLower(string(body)), el) {
			return true
		}
	}
	return false
}

// ── 动态模型目录缓存失效统一注册表 ──

var (
	catalogInvalidatorsMu sync.RWMutex
	catalogInvalidators   = map[string]func(){}
)

// RegisterCatalogInvalidator 登记一个动态模型目录 provider 的缓存清理函数。
// 供 API `?refresh=1` 与定时 `RefreshAllCatalogs` 统一遍历，杜绝漏接。
func RegisterCatalogInvalidator(provider string, fn func()) {
	if provider == "" || fn == nil {
		return
	}
	catalogInvalidatorsMu.Lock()
	catalogInvalidators[provider] = fn
	catalogInvalidatorsMu.Unlock()
}

// InvalidateCatalogCache 清理单个 provider 的远端模型目录缓存；空串清理全部。
func InvalidateCatalogCache(provider string) {
	catalogInvalidatorsMu.RLock()
	if provider != "" {
		fn := catalogInvalidators[provider]
		catalogInvalidatorsMu.RUnlock()
		if fn != nil {
			fn()
		}
		return
	}
	fns := make([]func(), 0, len(catalogInvalidators))
	for _, fn := range catalogInvalidators {
		fns = append(fns, fn)
	}
	catalogInvalidatorsMu.RUnlock()
	for _, fn := range fns {
		fn()
	}
}

// DynamicCatalogProviders 返回所有已注册远端模型目录缓存清理器的 provider 列表。
func DynamicCatalogProviders() []string {
	catalogInvalidatorsMu.RLock()
	defer catalogInvalidatorsMu.RUnlock()
	out := make([]string, 0, len(catalogInvalidators))
	for p := range catalogInvalidators {
		out = append(out, p)
	}
	return out
}
