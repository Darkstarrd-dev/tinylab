package jethub

// Marvis qimei36 申请（纯 Go 实现，ref src/marvis-qimei.ts）。
//
// 上游对 qimei36 有严格时间窗：每次聊天请求前必须现申请一枚全新的 qimei36。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"math/bits"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	marvisQimeiAppKey     = "0WIN06Y06DKV1IUQ"
	marvisQimeiAppVersion = "1.60.3400.35"
	marvisQimeiSDKVersion = "5.1.4.2"
	marvisQimeiUserAgent  = "Mozilla/5.0 (Windows NT 6.1; Win64; x64; rv:89.0) Gecko/20100101 Firefox/89.0"
	marvisQimeiRSAPEM     = "-----BEGIN PUBLIC KEY-----\n" +
		"MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEApLEpcsiHA/PE4MKl7WS7\n" +
		"r11RijhytmEQH8jaY3nKhvq/KC29yEpJVAu+/asRp9mpoxCAiaTxJynVZMw5amwe\n" +
		"24ff0Eau/MLCcfG9jFq8fp0LJwXmKtJuwha2hVr6zhW1+Q1h8f3T9hu+QMZTRxqQ\n" +
		"nIY1mjqDY1/ARAK2hMzS+uoB+COosppWgFxOcQhzkjcM7Oa0RO+rSaatWsgBrKsp\n" +
		"VEXFMYfHS+awD8qGXZyyOVaiDNvXgLfPecJerKCOFdujwR3isgtEEe8yyRryUm1F\n" +
		"ZgdIi8e+t23Lp0XDDB6LCox7DWLKmRjQ5K/5R7+HmSwNLANkw6yTUuLtYcoMY2nO\n" +
		"UwIDAQAB\n" +
		"-----END PUBLIC KEY-----"
)

// marvisQimeiEndpoint 可在单测中覆写为 httptest 站点。
var marvisQimeiEndpoint = "https://snowflake.qq.com/ola/v2"

var (
	marvisQimeiInnerIV, _    = hex.DecodeString("B8221969C27A8019D533B139ADE71BCC")
	marvisQimeiInnerKey, _   = hex.DecodeString("FF802003F67F55BE8B535A97B01B459D")
	marvisQimeiDefPrefix, _  = hex.DecodeString("B435B4069B69AD11ED309651F7DBFA2D")
	marvisQimeiChachaNonce   = append(make([]byte, 8), mustHex("a3a244ef7fe5a465")...)
	marvisQimeiSigHeader, _  = hex.DecodeString("4c438510")
	marvisQimeiMaskSuffix, _ = hex.DecodeString("78563412")
	marvisQimeiPrimaryRe     = regexp.MustCompile(`^[0-9A-Fa-f]{24}3000[0-9A-Fa-f]{8}$`)
	marvisQimeiMacRe         = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

func mustHex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

type marvisQimeiOptions struct {
	Client     *http.Client
	Timeout    time.Duration
	Key        []byte
	IV         []byte
	Nonce      []byte
	RSAPadding []byte
}

func marvisAppendVarint(out []byte, v uint64) []byte {
	for v >= 0x80 {
		out = append(out, byte((v&0x7f)|0x80))
		v >>= 7
	}
	return append(out, byte(v))
}

func marvisAppendBytesField(out []byte, num int, val []byte) []byte {
	out = marvisAppendVarint(out, uint64((num<<3)|2))
	out = marvisAppendVarint(out, uint64(len(val)))
	return append(out, val...)
}

func marvisEncodeQimeiHeader(guid string, timestampMs int64) []byte {
	rand8 := make([]byte, 8)
	_, _ = rand.Read(rand8)
	fields := map[int][]byte{
		2:  []byte(strconv.FormatInt(timestampMs, 10) + hex.EncodeToString(rand8)),
		4:  []byte(marvisQimeiAppKey),
		5:  []byte(marvisQimeiSDKVersion),
		6:  []byte(marvisQimeiAppVersion),
		7:  []byte("Windows 11 Enterprise,level 22631"),
		8:  []byte(guid),
		9:  {},
		10: []byte("00000000000000000000000000000000"),
		11: []byte("Marvis.exe"),
		12: []byte("net_0"),
	}
	ints := map[int]uint64{1: 1, 3: 3, 13: 1}
	var out []byte
	for n := 1; n <= 13; n++ {
		if n == 1 || n == 3 || n == 13 {
			out = marvisAppendVarint(out, uint64(n<<3))
			out = marvisAppendVarint(out, ints[n])
		} else {
			out = marvisAppendBytesField(out, n, fields[n])
		}
	}
	return out
}

func marvisEncodeQimeiDevice(mac, guid string) []byte {
	strFields := map[int]string{
		20: mac,
		24: "Intel(R) Core(TM) i7-9700 CPU @ 3.00GHz",
		25: "BFEBFBFF000906ED",
		32: guid,
		42: "Synthetic Ethernet Adapter,6," + mac + ";",
		54: `{"C:":"0_1234abcd_0"}`,
		55: `{"0":"Synthetic SSD"}`,
		56: `{0123456789abcdef0123456789a}`,
		57: `C:#{0123456789abcdef0123456789a}#0`,
	}
	uintFields := map[int]uint64{49: 0, 53: 0}
	nums := make([]int, 0, len(strFields)+len(uintFields))
	for k := range strFields {
		nums = append(nums, k)
	}
	for k := range uintFields {
		nums = append(nums, k)
	}
	sort.Ints(nums)
	var out []byte
	for _, n := range nums {
		if v, ok := uintFields[n]; ok {
			out = marvisAppendVarint(out, uint64(n<<3))
			out = marvisAppendVarint(out, v)
		} else {
			b := []byte(strFields[n])
			if len(b) == 0 {
				continue
			}
			if idx := bytes.IndexByte(b, 0); idx >= 0 {
				b = b[:idx]
			}
			out = marvisAppendBytesField(out, n, b)
		}
	}
	return out
}

func marvisEncodeInnerFrame(header, body []byte) ([]byte, error) {
	var outer []byte
	outer = marvisAppendBytesField(outer, 1, header)
	outer = marvisAppendBytesField(outer, 2, body)
	padLen := aes.BlockSize - (len(outer) % aes.BlockSize)
	padded := make([]byte, len(outer)+padLen)
	copy(padded, outer)
	for i := len(outer); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	block, err := aes.NewCipher(marvisQimeiInnerKey)
	if err != nil {
		return nil, err
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, marvisQimeiInnerIV).CryptBlocks(ct, padded)
	prefix := make([]byte, 5)
	prefix[0] = 0x03
	binary.BigEndian.PutUint32(prefix[1:5], 1)
	return append(prefix, ct...), nil
}

// ChaCha20 混淆（ref marvis-qimei.ts）。
var marvisChaChaSigma = [4]uint32{0x61707865, 0x3320646e, 0x79622d32, 0x6b206574}

func marvisQuarterRound(x *[16]uint32, a, b, c, d int) {
	x[a] += x[b]
	x[d] = bits.RotateLeft32(x[d]^x[a], 16)
	x[c] += x[d]
	x[b] = bits.RotateLeft32(x[b]^x[c], 12)
	x[a] += x[b]
	x[d] = bits.RotateLeft32(x[d]^x[a], 8)
	x[c] += x[d]
	x[b] = bits.RotateLeft32(x[b]^x[c], 7)
}

func marvisChaChaBlock(key []byte, counterLo, counterHi, nonceLo, nonceHi uint32) [64]byte {
	var st [16]uint32
	st[0], st[1], st[2], st[3] = marvisChaChaSigma[0], marvisChaChaSigma[1], marvisChaChaSigma[2], marvisChaChaSigma[3]
	for i := 0; i < 8; i++ {
		st[4+i] = binary.LittleEndian.Uint32(key[i*4 : i*4+4])
	}
	st[12], st[13], st[14], st[15] = counterLo, counterHi, nonceLo, nonceHi
	x := st
	for i := 0; i < 10; i++ {
		marvisQuarterRound(&x, 0, 4, 8, 12)
		marvisQuarterRound(&x, 1, 5, 9, 13)
		marvisQuarterRound(&x, 2, 6, 10, 14)
		marvisQuarterRound(&x, 3, 7, 11, 15)
		marvisQuarterRound(&x, 0, 5, 10, 15)
		marvisQuarterRound(&x, 1, 6, 11, 12)
		marvisQuarterRound(&x, 2, 7, 8, 13)
		marvisQuarterRound(&x, 3, 4, 9, 14)
	}
	var out [64]byte
	for i := 0; i < 16; i++ {
		binary.LittleEndian.PutUint32(out[i*4:i*4+4], x[i]+st[i])
	}
	return out
}

func marvisChaCha20(key, nonce16, data []byte) []byte {
	lo := binary.LittleEndian.Uint32(nonce16[0:4])
	hi := binary.LittleEndian.Uint32(nonce16[4:8])
	nLo := binary.LittleEndian.Uint32(nonce16[8:12])
	nHi := binary.LittleEndian.Uint32(nonce16[12:16])
	out := make([]byte, len(data))
	for off := 0; off < len(data); off += 64 {
		blk := marvisChaChaBlock(key, lo, hi, nLo, nHi)
		take := 64
		if len(data)-off < take {
			take = len(data) - off
		}
		for i := 0; i < take; i++ {
			out[off+i] = data[off+i] ^ blk[i]
		}
		lo++
		if lo == 0 {
			hi++
		}
	}
	return out
}

func marvisComputeQimeiSignature(material []byte, ticks100ns int64) string {
	if len(material) == 0 {
		return ""
	}
	first := md5.Sum(material)
	fractionUs := uint32((ticks100ns % 10000000) / 10)

	chachaKey := make([]byte, 32)
	binary.LittleEndian.PutUint32(chachaKey[0:4], fractionUs)
	transformed := marvisChaCha20(chachaKey, marvisQimeiChachaNonce, first[:])

	dynKey := []byte{0x28, transformed[5], 0x47, 0x2b, first[4], 0x2c, 0x4c, 0x4b}
	secondInput := append(append([]byte(nil), marvisQimeiDefPrefix...), dynKey...)
	second := md5.Sum(secondInput)

	mask := make([]byte, 0, 16)
	mask = append(mask, first[0:4]...)
	mask = append(mask, byte((fractionUs>>24)&0xff), 0, 0, 0)
	mask = append(mask, transformed[1:5]...)
	mask = append(mask, marvisQimeiMaskSuffix...)

	obf := make([]byte, 16)
	for i := 0; i < 16; i++ {
		obf[i] = second[i] ^ dynKey[i&7] ^ mask[i]
	}

	var fracBE [4]byte
	binary.BigEndian.PutUint32(fracBE[:], fractionUs)

	out := make([]byte, 0, 34)
	out = append(out, marvisQimeiSigHeader...)
	out = append(out, first[4], transformed[5])
	out = append(out, fracBE[:]...)
	out = append(out, obf...)
	out = append(out, 0, 0, 0, 0) // version=0 (be32)
	out = append(out, 0, 0, 0, 0) // tail4=00000000
	return hex.EncodeToString(out)
}

func marvisEscapeQimeiVal(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for _, ch := range b {
		switch ch {
		case '\\', '"', '/':
			out = append(out, '\\', ch)
		default:
			out = append(out, ch)
		}
	}
	return out
}

func marvisSerializeQimeiMap(m map[string][]byte) []byte {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		buf.WriteString(k)
		buf.WriteString(`":"`)
		buf.Write(marvisEscapeQimeiVal(m[k]))
		buf.WriteByte('"')
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func marvisEncodeQimeiPacket(innerFrame, key, iv, nonce, rsaPadding []byte, timestampMs, ticks100ns int64) ([]byte, error) {
	blk, _ := pem.Decode([]byte(marvisQimeiRSAPEM))
	if blk == nil {
		return nil, fmt.Errorf("marvis: invalid qimei RSA PEM")
	}
	pubAny, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := pubAny.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("marvis: qimei key is not RSA")
	}

	encodedKey := make([]byte, 0, 2+len(rsaPadding)+1+16+16)
	encodedKey = append(encodedKey, 0x00, 0x02)
	encodedKey = append(encodedKey, rsaPadding...)
	encodedKey = append(encodedKey, 0x00)
	encodedKey = append(encodedKey, key...)
	encodedKey = append(encodedKey, iv...)

	msg := new(big.Int).SetBytes(encodedKey)
	exp := big.NewInt(int64(pub.E))
	enc := new(big.Int).Exp(msg, exp, pub.N)
	encBytes := make([]byte, 256)
	enc.FillBytes(encBytes)
	keyB64 := base64.StdEncoding.EncodeToString(encBytes)

	padLen := aes.BlockSize - (len(innerFrame) % aes.BlockSize)
	padded := make([]byte, len(innerFrame)+padLen)
	copy(padded, innerFrame)
	for i := len(innerFrame); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	aesBlk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(aesBlk, iv).CryptBlocks(ct, padded)
	paramsB64 := base64.StdEncoding.EncodeToString(ct)

	tsBytes := []byte(strconv.FormatInt(timestampMs, 10))
	nonceHex := []byte(hex.EncodeToString(nonce))
	mat := make([]byte, 0, 1+len(keyB64)+len(paramsB64)+len(tsBytes)+len(nonceHex))
	mat = append(mat, '1')
	mat = append(mat, keyB64...)
	mat = append(mat, paramsB64...)
	mat = append(mat, tsBytes...)
	mat = append(mat, nonceHex...)
	sig := marvisComputeQimeiSignature(mat, ticks100ns)

	ext := marvisSerializeQimeiMap(map[string][]byte{
		"app_key": []byte(marvisQimeiAppKey),
	})
	return marvisSerializeQimeiMap(map[string][]byte{
		"cpt": []byte("1"),
		"ext": ext,
		"ky":  []byte(keyB64),
		"nn":  nonceHex,
		"pms": []byte(paramsB64),
		"sn":  []byte(sig),
		"tm":  tsBytes,
	}), nil
}

func marvisReadVarint(data []byte, off int) (uint64, int, error) {
	var val uint64
	for i := 0; i < 10; i++ {
		if off >= len(data) {
			return 0, off, fmt.Errorf("varint truncated")
		}
		b := data[off]
		off++
		if i == 9 && b > 1 {
			return 0, off, fmt.Errorf("varint overflow")
		}
		val |= uint64(b&0x7f) << uint(i*7)
		if b < 0x80 {
			if i > 0 && b == 0 {
				return 0, off, fmt.Errorf("varint non-canonical")
			}
			return val, off, nil
		}
	}
	return 0, off, fmt.Errorf("varint overflow")
}

func marvisDecodeQimeiResponse(raw []byte, key, iv []byte) (string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", fmt.Errorf("qimei response empty")
	}
	var env struct {
		Code any    `json:"code"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", fmt.Errorf("qimei response not JSON: %w", err)
	}
	codeStr := fmt.Sprintf("%v", env.Code)
	if codeStr != "0" {
		return "", fmt.Errorf("qimei response failed: code=%s", codeStr)
	}
	if env.Data == "" {
		return "", fmt.Errorf("qimei response missing data")
	}
	ct, err := base64.StdEncoding.DecodeString(env.Data)
	if err != nil || len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return "", fmt.Errorf("qimei ciphertext invalid")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(pt, ct)
	pad := int(pt[len(pt)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(pt) {
		return "", fmt.Errorf("qimei invalid PKCS7 padding")
	}
	for i := len(pt) - pad; i < len(pt); i++ {
		if int(pt[i]) != pad {
			return "", fmt.Errorf("qimei invalid PKCS7 padding")
		}
	}
	pt = pt[:len(pt)-pad]

	off := 0
	var primaryQ36 string
	seenFields := map[uint64]bool{}
	for off < len(pt) {
		tag, next, err := marvisReadVarint(pt, off)
		if err != nil {
			return "", err
		}
		off = next
		num := tag >> 3
		wt := tag & 7
		if num == 0 {
			return "", fmt.Errorf("invalid protobuf field number")
		}
		if num >= 1 && num <= 4 {
			if seenFields[num] {
				return "", fmt.Errorf("duplicate protobuf field %d", num)
			}
			seenFields[num] = true
		}
		switch wt {
		case 0:
			_, next, err = marvisReadVarint(pt, off)
			if err != nil {
				return "", err
			}
			off = next
		case 1:
			if len(pt)-off < 8 {
				return "", fmt.Errorf("protobuf field truncated")
			}
			off += 8
		case 2:
			ln, next, err := marvisReadVarint(pt, off)
			if err != nil {
				return "", err
			}
			off = next
			if ln > uint64(len(pt)-off) {
				return "", fmt.Errorf("protobuf field truncated")
			}
			end := off + int(ln)
			if num == 1 {
				q36 := string(pt[off:end])
				if !marvisQimeiPrimaryRe.MatchString(q36) {
					return "", fmt.Errorf("invalid primary qimei36 format")
				}
				primaryQ36 = strings.ToLower(q36)
			}
			off = end
		case 5:
			if len(pt)-off < 4 {
				return "", fmt.Errorf("protobuf field truncated")
			}
			off += 4
		default:
			return "", fmt.Errorf("unsupported protobuf wire type %d", wt)
		}
		if off > len(pt) {
			return "", fmt.Errorf("protobuf truncated")
		}
	}
	if primaryQ36 == "" {
		return "", fmt.Errorf("missing primary qimei36 field")
	}
	return primaryQ36, nil
}

func marvisRandomMac() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	b[0] = 0x02 | (b[0] & 0xfc)
	allZero := true
	for _, x := range b {
		if x != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		b[5] = 1
	}
	return hex.EncodeToString(b[:])
}

func marvisRandomNonZero(n int) []byte {
	out := make([]byte, n)
	buf := make([]byte, 1)
	for i := 0; i < n; i++ {
		for {
			_, _ = rand.Read(buf)
			if buf[0] != 0 {
				out[i] = buf[0]
				break
			}
		}
	}
	return out
}

func marvisGenerateQimei(ctx context.Context, mac string, opts *marvisQimeiOptions) (string, error) {
	macHex := strings.ToLower(strings.NewReplacer(":", "", "-", "").Replace(strings.TrimSpace(mac)))
	if !marvisQimeiMacRe.MatchString(macHex) || macHex == "000000000000" {
		return "", fmt.Errorf("marvis: invalid MAC %q", mac)
	}
	firstByte, _ := strconv.ParseUint(macHex[:2], 16, 8)
	if firstByte&1 != 0 {
		return "", fmt.Errorf("marvis: MAC must be unicast")
	}

	guidSum := md5.Sum([]byte("qimei-experimental-mac-v1:" + macHex))
	guid := strings.ToUpper(hex.EncodeToString(guidSum[:]))

	nowNs := time.Now().UnixNano()
	tsMs := nowNs / 1_000_000
	ticks100ns := nowNs / 100

	header := marvisEncodeQimeiHeader(guid, tsMs)
	device := marvisEncodeQimeiDevice(macHex, guid)
	inner, err := marvisEncodeInnerFrame(header, device)
	if err != nil {
		return "", err
	}

	key := make([]byte, 16)
	iv := make([]byte, 16)
	nonce := make([]byte, 8)
	var rsaPad []byte
	if opts != nil && len(opts.Key) == 16 {
		copy(key, opts.Key)
	} else {
		_, _ = rand.Read(key)
	}
	if opts != nil && len(opts.IV) == 16 {
		copy(iv, opts.IV)
	} else {
		_, _ = rand.Read(iv)
	}
	if opts != nil && len(opts.Nonce) == 8 {
		copy(nonce, opts.Nonce)
	} else {
		_, _ = rand.Read(nonce)
	}
	if opts != nil && len(opts.RSAPadding) == 221 {
		rsaPad = opts.RSAPadding
	} else {
		rsaPad = marvisRandomNonZero(221)
	}

	packet, err := marvisEncodeQimeiPacket(inner, key, iv, nonce, rsaPad, tsMs, ticks100ns)
	if err != nil {
		return "", err
	}

	timeout := 8 * time.Second
	if opts != nil && opts.Timeout > 0 {
		timeout = opts.Timeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, marvisQimeiEndpoint, bytes.NewReader(packet))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", marvisQimeiUserAgent)
	req.Header.Set("Connection", "close")
	req.Header.Set("Accept-Encoding", "identity")

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if opts != nil && opts.Client != nil {
		client = opts.Client
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("marvis: QIMEI 申请失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("marvis: QIMEI 上游 HTTP %d: %.200s", resp.StatusCode, string(raw))
	}
	q36, err := marvisDecodeQimeiResponse(raw, key, iv)
	if err != nil {
		return "", fmt.Errorf("marvis: QIMEI 解析失败：%w", err)
	}
	return q36, nil
}

// marvisFreshQimei36Fn 允许单测注入固定 qimei36，避免单测打外网。
var marvisFreshQimei36Fn = func(ctx context.Context, client *http.Client) (string, error) {
	return marvisGenerateQimei(ctx, marvisRandomMac(), &marvisQimeiOptions{Client: client})
}
