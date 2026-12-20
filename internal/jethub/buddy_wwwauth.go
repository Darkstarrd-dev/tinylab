package jethub

import (
	"fmt"
	"strings"
)

// WWW-Authenticate 解析（ref a783d35e / d82e01ce，上游 src/www-authenticate.ts
// 的 Go 移植）。
//
// ## 为什么需要它
//
// CodeBuddy 的网关（APISIX）在会话被撤销时，响应是 **HTML 401 错误页**
// （不是 JSON），真正的原因只在响应头里：
//
//	WWW-Authenticate: Bearer realm="copilot", error="invalid_token",
//	                 error_description="Session has been revoked, please login again"
//
// 只报「凭据已失效（HTTP 401），请重新登录」会丢掉「**会话已撤销**」这条
// 关键信息（用户会误以为是登录过期，反复刷新/重试）。
//
// ## 解析纪律
//
// 按 RFC 7235 的 auth-param 逐段扫描，**不用宽正则**（宽正则容易把整个头
// 甚至逗号后面的参数一起吞进值里）：
//   - 属性名大小写不敏感（`Error_Description` 也认）；
//   - 值可带引号（引号内允许逗号与反斜杠转义），也可不带引号；
//   - 头缺失 / 没有该参数 / 值为空 ⇒ 返回 ""（调用方按「拿不到」处理）。

// readWwwAuthenticateErrorDescription 从 `WWW-Authenticate` 取
// `error_description`（去引号）；取不到返回 ""。
func readWwwAuthenticateErrorDescription(header string) string {
	return readAuthParam(header, "error_description")
}

// describeCredentialFailure 把「凭据已失效」的状态码与响应头整理成可读原因。
//
//   - 401 / 403 默认就是凭据问题（网关的 HTML 错误页也走这里）；
//   - 读得到 `error_description` 就**附上上游原文**（排障唯一线索），并在
//     描述表明 revoked 时补一句「会话已撤销」—— 那是「过期」与「被撤销」
//     的区别。
func describeCredentialFailure(status int, wwwAuthHeader string) string {
	description := readWwwAuthenticateErrorDescription(wwwAuthHeader)
	if description == "" {
		return fmt.Sprintf("凭据已失效（HTTP %d），请重新登录该账号", status)
	}
	if strings.Contains(strings.ToLower(description), "revok") {
		return fmt.Sprintf("凭据已失效（HTTP %d，会话已撤销，请重新登录该账号）；服务端说明：%s", status, description)
	}
	return fmt.Sprintf("凭据已失效（HTTP %d），请重新登录该账号；服务端说明：%s", status, description)
}

// isAuthWhitespace HTTP 头里的空白（RFC 7230 的 OWS，外加行折叠字符）。
func isAuthWhitespace(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n'
}

// readAuthParam 在 auth 参数串里按**字面**查找一个参数值。
//
// 逐字符扫描而不是按逗号 split：引号内的逗号是值的一部分
// （`error_description="Session has been revoked, please login again"`）。
func readAuthParam(header, name string) string {
	target := strings.ToLower(name)
	index := 0
	for index < len(header) {
		// 跳过分隔符（逗号 / 空白）。
		for index < len(header) && (header[index] == ',' || isAuthWhitespace(header[index])) {
			index++
		}
		if index >= len(header) {
			break
		}
		// 读参数名：到 '='、',' 或空白为止。
		nameStart := index
		for index < len(header) && header[index] != '=' && header[index] != ',' && !isAuthWhitespace(header[index]) {
			index++
		}
		key := header[nameStart:index]
		if len(key) == 0 {
			index++
			continue
		}
		// 跳过空白后必须紧跟 '='；"Bearer" 这种 scheme token 没有 '=' ⇒ 原样跳过。
		for index < len(header) && isAuthWhitespace(header[index]) {
			index++
		}
		if index >= len(header) || header[index] != '=' {
			continue
		}
		index++
		for index < len(header) && isAuthWhitespace(header[index]) {
			index++
		}
		var value string
		if index < len(header) && header[index] == '"' {
			// 带引号：允许反斜杠转义，引号内逗号是值的一部分。
			index++
			var b strings.Builder
			for index < len(header) {
				ch := header[index]
				if ch == '\\' && index+1 < len(header) {
					b.WriteByte(header[index+1])
					index += 2
					continue
				}
				if ch == '"' {
					index++
					break
				}
				b.WriteByte(ch)
				index++
			}
			value = b.String()
		} else {
			// 不带引号：读到下一个逗号为止（HTTP token 本来就允许分号等字符）。
			valueStart := index
			for index < len(header) && header[index] != ',' {
				index++
			}
			value = strings.TrimSpace(header[valueStart:index])
		}
		if strings.ToLower(key) == target {
			trimmed := strings.TrimSpace(value)
			if trimmed != "" {
				return trimmed
			}
			// 值为空 ⇒ 当没拿到（与上游同款：不继续猜）。
			return ""
		}
	}
	return ""
}