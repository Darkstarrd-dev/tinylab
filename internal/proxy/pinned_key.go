// pinned_key.go — 进程内按 Key ID 钉选（pinnedKeyID）契约。
//
// Harness 的按 keyId 精准探活/测速需要绕过轮转、冷却与排除状态机：
// 单次尝试、不 failover、且不写任何冷却/配额锁状态（不污染生产冷却态）。
// 发起方（internal/harness）通过 WithPinnedKey 把目标 Key ID 注入请求
// context；proxy 的重试循环在 selectKey 与终态处理两处识别并短路。
package proxy

import "context"

// pinnedKeyCtxKey 是钉选 Key ID 的 context 键（私有类型，杜绝碰撞）。
type pinnedKeyCtxKey struct{}

// WithPinnedKey 把请求钉选到指定 Key ID（绕过轮转/冷却/排除，单次尝试）。
// keyID 为空时原样返回 ctx（不钉选）。
func WithPinnedKey(ctx context.Context, keyID string) context.Context {
	if keyID == "" {
		return ctx
	}
	return context.WithValue(ctx, pinnedKeyCtxKey{}, keyID)
}

// PinnedKeyFromContext 读取钉选 Key ID（空串 = 未钉选）。
func PinnedKeyFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(pinnedKeyCtxKey{}).(string); ok {
		return v
	}
	return ""
}
