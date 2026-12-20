// multipart.go — multipart/form-data 请求体的 model 字段提取与重写。
//
// 图像编辑（/v1/images/edits）等接口以 multipart/form-data 提交：代理
// 不做 JSON 解析（parsed=nil，请求体原样转发），但仍需要 model 字段
// 完成路由（前缀→Provider、别名→真实模型），并把解析结果重写回请求体，
// 与 JSON 路径的 parsed["model"] 重写语义保持一致。
//
// 实现为字节级定位（不重新编码 multipart）：找到 name="model" 部件的
// 值区间（头部空行之后、下一个边界之前），整体替换为新值。 multipart
// 边界分隔行独立成行，值长度变化不影响结构。
package proxy

import (
	"bytes"
	"errors"
	"mime"
	"strings"
)

// multipartModelField 从 multipart 体中提取 name="model" 字段的值。
// 找不到返回空串（调用方报 missing 'model'）；体无法解析返回错误。
func multipartModelField(body []byte, contentType string) (string, error) {
	boundary, err := multipartBoundary(body, contentType)
	if err != nil {
		return "", err
	}
	span, ok := findModelFieldSpan(body, boundary)
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(string(body[span[0]:span[1]])), nil
}

// rewriteMultipartModelField 把 multipart 体中 name="model" 字段的值替换
// 为 newModel。找不到 model 字段时原样返回（上游自行决定）；newModel 为空
// 时不做任何修改。
func rewriteMultipartModelField(body []byte, contentType, newModel string) ([]byte, error) {
	if newModel == "" {
		return body, nil
	}
	boundary, err := multipartBoundary(body, contentType)
	if err != nil {
		return nil, err
	}
	span, ok := findModelFieldSpan(body, boundary)
	if !ok {
		return body, nil
	}
	out := make([]byte, 0, len(body)-(span[1]-span[0])+len(newModel))
	out = append(out, body[:span[0]]...)
	out = append(out, newModel...)
	out = append(out, body[span[1]:]...)
	return out, nil
}

// multipartBoundary 从 Content-Type 参数提取边界；缺失时从体首行嗅探
// （"--<boundary>"）。
func multipartBoundary(body []byte, contentType string) (string, error) {
	if contentType != "" {
		if _, params, err := mime.ParseMediaType(contentType); err == nil {
			if b := params["boundary"]; b != "" {
				return b, nil
			}
		}
	}
	firstLine := body
	if i := bytes.IndexByte(firstLine, '\n'); i >= 0 {
		firstLine = firstLine[:i]
	}
	firstLine = bytes.TrimRight(firstLine, "\r")
	if len(firstLine) > 2 && firstLine[0] == '-' && firstLine[1] == '-' {
		return string(firstLine[2:]), nil
	}
	return "", errors.New("multipart: missing boundary")
}

// findModelFieldSpan 定位 name="model" 部件的值区间 [start, end)：
// 部件头空行（CRLF CRLF）之后 → 下一个边界行（CRLF--boundary）之前。
// 同时兼容无引号的 name=model 写法。找不到返回 ok=false。
func findModelFieldSpan(body []byte, boundary string) ([2]int, bool) {
	dashBoundary := []byte("\r\n--" + boundary)
	lower := bytes.ToLower(body)
	for _, namePat := range [][]byte{[]byte(`name="model"`), []byte("name=model")} {
		i := bytes.Index(lower, namePat)
		for i >= 0 {
			// 部件头结束（空行）位置。
			sep := bytes.Index(body[i:], []byte("\r\n\r\n"))
			if sep < 0 {
				break
			}
			valStart := i + sep + 4
			rel := bytes.Index(body[valStart:], dashBoundary)
			valEnd := len(body)
			if rel >= 0 {
				valEnd = valStart + rel
			}
			if valEnd > valStart {
				return [2]int{valStart, valEnd}, true
			}
			nextRel := bytes.Index(lower[i+len(namePat):], namePat)
			if nextRel < 0 {
				break
			}
			i = i + len(namePat) + nextRel // 下一个出现的绝对偏移
		}
	}
	return [2]int{}, false
}
