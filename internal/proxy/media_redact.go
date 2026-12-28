// Package proxy — media_redact.go
//
// 统一媒体净化器：多模态/图像/视频/音频/PDF/multipart/二进制内容在进入
// usage.RingBuffer、harness.TraceCache 与 writeRequestLog 落盘之前，必须
// 经过本文件的 RedactBodyForTrace 净化并截断。设计目标：
//
//  1. 覆盖所有媒体载体：data: URL（image/*、video/*、audio/*、
//     application/pdf）、Anthropic source.data、Google inline_data.data、
//     b64_json、multipart/form-data 文件部件、二进制响应体、SSE 流中
//     内嵌的长 base64 串。
//  2. 净化后的体积受控：媒体串替换为定长占位符（不保留内容），整体
//     载荷再经 tracePayloadMaxBytes 截断信封兜底。
//  3. 绝不破坏调用方：本文件只读输入、返回新切片，任何解析失败都
//     降级为保守路径（正则扫荡 + 截断），绝不 panic。
package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"regexp"
	"strings"
	"unicode/utf8"
)

// tracePayloadMaxBytes 是单个净化后载荷（请求体或响应体）的兜底体积上限。
// 分层预算：媒体 blob 净化（本文件，无大小阈值）→ captureBody 的
// maxCapturedBodyBytes（256 KiB，ring 有效预算 + 截断信封）→ 本兜底
// （1 MiB，拦截病态大体的最后一道闸）。兜底值必须高于 captureBody 预算，
// 否则会抢先破坏流式捕获信封（totalBytes/truncated 标记）的语义。
const tracePayloadMaxBytes = 1 << 20

// redactedBlobMarker 是媒体内容被移除后的定长占位符模板（%d = 原始字节数）。
// 只含 JSON 安全字符，替换进 JSON 字符串值不会破坏结构。
const redactedBlobMarker = "[redacted:%d bytes]"

var (
	// dataURLAllRegex 匹配任意 MIME 的 data:...;base64,<payload> URL。
	dataURLAllRegex = regexp.MustCompile(`data:([a-zA-Z0-9!#$&^_.+-]+/[a-zA-Z0-9!#$&^_.+-]+)?;base64,([A-Za-z0-9+/=]+)`)
	// b64JSONFieldRegex 匹配 "b64_json":"<payload>"（与 recorder.go 的
	// maskBase64Images 同形，但覆盖所有媒体字段值）。
	b64JSONFieldRegex = regexp.MustCompile(`"b64_json"\s*:\s*"([A-Za-z0-9+/=]{64,})"`)
	// quotedBase64RunRegex 匹配 JSON/SSE 文本中带引号的超长纯 base64 串
	// （覆盖 inline_data.data、source.data、视频帧 base64 等任意键名）。
	// 注意：Go RE2 的重上限为 1000，不能用 {4096,}。
	quotedBase64RunRegex = regexp.MustCompile(`"([A-Za-z0-9+/]{1000,}={0,2})"`)
)

// RedactBodyForTrace 在捕获体进入 usage.RingBuffer / harness.TraceCache /
// writeRequestLog 之前统一净化媒体与二进制内容并截断。
//
// contentType 是上游/客户端声明的 Content-Type（可空）：二进制媒体类型
// 直接整体替换为占位符；JSON 体走结构化遍历（source.data /
// inline_data.data / b64_json / data URL / 超长 base64 串）；其余（SSE 流、
// multipart、裸文本）走正则扫荡 + multipart 部件净化。任何一步失败都
// 降级到下一步，最终一律经过体积截断。
func RedactBodyForTrace(body []byte, contentType string) []byte {
	if len(body) == 0 {
		return body
	}
	// 1. 二进制内容类型：整体占位（图像/视频/音频/PDF/压缩包/字体等）。
	if isBinaryContentType(contentType) {
		return []byte(fmt.Sprintf("[binary %s: "+redactedBlobMarker+"]", baseMimeType(contentType), len(body)))
	}
	// 2. multipart/form-data：逐部件净化（文件部件整体占位，文本部件保留）。
	if isMultipartContentType(contentType) || sniffMultipart(body) {
		if out, ok := redactMultipart(body, contentType); ok {
			return truncateTracePayload(out)
		}
	}
	// 3. JSON 体：结构化遍历净化媒体字段。
	if isJSONBody(body) {
		if out, ok := redactJSONMedia(body); ok {
			body = out
		}
	}
	// 4. 正则扫荡：data URL / b64_json / 带引号超长 base64（SSE 流与非
	//    JSON 残体）。替换串只含 JSON 安全字符，不会破坏结构。
	body = redactBase64Runs(body)
	// 5. 体积截断兜底。
	return truncateTracePayload(body)
}

// isBinaryContentType 报告 Content-Type 是否为不应保留字节的二进制媒体。
func isBinaryContentType(contentType string) bool {
	mt := baseMimeType(contentType)
	if mt == "" {
		return false
	}
	switch {
	case strings.HasPrefix(mt, "image/"),
		strings.HasPrefix(mt, "video/"),
		strings.HasPrefix(mt, "audio/"),
		strings.HasPrefix(mt, "font/"):
		return true
	}
	switch mt {
	case "application/pdf", "application/octet-stream", "application/zip",
		"application/gzip", "application/x-7z-compressed", "application/x-rar-compressed",
		"application/wasm", "application/grpc", "application/proto":
		return true
	}
	return false
}

// baseMimeType 提取 Content-Type 的 MIME 主类型（去参数、小写）。
func baseMimeType(contentType string) string {
	if contentType == "" {
		return ""
	}
	if mt, _, err := mime.ParseMediaType(contentType); err == nil {
		return strings.ToLower(mt)
	}
	// 解析失败时取分号前的裸串。
	if i := strings.IndexByte(contentType, ';'); i >= 0 {
		contentType = contentType[:i]
	}
	return strings.ToLower(strings.TrimSpace(contentType))
}

func isMultipartContentType(contentType string) bool {
	return strings.HasPrefix(baseMimeType(contentType), "multipart/")
}

// sniffMultipart 在无 Content-Type 时按字节特征嗅探 multipart 体
// （以 "--" 边界行开头且含 form-data 部件头）。
func sniffMultipart(body []byte) bool {
	if len(body) < 32 || body[0] != '-' || body[1] != '-' {
		return false
	}
	head := body
	if len(head) > 4096 {
		head = head[:4096]
	}
	return bytes.Contains(head, []byte("Content-Disposition: form-data")) ||
		bytes.Contains(head, []byte("content-disposition: form-data"))
}

// isJSONBody 报告体是否为 JSON 对象/数组（忽略前导空白）。
func isJSONBody(body []byte) bool {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

// redactJSONMedia 对 JSON 体做结构化遍历：媒体键（b64_json、Anthropic
// source.data、Google inline_data.data）与 data URL / 超长 base64 字符串
// 值替换为占位符。返回 false 表示解析失败（调用方降级）。
func redactJSONMedia(body []byte) ([]byte, bool) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, false
	}
	out := redactJSONValue(v, "")
	marshaled, err := json.Marshal(out)
	if err != nil {
		return nil, false
	}
	return marshaled, true
}

// redactJSONValue 递归遍历 JSON 值；key 是当前值所在键名（小写比较用）。
func redactJSONValue(v any, key string) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			lk := strings.ToLower(k)
			switch {
			case lk == "b64_json":
				if s, ok := val.(string); ok && len(s) >= 64 {
					out[k] = fmt.Sprintf(redactedBlobMarker, len(s))
					continue
				}
			case lk == "source":
				// Anthropic 图片块：{"type":"base64","media_type":"image/*","data":"..."}
				if sm, ok := val.(map[string]any); ok {
					out[k] = redactAnthropicSource(sm)
					continue
				}
			case lk == "inline_data", lk == "inlinedata":
				// Google 原生内联数据：{"mime_type":"image/*","data":"..."}
				if im, ok := val.(map[string]any); ok {
					out[k] = redactGoogleInlineData(im)
					continue
				}
			}
			out[k] = redactJSONValue(val, k)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = redactJSONValue(val, key)
		}
		return out
	case string:
		return redactStringValue(t, key)
	default:
		return v
	}
}

// redactAnthropicSource 净化 Anthropic base64 图片源块。
func redactAnthropicSource(sm map[string]any) map[string]any {
	out := make(map[string]any, len(sm))
	for k, v := range sm {
		if strings.EqualFold(k, "data") {
			if s, ok := v.(string); ok {
				out[k] = fmt.Sprintf(redactedBlobMarker, len(s))
				continue
			}
		}
		out[k] = v
	}
	return out
}

// redactGoogleInlineData 净化 Google inline_data / inlineData 块。
func redactGoogleInlineData(im map[string]any) map[string]any {
	out := make(map[string]any, len(im))
	for k, v := range im {
		if strings.EqualFold(k, "data") {
			if s, ok := v.(string); ok {
				out[k] = fmt.Sprintf(redactedBlobMarker, len(s))
				continue
			}
		}
		out[k] = v
	}
	return out
}

// redactStringValue 净化单个字符串值：data URL 保留 MIME 前缀、移除载荷；
// 超长纯 base64 串（视频/音频帧等任意键名）整体占位。
func redactStringValue(s, key string) string {
	if strings.Contains(s, ";base64,") {
		return dataURLAllRegex.ReplaceAllStringFunc(s, func(m string) string {
			sub := dataURLAllRegex.FindStringSubmatch(m)
			payload := sub[2]
			mimePart := sub[1]
			if mimePart == "" {
				mimePart = "application/octet-stream"
			}
			return fmt.Sprintf("data:%s;base64,"+redactedBlobMarker, mimePart, len(payload))
		})
	}
	// 超长 base64 形态串（无 data: 前缀，任意键名）：仅当具备真实
	// base64 的字符类分布特征才替换，避免误伤 "aaaa…" 一类重复文本。
	if looksLikeBase64Blob(s) {
		return fmt.Sprintf(redactedBlobMarker, len(s))
	}
	_ = key
	return s
}

// looksLikeBase64Blob 报告字符串是否像真实媒体 base64 载荷：整体为
// base64 字符集、长度 ≥ 4096、且至少包含 3 个字符类（大写/小写/数字/
// 符号）。重复字符文本（如 "aaaa…"）字符类单一，绝不误伤。
func looksLikeBase64Blob(s string) bool {
	if len(s) < 4096 {
		return false
	}
	seenUpper, seenLower, seenDigit, seenSym := false, false, false, false
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			seenUpper = true
		case c >= 'a' && c <= 'z':
			seenLower = true
		case c >= '0' && c <= '9':
			seenDigit = true
		case c == '+', c == '/', c == '=':
			seenSym = true
		default:
			return false
		}
	}
	classes := 0
	for _, seen := range []bool{seenUpper, seenLower, seenDigit, seenSym} {
		if seen {
			classes++
		}
	}
	return classes >= 3
}

// redactBase64Runs 对（可能非 JSON 的）字节做正则扫荡：data URL、
// b64_json 字段、带引号超长 base64 串。替换串只含 JSON 安全字符。
func redactBase64Runs(body []byte) []byte {
	body = dataURLAllRegex.ReplaceAllFunc(body, func(m []byte) []byte {
		sub := dataURLAllRegex.FindSubmatch(m)
		payload := sub[2]
		mimePart := sub[1]
		if len(mimePart) == 0 {
			mimePart = []byte("application/octet-stream")
		}
		out := append([]byte("data:"), mimePart...)
		out = append(out, []byte(";base64,"+fmt.Sprintf(redactedBlobMarker, len(payload)))...)
		return out
	})
	body = b64JSONFieldRegex.ReplaceAllFunc(body, func(m []byte) []byte {
		sub := b64JSONFieldRegex.FindSubmatch(m)
		return []byte(`"b64_json":"` + fmt.Sprintf(redactedBlobMarker, len(sub[1])) + `"`)
	})
	body = quotedBase64RunRegex.ReplaceAllFunc(body, func(m []byte) []byte {
		// m 形如 "<payload>"；保留引号，替换载荷。
		payload := m[1 : len(m)-1]
		// 与 redactStringValue 同一启发式：字符类分布不像真实 base64
		// 的长串（重复文本）不动，避免误伤普通长文本/SSE 内容。
		if !looksLikeBase64Blob(string(payload)) {
			return m
		}
		return []byte(`"` + fmt.Sprintf(redactedBlobMarker, len(payload)) + `"`)
	})
	return body
}

// redactMultipart 逐部件净化 multipart/form-data 体：带 filename 或
// 二进制 Content-Type 的部件整体占位；文本部件保留（单部件限 8 KiB）。
// 返回 ok=false 表示解析失败（调用方降级到正则扫荡）。
func redactMultipart(body []byte, contentType string) ([]byte, bool) {
	boundary := ""
	if mt, params, err := mime.ParseMediaType(contentType); err == nil &&
		strings.HasPrefix(strings.ToLower(mt), "multipart/") {
		boundary = params["boundary"]
	}
	if boundary == "" {
		// 无 Content-Type 参数：从体首行嗅探边界（"--<boundary>"）。
		firstLine := body
		if i := bytes.IndexByte(firstLine, '\n'); i >= 0 {
			firstLine = firstLine[:i]
		}
		firstLine = bytes.TrimRight(firstLine, "\r")
		if len(firstLine) > 2 && firstLine[0] == '-' && firstLine[1] == '-' {
			boundary = string(firstLine[2:])
		}
	}
	if boundary == "" {
		return nil, false
	}
	dashBoundary := []byte("--" + boundary)
	partEnd := []byte("\r\n" + string(dashBoundary))

	var out bytes.Buffer
	rest := body
	for {
		idx := bytes.Index(rest, dashBoundary)
		if idx < 0 {
			// 没有更多边界：剩余部分原样写出（保守）。
			out.Write(rest)
			break
		}
		out.Write(rest[:idx])
		after := rest[idx+len(dashBoundary):]
		// 结束边界 "--<boundary>--"。
		if len(after) >= 2 && after[0] == '-' && after[1] == '-' {
			out.WriteString("--" + boundary + "--")
			break
		}
		after = bytes.TrimPrefix(after, []byte("\r\n"))
		// 部件头与体以空行（CRLF CRLF）分隔。
		sep := bytes.Index(after, []byte("\r\n\r\n"))
		if sep < 0 {
			// 畸形部件：原样写出并停止，绝不越界。
			out.Write(after)
			break
		}
		headers := after[:sep]
		payloadAndRest := after[sep+4:]
		var payload []byte
		if end := bytes.Index(payloadAndRest, partEnd); end >= 0 {
			payload = payloadAndRest[:end]
			payloadAndRest = payloadAndRest[end:]
		} else {
			payload = payloadAndRest
			payloadAndRest = nil
		}
		out.Write(headers)
		out.WriteString("\r\n\r\n")
		out.Write(redactMultipartPart(headers, payload))
		if payloadAndRest == nil {
			break
		}
		// payloadAndRest 以 "\r\n--boundary" 开头，下一轮迭代自然衔接。
		rest = payloadAndRest
	}
	return out.Bytes(), true
}

// redactMultipartPart 按部件头决定保留或占位部件体。
func redactMultipartPart(headers, payload []byte) []byte {
	hl := strings.ToLower(string(headers))
	hasFilename := strings.Contains(hl, "filename=")
	binaryCT := false
	if i := strings.Index(hl, "content-type:"); i >= 0 {
		rest := hl[i+len("content-type:"):]
		if j := strings.IndexAny(rest, "\r\n"); j >= 0 {
			rest = rest[:j]
		}
		ct := strings.TrimSpace(rest)
		binaryCT = isBinaryContentType(ct)
	}
	if hasFilename || binaryCT {
		name := multipartFieldName(headers)
		return []byte(fmt.Sprintf("[file part redacted: field=%s "+redactedBlobMarker+"]", name, len(payload)))
	}
	// 文本部件：保留前 8 KiB。
	const keep = 8 << 10
	if len(payload) > keep {
		return append(append([]byte{}, payload[:keep]...), []byte(fmt.Sprintf("\n[part truncated: kept %d of %d bytes]", keep, len(payload)))...)
	}
	return payload
}

// multipartFieldName 从部件头提取 form-data 字段名（找不到返回 "?"）。
func multipartFieldName(headers []byte) string {
	hl := strings.ToLower(string(headers))
	i := strings.Index(hl, `name="`)
	if i < 0 {
		return "?"
	}
	rest := string(headers)[i+len(`name="`):]
	if j := strings.IndexByte(rest, '"'); j >= 0 {
		return rest[:j]
	}
	return "?"
}

// truncateUTF8Prefix 将字节切片截断至不超过 max 字节，同时保证不腰斩
// 多字节 UTF-8 字符的中间字节（最多向前退 3 字节）。
func truncateUTF8Prefix(b []byte, max int) []byte {
	if max <= 0 {
		return nil
	}
	if len(b) <= max {
		return b
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	return b[:cut]
}

// trimIncompleteUTF8Tail 裁剪切片尾部可能因按字节截断而残留的不完整 UTF-8
// 字节序列（例如流式 cappedBodyBuffer 按字节填满时的最后 1–3 字节）。
func trimIncompleteUTF8Tail(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	// 从末尾向前最多检查 3 字节，定位最后一个 UTF-8 起始字节。
	start := len(b) - 1
	for i := 0; i < 3 && start > 0 && !utf8.RuneStart(b[start]); i++ {
		start--
	}
	if !utf8.FullRune(b[start:]) {
		return b[:start]
	}
	return b
}

// truncateTracePayload 将净化后的载荷截断到 tracePayloadMaxBytes 以内，
// 附加定长截断标记（只含 JSON 安全字符），保证不截断 UTF-8 多字节字符。
func truncateTracePayload(body []byte) []byte {
	if len(body) <= tracePayloadMaxBytes {
		return body
	}
	keep := tracePayloadMaxBytes - 96
	head := truncateUTF8Prefix(body, keep)
	marker := []byte(fmt.Sprintf("\n...[trace payload truncated: kept %d of %d bytes]", len(head), len(body)))
	out := make([]byte, 0, len(head)+len(marker))
	out = append(out, head...)
	out = append(out, marker...)
	return out
}
