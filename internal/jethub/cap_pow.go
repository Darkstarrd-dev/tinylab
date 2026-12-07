package jethub

// Cap Proof-of-Work 求解器（MonkeyCode / 百智云共用，1:1 对齐 ref src/cap-pow.ts）。
//
// 协议流程：
//   POST /api/v1/public/captcha/challenge → { token, challenge: { c, s, d } }
//   本地求解 c 道题（1-based 题号）
//   POST /api/v1/public/captcha/redeem    → { token: "<8hex>:<15hex>", success }
//
// ⚠️ 关键一致性铁律（任一处漂移必致 redeem 失败）：
//   1. fnv1a32 输入必须是 UTF-16 code unit（与 JS charCodeAt 一致，非 UTF-8 字节）；
//   2. 题号 1-based（ordinal = index + 1）；
//   3. SHA-256 比较口径为十六进制前缀（strings.HasPrefix），非字节截断；
//   4. 总预算 5,000,000 次上限防恶意难度冻死宿主。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	capMaxAttemptsPerQuestion = 20_000_000
	capMaxAttemptsTotal       = 5_000_000
)

// CapChallenge 是平台下发的 PoW 挑战参数。
type CapChallenge struct {
	Count        int
	SaltLength   int
	TargetLength int
}

// capFNV1a32 计算 UTF-16 code unit 上的 32 位 FNV-1a 哈希（与 JS @cap.js/core 逐值一致）。
func capFNV1a32(data string) uint32 {
	var hash uint32 = 2166136261
	units := utf16.Encode([]rune(data))
	for _, u := range units {
		hash ^= uint32(u)
		hash *= 16777619
	}
	return hash
}

// capPRNG 由 seed 派生指定长度的十六进制串（xorshift32 变体）。
func capPRNG(seed string, length int) string {
	state := capFNV1a32(seed)
	var b strings.Builder
	b.Grow(length + 8)
	for b.Len() < length {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		b.WriteString(fmt.Sprintf("%08x", state))
	}
	s := b.String()
	if len(s) > length {
		return s[:length]
	}
	return s
}

func capSolveOne(ctx context.Context, salt, target string, remaining *int) (int, error) {
	var buf [64]byte
	for n := 0; n < capMaxAttemptsPerQuestion; n++ {
		if n&0x3fff == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		*remaining--
		if *remaining < 0 {
			return 0, fmt.Errorf("签到验证题累计求解超过 %d 次（target=%s，上游可能提高了难度）—— 已放弃本次签到，请稍后重试", capMaxAttemptsTotal, target)
		}
		sum := sha256.Sum256([]byte(salt + strconv.Itoa(n)))
		hex.Encode(buf[:], sum[:])
		if strings.HasPrefix(string(buf[:]), target) {
			return n, nil
		}
	}
	return 0, fmt.Errorf("签到验证题求解超过 %d 次仍未命中（target=%s）", capMaxAttemptsPerQuestion, target)
}

// capSolveChallenge 按 1-based 题号求解整个 Cap PoW 挑战。
func capSolveChallenge(ctx context.Context, token string, ch CapChallenge) ([]int, error) {
	budget := capMaxAttemptsTotal
	solutions := make([]int, 0, ch.Count)
	for i := 0; i < ch.Count; i++ {
		ordinal := strconv.Itoa(i + 1)
		target := capPRNG(token+ordinal+"d", ch.TargetLength)
		salt := capPRNG(token+ordinal, ch.SaltLength)
		sol, err := capSolveOne(ctx, salt, target, &budget)
		if err != nil {
			return nil, err
		}
		solutions = append(solutions, sol)
	}
	return solutions, nil
}

// capReadChallenge 解析解包后的 challenge 业务对象 `{token, challenge:{c,s,d}}`。
func capReadChallenge(data map[string]any) (string, CapChallenge, error) {
	if data == nil {
		return "", CapChallenge{}, fmt.Errorf("签到验证题报文不是对象（上游形态可能已变）")
	}
	token, _ := data["token"].(string)
	token = strings.TrimSpace(token)
	if token == "" {
		return "", CapChallenge{}, fmt.Errorf("签到验证题报文里没有 token（上游形态可能已变）")
	}
	rawCh, ok := data["challenge"].(map[string]any)
	if !ok || rawCh == nil {
		return "", CapChallenge{}, fmt.Errorf("签到验证题报文里没有 challenge（上游形态可能已变）")
	}
	readNum := func(k string) (int, bool) {
		v, ok := rawCh[k].(float64)
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int(math.Floor(v)), true
	}
	c, okC := readNum("c")
	s, okS := readNum("s")
	d, okD := readNum("d")
	if !okC || !okS || !okD {
		return "", CapChallenge{}, fmt.Errorf("签到验证题的 c/s/d 字段缺失或不是数字（上游形态可能已变）")
	}
	if c < 1 || c > 500 || s < 1 || s > 256 || d < 1 || d > 16 {
		return "", CapChallenge{}, fmt.Errorf("签到验证题参数超出合理范围（c=%d, s=%d, d=%d）", c, s, d)
	}
	return token, CapChallenge{Count: c, SaltLength: s, TargetLength: d}, nil
}

// capReadToken 从解包后的 redeem 响应读取验证 token。
func capReadToken(data map[string]any) string {
	if data == nil {
		return ""
	}
	if success, ok := data["success"].(bool); ok && !success {
		return ""
	}
	tok, _ := data["token"].(string)
	return strings.TrimSpace(tok)
}
