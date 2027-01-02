package proxy

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/util"
)

// streamMetrics 封装单次流式响应的实时 token / RES / CT 统计、加密推理标记、
// 首内容时间戳以及 250ms 后台进度广播 goroutine。
type streamMetrics struct {
	inputTokens             atomic.Int64
	outputTokens            atomic.Int64
	upstreamReasoningTokens atomic.Int64
	contentCharsTotal       atomic.Int64
	reasoningCharsTotal     atomic.Int64
	reasoningEncrypted      atomic.Bool
	firstContentMs          atomic.Int64
	// lastChatChunkMs 记录最近一条已翻译 chat row 的 UnixMilli，用于混合流去重；
	// 仅由单读循环 goroutine 访问，不加锁。
	lastChatChunkMs int64

	stopOnce sync.Once
	done     chan struct{}
	wg       sync.WaitGroup
}

// startBroadcaster 启动 250ms 周期的后台进度广播 goroutine，独立于上游读取节奏
// 向 EntryTracker 与 RequestUpdates 推送实时 token/RES/CT 变化。
// reqID 为空或 h 为 nil 时不启动后台 goroutine。
func (m *streamMetrics) startBroadcaster(h *Handler, reqID string) {
	if h == nil || reqID == "" {
		return
	}
	m.done = make(chan struct{})
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		var lastPush time.Time
		var lastIn, lastOut, lastRes, lastCt int64
		for {
			select {
			case <-m.done:
				return
			case <-ticker.C:
				it := m.inputTokens.Load()
				ot := m.outputTokens.Load()
				ur := m.upstreamReasoningTokens.Load()
				cc := m.contentCharsTotal.Load()
				rc := m.reasoningCharsTotal.Load()
				// 实时分项估算：上游 usage 可能仅在流末到达（或完全不返回），
				// 故回退到本地字符计数；存在不透明加密推理且无明文时以 -1（"enc" 哨兵）表示。
				effRes := int(ur)
				if effRes <= 0 {
					effRes = applyReasoningSentinel(int(rc/4), rc, m.reasoningEncrypted.Load())
				}
				effCt := int(cc / 4)
				eff := int(ot)
				if eff == 0 && splitOutputTotal(effRes, effCt) > 0 {
					eff = splitOutputTotal(effRes, effCt)
				}
				if it == lastIn && int64(eff) == lastOut && int64(effRes) == lastRes && int64(effCt) == lastCt {
					continue
				}
				if time.Since(lastPush) < 200*time.Millisecond {
					continue
				}
				lastPush = time.Now()
				lastIn, lastOut, lastRes, lastCt = it, int64(eff), int64(effRes), int64(effCt)
				inForTracker := -1
				if it > 0 {
					inForTracker = int(it)
				}
				if h.EntryTracker != nil {
					h.EntryTracker.UpdateTokensSplit(reqID, inForTracker, eff, effRes, effCt)
				}
				h.broadcastTokensSplit(reqID, int(it), eff, effRes, effCt, m.firstContentMs.Load())
			}
		}
	}()
}

// stop 幂等停止后台广播 goroutine 并等待其安全退出，避免测试竞态与 goroutine 泄漏。
func (m *streamMetrics) stop() {
	m.stopOnce.Do(func() {
		if m.done != nil {
			close(m.done)
		}
		m.wg.Wait()
	})
}

// finalize 计算流结束时的终态 token 统计：
//   - 若无上游 reasoning_tokens，回退到本地字符估算并处理 enc 哨兵（-1）；
//   - 若 outputTokens 为 0 且分项和 > 0，回填 splitOutputTotal 并写回 outputTokens；
//   - 若上游报告了 reasoning_tokens 且 outputTokens >= finalRes，重算 finalCt = outputTokens - finalRes。
func (m *streamMetrics) finalize() (inTok, outTok, finalRes, finalCt int) {
	ur := m.upstreamReasoningTokens.Load()
	finalRes = int(ur)
	if finalRes <= 0 {
		rc := m.reasoningCharsTotal.Load()
		finalRes = applyReasoningSentinel(int(rc/4), rc, m.reasoningEncrypted.Load())
	}
	finalCt = int(m.contentCharsTotal.Load() / 4)
	finalOut := int(m.outputTokens.Load())
	if finalOut == 0 && splitOutputTotal(finalRes, finalCt) > 0 {
		finalOut = splitOutputTotal(finalRes, finalCt)
		m.outputTokens.Store(int64(finalOut))
	}
	if finalOut > 0 && ur > 0 && finalOut >= finalRes {
		finalCt = finalOut - finalRes
	}
	return int(m.inputTokens.Load()), finalOut, finalRes, finalCt
}

// extractSSEPayload 从单条 SSE data payload 中提取用量、推理 token、
// 加密推理标记、可选的 Gemini thought_signature，并在 countSplit 为真时
// 增量统计 CT/RES 字符数与首内容时间戳。
func (m *streamMetrics) extractSSEPayload(
	payload []byte,
	entryFormat combo.EntryFormat,
	isGeminiCompat bool,
	sigCache SignatureCacheProvider,
	nowMs int64,
	countSplit bool,
) (ct, res int) {
	if len(payload) == 0 {
		return 0, 0
	}
	if entryFormat == combo.EntryFormatAnthropic {
		// Anthropic 流式 usage 分散在 message_start（input_tokens）与
		// message_delta（output_tokens）两个事件中，不能走 OpenAI 提取器以免覆盖清零。
		if in, out, ok := parseAnthropicSSEUsage(payload); ok {
			if in > 0 {
				m.inputTokens.Store(int64(in))
			}
			if out > 0 {
				m.outputTokens.Store(int64(out))
			}
		}
	} else if in, out := util.ExtractTokens(payload); in > 0 || out > 0 {
		// 按字段条件写入：单边 usage chunk 不覆盖另一边已有计数。
		if in > 0 {
			m.inputTokens.Store(int64(in))
		}
		if out > 0 {
			m.outputTokens.Store(int64(out))
		}
	}
	if rt := util.ExtractReasoningTokens(payload); rt > 0 {
		m.upstreamReasoningTokens.Store(int64(rt))
	}
	if isGeminiCompat && sigCache != nil {
		if id, sig, ok := extractThoughtSignature(payload); ok {
			sigCache.Put(id, sig)
		}
	}
	if !m.reasoningEncrypted.Load() && sseHasEncryptedReasoning(payload) {
		m.reasoningEncrypted.Store(true)
	}
	if countSplit {
		ct, res = countContentSplit(payload, nowMs, &m.lastChatChunkMs)
		if ct > 0 {
			m.contentCharsTotal.Add(int64(ct))
		}
		if res > 0 {
			m.reasoningCharsTotal.Add(int64(res))
		}
		if (ct > 0 || res > 0) && m.firstContentMs.Load() == 0 {
			m.firstContentMs.CompareAndSwap(0, nowMs)
		}
	}
	return ct, res
}
