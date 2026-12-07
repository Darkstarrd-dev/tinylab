package jethub

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// SDK-HMAC-SHA256 request signing for Huawei Cloud (1:1 port of ref
// src/sign.ts signRequestHuawei). Used by CodeArts inference (P2.4 augment),
// queue status probing and credits endpoints (P2.6 claim).
//
// Contract notes preserved from the reference implementation:
//   - the canonical URI always ends with "/";
//   - x-sdk-date is the UTC timestamp compact form;
//   - x-sdk-content-sha256 signs the body hash;
//   - extra headers (e.g. maas_type: benefit) MUST participate in the
//     canonical computation and be sent verbatim — dropping them fails
//     server-side verification;
//   - the "host" header is signed but must be recomputed by the transport, so
//     SignHuaweiRequest does not emit it (callers rely on the actual dial);
//     the TS implementation sets host and callers skip it when applying.
func SignHuaweiRequest(ak, sk, securityToken, method, rawURL string, body []byte, extraHeaders map[string]string) (map[string]string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("jethub: parse sign url: %w", err)
	}
	uri := u.EscapedPath()
	if !strings.HasSuffix(uri, "/") {
		uri += "/"
	}
	query := canonicalQueryOf(u.RawQuery)
	dateStamp := time.Now().UTC().Format("20060102T150405Z")
	bodyHash := sha256Hex(body)

	headers := map[string]string{
		"x-sdk-date":           dateStamp,
		"x-sdk-content-sha256": bodyHash,
		"x-security-token":     securityToken,
	}
	for k, v := range extraHeaders {
		headers[strings.ToLower(k)] = v
	}
	if !strings.EqualFold(method, "GET") {
		headers["content-type"] = "application/json"
	}

	signed := make([]string, 0, len(headers))
	for k := range headers {
		signed = append(signed, k)
	}
	sort.Strings(signed)

	var lines []string
	for _, k := range signed {
		lines = append(lines, k+":"+headers[k])
	}
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method), uri, query, strings.Join(lines, "\n"), "", strings.Join(signed, ";"), bodyHash,
	}, "\n")
	canonicalHash := sha256Hex([]byte(canonicalRequest))
	stringToSign := "SDK-HMAC-SHA256\n" + dateStamp + "\n" + canonicalHash
	mac := hmac.New(sha256.New, []byte(sk))
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))

	headers["Authorization"] = fmt.Sprintf("SDK-HMAC-SHA256 Access=%s,SignedHeaders=%s,Signature=%s", ak, strings.Join(signed, ";"), signature)
	return headers, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ApplySignedHeaders copies signed headers onto an outbound request. Per the
// signedSnapRequest contract: host is skipped (transport-generated) and
// content-type is skipped (the caller sets its own value after).
func ApplySignedHeaders(set func(key, val string), signed map[string]string) {
	for k, v := range signed {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "content-type" {
			continue
		}
		set(k, v)
	}
}

// canonicalQueryOf 将 URL query 规范化为按 key 字典序（同 key 按 value 字典序）
// 排序且经 RFC/encodeURIComponent 口径编码的 canonical query（对齐 ref src/sign.ts）。
// 仅影响签名侧 canonical request，不改写实际出站 URL。
func canonicalQueryOf(rawQuery string) string {
	raw := strings.TrimPrefix(rawQuery, "?")
	if raw == "" {
		return ""
	}
	type kv struct{ k, v string }
	parts := strings.Split(raw, "&")
	pairs := make([]kv, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		var k, v string
		if eq := strings.IndexByte(part, '='); eq == -1 {
			k = part
			v = ""
		} else {
			k = part[:eq]
			v = part[eq+1:]
		}
		pairs = append(pairs, kv{
			k: safeDecodeURIComponent(k),
			v: safeDecodeURIComponent(v),
		})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	encoded := make([]string, len(pairs))
	for i, p := range pairs {
		encoded[i] = encodeURIComponent(p.k) + "=" + encodeURIComponent(p.v)
	}
	return strings.Join(encoded, "&")
}

// safeDecodeURIComponent 仅解码 %XX（绝不把 '+' 解成空格，对齐 JS decodeURIComponent）；
// 畸形百分号序列原样返回不报错。
func safeDecodeURIComponent(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	dec, err := url.PathUnescape(s)
	if err != nil {
		return s
	}
	return dec
}

// encodeURIComponent 对齐 JS encodeURIComponent：保留 A-Za-z0-9_.!~*'()-，其余字节编码为大写 %XX。
func encodeURIComponent(s string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '!' || c == '~' || c == '*' || c == '\'' || c == '(' || c == ')' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0f])
		}
	}
	return b.String()
}
