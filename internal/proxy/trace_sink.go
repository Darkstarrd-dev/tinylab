// trace_sink.go — 内存 Trace 消费面（harness.TraceCache 实现本接口）。
//
// proxy 不导入任何消费者：recordUsage / recordNoKeyFailure 在净化完成后
// 回调 sink，把整条 usage.Entry（含已净化的 Req/Resp 载荷）交给内存
// Trace 缓存。sink panic 绝不影响请求路径。
package proxy

import (
	"net/http"

	"github.com/tinylab/tinylab/internal/usage"
)

// TraceCallHeader 是 Harness invoke/probe 携带的调用关联头：值为本进程
// 唯一 callID。recordUsage 读取它并随记录一并交给 sink，使 Harness 能把
// 异步到达的 trace 记录精确关联回发起调用（combo fallback 多目标时同一
// callID 可关联多条记录）。
const TraceCallHeader = "X-TinyLab-Trace-Call"

// TraceSink 是内存 Trace 消费接口（由 internal/harness.TraceCache 实现）。
type TraceSink interface {
	// OnRequestRecord 在一条请求记录完成净化后回调。entry 的载荷已经过
	// RedactBodyForTrace + 凭据脱敏 + captureBody 截断；callID 来自
	// TraceCallHeader（空 = 非 Harness 发起）。实现不得阻塞请求路径。
	OnRequestRecord(entry usage.Entry, callID string)
}

// traceSinkBox 是 atomic.Pointer 的接口包装（atomic.Pointer 需要具体类型）。
type traceSinkBox struct{ s TraceSink }

// SetTraceSink 注册内存 Trace 消费面（app 组装期调用一次；传 nil 清除）。
func (h *Handler) SetTraceSink(s TraceSink) {
	if s == nil {
		h.traceSink.Store(nil)
		return
	}
	h.traceSink.Store(&traceSinkBox{s: s})
}

// TraceSinkFor 返回当前注册的 sink（未注册返回 nil）。
func (h *Handler) TraceSinkFor() TraceSink {
	if b := h.traceSink.Load(); b != nil {
		return b.s
	}
	return nil
}

// notifyTraceSink 安全回调 sink：recover 兜底，绝不让消费面缺陷击穿请求路径。
func (h *Handler) notifyTraceSink(entry usage.Entry, callID string) {
	b := h.traceSink.Load()
	if b == nil || b.s == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			h.logger.Warn("trace sink panic recovered: %v", r)
		}
	}()
	b.s.OnRequestRecord(entry, callID)
}

// callIDFromHeaders 从请求头提取 Harness 调用关联 ID。
func callIDFromHeaders(headers http.Header) string {
	if headers == nil {
		return ""
	}
	return headers.Get(TraceCallHeader)
}
