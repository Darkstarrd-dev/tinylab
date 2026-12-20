// auth.go — Harness 端口的鉴权与防 DNS Rebinding 中间件。
//
// 独立于 Web UI 的 Cookie/CSRF 体系：
//   - Host 与（若存在）Origin 必须为 127.0.0.1 / localhost / [::1]，
//     否则 401 UNAUTHORIZED（防 DNS Rebinding：攻击者域名解析到本机时
//     Host 头会是攻击者域名）。
//   - harness.token 非空：Authorization: Bearer <token> 常量时间校验。
//   - security.passwordEnabled == true && token 为空：Fail-Closed
//     （401 AUTH_TOKEN_REQUIRED）——管理 UI 有密码时 AI 端口绝不裸奔。
//   - 两者皆空：本机零配置直连。
package harness

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// allowedHosts 是防 DNS Rebinding 的主机名白名单（端口无关）。
var allowedHosts = map[string]bool{
	"127.0.0.1": true,
	"localhost": true,
	"[::1]":     true,
	"::1":       true,
}

// authConfigProvider 向中间件提供实时鉴权配置（settings PATCH 热生效）。
type authConfigProvider interface {
	// HarnessToken 返回当前 token（空 = 未配置）。
	HarnessToken() string
	// PasswordEnabled 报告管理 UI 密码保护是否开启。
	PasswordEnabled() bool
}

// AuthMiddleware 构造 Harness 路由的鉴权中间件。cfgFn 返回实时配置；
// cfgFn 为 nil 时等价于"无 token + 密码未开启"（本机零配置直连）。
func AuthMiddleware(cfgFn func() (token string, passwordEnabled bool)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 1. Host 白名单（防 DNS Rebinding）。
			if !hostAllowed(r) {
				writeAuthError(w, NewAPIError(ErrCodeUnauthorized, "host not allowed (loopback only)"))
				return
			}
			// 2. Origin 白名单（若存在；浏览器跨站发起时拦截）。
			if origin := r.Header.Get("Origin"); origin != "" && !originAllowed(origin) {
				writeAuthError(w, NewAPIError(ErrCodeUnauthorized, "origin not allowed (loopback only)"))
				return
			}
			// 3. token / fail-closed 判定。
			token, passwordEnabled := "", false
			if cfgFn != nil {
				token, passwordEnabled = cfgFn()
			}
			if passwordEnabled && token == "" {
				// Fail-Closed：管理 UI 有密码保护时，AI 端口必须显式配置 token。
				writeAuthError(w, NewAPIError(ErrCodeAuthTokenRequired,
					"password protection is enabled; set harness.token to authorize AI endpoints"))
				return
			}
			if token != "" {
				given := bearerToken(r)
				// 常量时间比较，杜绝时序侧信道。
				if subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
					writeAuthError(w, NewAPIError(ErrCodeUnauthorized, "invalid or missing bearer token"))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// hostAllowed 报告请求 Host 是否为本机回环地址。
func hostAllowed(r *http.Request) bool {
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	if host == "" {
		return false
	}
	// 去掉端口。
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return allowedHosts[strings.ToLower(host)]
}

// originAllowed 报告 Origin 头是否指向本机回环地址。
func originAllowed(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return allowedHosts[strings.ToLower(host)]
}

// bearerToken 提取 Authorization: Bearer <token> 的 token（缺失返回 ""）。
func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return ""
	}
	const prefix = "Bearer "
	if len(auth) > len(prefix) && strings.EqualFold(auth[:len(prefix)], prefix) {
		return strings.TrimSpace(auth[len(prefix):])
	}
	// 兼容裸 token（无 Bearer 前缀）——仅当整串不像其他方案时。
	if !strings.Contains(auth, " ") {
		return strings.TrimSpace(auth)
	}
	return ""
}

// writeAuthError 以统一信封写出 401。
func writeAuthError(w http.ResponseWriter, e *APIError) {
	writeEnvelope(w, e.Status(), Envelope{OK: false, Error: e})
}
