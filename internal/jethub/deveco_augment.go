package jethub

// DevEco 请求侧改写（ref deveco-adapter.ts stream/streamAttempt +
// deveco-product.ts 的思考门限）。
//
// 出站改写三件事：
//  1. **头全集替换**：Bearer + Chat-Id（必需头，缺它上游 400）+ Session-Id
//     （会话池）+ x-deveco-* 家族 + CLI UA（见 devecoChatHeaders）；
//  2. **max_tokens 夹取**：按目录的单次输出上限本地夹取（地板 128，缺省 8192）；
//  3. **结构化思考**：目录声明 thinking 且**本次真实输出预算 ≥ 512** 时注入
//     `thinking: {type:"enabled"}`——推理进 delta.reasoning_content、content 只出
//     正文（推荐路径）。⚠️ 思考内容同样计入 completion_tokens：小预算请求
//     （标题/压缩）必须不传，否则「想了很久、一个字没回」。
//
// ⚠️ 判据用**夹取后**的预算：用户给 100000 而目录上限 32000 时夹取后仍 ≥512
// （方向无害）；真正有害的是反过来——用户给 200 却因目录上限大而误判开思考。

import (
	"context"
	"encoding/json"
	"net/http"
)

// devecoAugment 实现 RequestAugmenterFunc（经 RegisterProviderAugmenters 接线）。
func (m *Manager) devecoAugment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error) {
	acc, ok := m.FindAccount(keyID)
	if !ok || acc.Provider != "deveco" {
		return nil, errAccountNotFound(keyID)
	}
	cred, err := m.devecoCredentialFor(keyID)
	if err != nil {
		return nil, err
	}

	// 会话池：TTL 内复用同一上游会话（新建有 ≈5 次/分钟的独立闸门）。
	sessionID, chatID := devecoAcquireSession(keyID)
	messageID := devecoNewMessageID()

	// Full header reset: the deveco set IS the request identity.
	r.Header = http.Header{}
	for k, v := range devecoChatHeaders(cred, sessionID, chatID, messageID) {
		r.Header.Set(k, v)
	}

	// Body：max_tokens 夹取 + 结构化思考注入。只在真正改写时重新 Marshal
	// （与 buddy/MonkeyCode 同款纪律：无变化保持原 slice 字节透传）。
	if len(body) > 0 {
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err == nil && parsed != nil {
			if m.devecoTuneBody(parsed, upstreamModel) {
				if out, err := json.Marshal(parsed); err == nil {
					body = out
				}
			}
		}
	}
	return body, nil
}

// devecoTuneBody 按目录夹取 max_tokens 并按需注入结构化思考。返回是否改写。
func (m *Manager) devecoTuneBody(parsed map[string]any, upstreamModel string) bool {
	catalog := m.devecoCatalogForTuning()
	model, known := devecoModelByID(catalog, upstreamModel)

	changed := false
	// ① max_tokens 夹取：缺省 8192，地板 128；目录给了上限才夹（绝不编数字）。
	maxTokens := devecoDefaultMaxOutputTokens
	if n := devecoPositiveInt(parsed["max_tokens"]); n > 0 {
		maxTokens = n
	}
	clamped := maxTokens
	if clamped < devecoMinMaxTokens {
		clamped = devecoMinMaxTokens
	}
	if known && model.MaxOutputTokens > 0 && clamped > model.MaxOutputTokens {
		clamped = model.MaxOutputTokens
	}
	if clamped != maxTokens {
		parsed["max_tokens"] = clamped
		changed = true
	}

	// ② 结构化思考：目录声明 thinking 且夹取后预算 ≥ 512。客户端显式带了
	// thinking 字段 ⇒ 尊重客户端（不覆盖）。
	if _, hasThinking := parsed["thinking"]; !hasThinking &&
		known && model.Thinking != nil && *model.Thinking && clamped >= devecoMinThinkingMaxTokens {
		parsed["thinking"] = map[string]any{"type": "enabled"}
		changed = true
	}
	return changed
}

// devecoCatalogForTuning 取目录用于 tuning（远端缓存优先；缓存未命中时
// devecoRemoteModels 自带 15s 超时与并发去重，冷启动回落兜底表）。
func (m *Manager) devecoCatalogForTuning() *devecoCatalog {
	if models := m.devecoRemoteModels(context.Background()); len(models) > 0 {
		return &devecoCatalog{Models: models}
	}
	return devecoFallbackCatalog()
}
