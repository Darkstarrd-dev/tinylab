package jethub

// Marvis uskey（设备指纹票据）纯 Go 实现（ref src/marvis-uskey.ts）。
//
// uskey 必须按本次请求的 busInfo（7 段：marvisAgentTag / marvisConversationID /
// marvisResponseID / marvisScene / model / nonce / originOpenID）现算，并与
// 同请求的 qimei36 配对，输出长度恒为 504 字符。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

var (
	marvisUskeyKAES, _   = hex.DecodeString("b3641ea93bf54cf4338bcd6c20121641")
	marvisUskeyKTEA, _   = hex.DecodeString("b3641ea93bf54cf4338bcd6c20164178")
	marvisUskeyCConst, _ = hex.DecodeString("b3641e533bf54534358bcd6520111645")
	marvisUskeyPrefix, _ = hex.DecodeString("030057040111")
	marvisTLVTemplate, _ = hex.DecodeString(
		"013e0000045900103057494e3036593036444b5631495551000a312e36302e33342e3130" +
			"00073738303032353500120123456789abcdef012345673000deadbeef001050ff06148d" +
			"833a5e72813bad5ee9ba8200000003000001a1e9f0847c000f179492450109739ef1cc1b" +
			"c86f31d0000867a9ff9fb81ae1170007352e312e342e320000000f4d6172766973416765" +
			"6e742e65786500120123456789abcdef012345673000deadbeef0000000954582047616d" +
			"696e670000000200717b2231223a31392c223130223a302c223131223a302c223132223a" +
			"302c223133223a302c223134223a22222c223135223a302c2232223a3137393439323435" +
			"30312c2233223a332c2234223a312c2235223a302c2236223a302c2237223a302c223822" +
			"3a224d61727669732e657865227d0010d41d8cd98f00b204e9800998ecf8427e",
	)
)

const (
	marvisUskeyCustomAlpha = "CDABEFIJHGKLOPMNQRSTWXUVYZabecdfighlmjpqknouyzvrstwx0312546978+/"
	marvisUskeyDelta       = uint32(0x9e3779b9)

	marvisOffLen    = 0
	marvisOffBusID  = 8
	marvisOffQimei1 = 47
	marvisOffMD5    = 67
	marvisOffMS     = 87
	marvisOffBlob   = 97
	marvisOffRnd    = 114
	marvisOffQimei2 = 152
	marvisOffJSON   = 189
	marvisJSONBytes = 113

	marvisUskeyBusID      = "0WIN06Y06DKV1IUQ"
	marvisUskeyWeekExe    = "Marvis.exe"
	marvisUskeyStreamFlag = byte(0x5a)
)

var marvisCustomB64Encoding = base64.NewEncoding(marvisUskeyCustomAlpha)

type marvisMintUskeyOptions struct {
	Dev18     []byte
	Rnd8      []byte
	Head8     []byte
	Blob      []byte
	NowMs     int64
	WeekCount int
	AnchorSec int64
	Flag      byte
}

func marvisTeaEncryptBlock(w0, w1 uint32, k [4]uint32) (uint32, uint32) {
	s := marvisUskeyDelta
	for i := 0; i < 16; i++ {
		w0 += ((w1 << 4) + k[0]) ^ (w1 + s) ^ ((w1 >> 5) + k[1])
		w1 += ((w0 << 4) + k[2]) ^ (w0 + s) ^ ((w0 >> 5) + k[3])
		s += marvisUskeyDelta
	}
	return w0, w1
}

func marvisTeaBlock(block8, key []byte) []byte {
	k := [4]uint32{
		binary.BigEndian.Uint32(key[0:4]),
		binary.BigEndian.Uint32(key[4:8]),
		binary.BigEndian.Uint32(key[8:12]),
		binary.BigEndian.Uint32(key[12:16]),
	}
	w0, w1 := marvisTeaEncryptBlock(
		binary.BigEndian.Uint32(block8[0:4]),
		binary.BigEndian.Uint32(block8[4:8]),
		k,
	)
	out := make([]byte, 8)
	binary.BigEndian.PutUint32(out[0:4], w0)
	binary.BigEndian.PutUint32(out[4:8], w1)
	return out
}

func marvisXorBuf(a, b []byte) []byte {
	out := make([]byte, len(a))
	for i := range a {
		out[i] = a[i] ^ b[i%len(b)]
	}
	return out
}

func marvisTeaDualFeedback(data, key []byte) ([]byte, error) {
	if len(data)%8 != 0 {
		return nil, fmt.Errorf("marvis: tea_dualfeedback requires 8-byte alignment, got %d", len(data))
	}
	out := make([]byte, len(data))
	sPrev := make([]byte, 8)
	cPrev := make([]byte, 8)
	for i := 0; i < len(data); i += 8 {
		chunk := data[i : i+8]
		s := marvisXorBuf(chunk, cPrev)
		c := marvisXorBuf(marvisTeaBlock(s, key), sPrev)
		copy(out[i:i+8], c)
		sPrev = s
		cPrev = c
	}
	return out, nil
}

func marvisBCDSeconds(sec int64) ([]byte, error) {
	s := fmt.Sprintf("%010d", sec)
	if len(s) != 10 {
		return nil, fmt.Errorf("marvis: bcdSeconds requires 10 digits, got %d", sec)
	}
	out := make([]byte, 5)
	for i := 0; i < 10; i += 2 {
		out[i/2] = ((s[i] - '0') << 4) | (s[i+1] - '0')
	}
	return out, nil
}

func marvisBuildWeekJSON(sec int64, count int) ([]byte, error) {
	text := fmt.Sprintf(
		`{"1":%02d,"10":0,"11":0,"12":0,"13":0,"14":"","15":0,"2":%d,"3":3,"4":1,"5":0,"6":0,"7":0,"8":"%s"}`,
		count, sec, marvisUskeyWeekExe,
	)
	if len(text) != marvisJSONBytes {
		return nil, fmt.Errorf("marvis: week json must be %d bytes, got %d", marvisJSONBytes, len(text))
	}
	return []byte(text), nil
}

// marvisDeriveDev18 稳定派生 18 字节设备标识（同账号 + 同 qimei36 恒定）。
func marvisDeriveDev18(openid, qimei36 string) ([]byte, error) {
	qb, err := hex.DecodeString(strings.TrimSpace(qimei36))
	if err != nil || len(qb) != 18 {
		return nil, fmt.Errorf("marvis: qimei36 must be 36 hex chars")
	}
	key := strings.ToUpper(strings.TrimSpace(openid))
	h := sha256.New()
	h.Write([]byte("marvis-dev18-v1\x00"))
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write(qb)
	sum := h.Sum(nil)
	return sum[:18], nil
}

func marvisBuildTLV(busInfo, qimei36 string, opts *marvisMintUskeyOptions) ([]byte, error) {
	qb, err := hex.DecodeString(strings.TrimSpace(qimei36))
	if err != nil || len(qb) != 18 {
		return nil, fmt.Errorf("marvis: qimei36 must be 36 hex chars")
	}
	ts := time.Now().UnixMilli()
	if opts != nil && opts.NowMs > 0 {
		ts = opts.NowMs
	}
	sec := ts / 1000
	if opts != nil && opts.AnchorSec > 0 {
		sec = opts.AnchorSec
	}
	weekCount := 19
	if opts != nil && opts.WeekCount > 0 {
		weekCount = opts.WeekCount
	}

	tlv := make([]byte, len(marvisTLVTemplate))
	copy(tlv, marvisTLVTemplate)
	binary.BigEndian.PutUint16(tlv[marvisOffLen:marvisOffLen+2], uint16(320-2))
	copy(tlv[marvisOffBusID:marvisOffBusID+16], marvisUskeyBusID)
	copy(tlv[marvisOffQimei1:marvisOffQimei1+18], qb)
	copy(tlv[marvisOffQimei2:marvisOffQimei2+18], qb)

	md5Sum := md5.Sum([]byte(busInfo))
	copy(tlv[marvisOffMD5:marvisOffMD5+16], md5Sum[:])
	binary.BigEndian.PutUint64(tlv[marvisOffMS:marvisOffMS+8], uint64(ts))

	var bl []byte
	if opts != nil && len(opts.Blob) >= 15 {
		bl = opts.Blob[:15]
	} else {
		bcd, err := marvisBCDSeconds(sec)
		if err != nil {
			return nil, err
		}
		rnd10 := make([]byte, 10)
		_, _ = rand.Read(rnd10)
		bl = append(bcd, rnd10...)
	}
	copy(tlv[marvisOffBlob:marvisOffBlob+15], bl)

	rnd8 := make([]byte, 8)
	if opts != nil && len(opts.Rnd8) >= 8 {
		copy(rnd8, opts.Rnd8[:8])
	} else {
		_, _ = rand.Read(rnd8)
	}
	copy(tlv[marvisOffRnd:marvisOffRnd+8], rnd8)

	wj, err := marvisBuildWeekJSON(sec, weekCount)
	if err != nil {
		return nil, err
	}
	copy(tlv[marvisOffJSON:marvisOffJSON+marvisJSONBytes], wj)
	return tlv, nil
}

func marvisMintUskey(qimei36, busInfo string, opts *marvisMintUskeyOptions) (string, error) {
	var dev18 []byte
	if opts != nil && len(opts.Dev18) > 0 {
		if len(opts.Dev18) != 18 {
			return "", fmt.Errorf("marvis: dev18 must be 18 bytes")
		}
		dev18 = opts.Dev18
	} else {
		dev18 = make([]byte, 18)
		_, _ = rand.Read(dev18)
	}

	tlv, err := marvisBuildTLV(busInfo, qimei36, opts)
	if err != nil {
		return "", err
	}
	if len(tlv) != 320 {
		return "", fmt.Errorf("marvis: tlv must be 320 bytes, got %d", len(tlv))
	}

	head := make([]byte, 8)
	if opts != nil && len(opts.Head8) >= 8 {
		copy(head, opts.Head8[:8])
	} else if opts != nil && len(opts.Rnd8) >= 8 {
		copy(head, opts.Rnd8[:8])
	} else {
		_, _ = rand.Read(head)
	}
	head[0] = (head[0] & 0xf8) | 0x06

	flag := marvisUskeyStreamFlag
	if opts != nil && opts.Flag != 0 {
		flag = opts.Flag
	}

	stream := make([]byte, 0, 336)
	stream = append(stream, head...)
	stream = append(stream, flag)
	stream = append(stream, tlv...)
	stream = append(stream, make([]byte, 7)...)

	raw, err := marvisTeaDualFeedback(stream, marvisUskeyKTEA)
	if err != nil {
		return "", err
	}
	ks := marvisXorBuf(dev18[2:18], marvisUskeyCConst)
	payload := make([]byte, len(raw))
	for i := range raw {
		payload[i] = raw[i] ^ ks[i%16]
	}

	// AES-128-CBC with PKCS7 padding (payload is 336 bytes -> padded 352 bytes).
	padLen := aes.BlockSize - (len(payload) % aes.BlockSize)
	padded := make([]byte, len(payload)+padLen)
	copy(padded, payload)
	for i := len(payload); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	block, err := aes.NewCipher(marvisUskeyKAES)
	if err != nil {
		return "", err
	}
	enc := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, marvisUskeyKAES).CryptBlocks(enc, padded)

	combined := make([]byte, 0, len(marvisUskeyPrefix)+len(dev18)+len(enc))
	combined = append(combined, marvisUskeyPrefix...)
	combined = append(combined, dev18...)
	combined = append(combined, enc...)

	out := marvisCustomB64Encoding.EncodeToString(combined)
	if len(out) != 504 {
		return "", fmt.Errorf("marvis: uskey must be 504 chars, got %d", len(out))
	}
	return out, nil
}
