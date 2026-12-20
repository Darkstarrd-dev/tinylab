// trace_store.go — 内存 Trace 缓存（TraceCache）+ 磁盘兜底 + 三种导出格式。
//
// TraceCache 实现 proxy.TraceSink：proxy 记录路径在媒体净化与凭据脱敏
// 完成后把整条 usage.Entry 投递进来（含 captureBody 截断后的载荷）。
// 查询优先级：内存 0ms → 磁盘 FlushTraces 兜底（traces/req/<id>.jsonl）。
//
// 安全：进入本缓存的记录已在 proxy 侧完成媒体净化（media_redact.go）
// 与凭据脱敏；本文件不再接触明文 Key，也绝不记录 sel.Key.Key。
package harness

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/usage"
)

// defaultTraceCacheMax 是内存 Trace 缓存的默认条数上限（环形淘汰）。
const defaultTraceCacheMax = 512

// TraceRecord 是内存 Trace 缓存中的一条记录（字段镜像 usage.Entry +
// Harness 调用关联 ID）。载荷已在 proxy 侧净化。
type TraceRecord struct {
	ID            string          `json:"id"`
	Timestamp     time.Time       `json:"timestamp"`
	Provider      string          `json:"provider,omitempty"`
	ProviderID    string          `json:"providerId,omitempty"`
	Model         string          `json:"model,omitempty"`
	OriginalModel string          `json:"originalModel,omitempty"`
	KeyID         string          `json:"keyId,omitempty"`
	KeyName       string          `json:"keyName,omitempty"`
	Status        string          `json:"status,omitempty"`
	LatencyMs     int64           `json:"latencyMs,omitempty"`
	TTFTMs        int64           `json:"ttftMs,omitempty"`
	InputTokens   int             `json:"inputTokens,omitempty"`
	OutputTokens  int             `json:"outputTokens,omitempty"`
	Error         string          `json:"error,omitempty"`
	Decision      string          `json:"decision,omitempty"`
	Provenance    string          `json:"provenance,omitempty"`
	Source        string          `json:"source,omitempty"`
	SessionKey    string          `json:"sessionKey,omitempty"`
	RespStatus    int             `json:"respStatus,omitempty"`
	UpstreamURL   string          `json:"upstreamUrl,omitempty"`
	ReqPayload    json.RawMessage `json:"reqPayload,omitempty"`
	RespPayload   json.RawMessage `json:"respPayload,omitempty"`
	// CallID 是 Harness 调用关联 ID（内部路由用，绝不出现在导出格式中）。
	CallID string `json:"-"`
}

// FromUsageEntry 把 usage.Entry 转换为 TraceRecord（剥离头部映射，
// 只保留诊断必需字段；头部已在 proxy 侧做过凭据脱敏，这里不再携带）。
func FromUsageEntry(e usage.Entry, callID string) TraceRecord {
	return TraceRecord{
		ID:            e.ID,
		Timestamp:     e.Timestamp,
		Provider:      e.Provider,
		ProviderID:    e.ProviderID,
		Model:         e.Model,
		OriginalModel: e.OriginalModel,
		KeyID:         e.KeyID,
		KeyName:       e.KeyName,
		Status:        e.Status,
		LatencyMs:     e.LatencyMs,
		TTFTMs:        e.TTFTMs,
		InputTokens:   e.InputTokens,
		OutputTokens:  e.OutputTokens,
		Error:         e.Error,
		Decision:      e.Decision,
		Provenance:    e.Provenance,
		Source:        e.Source,
		SessionKey:    e.SessionKey,
		RespStatus:    e.RespStatus,
		UpstreamURL:   e.UpstreamURL,
		ReqPayload:    e.ReqPayload,
		RespPayload:   e.RespPayload,
		CallID:        callID,
	}
}

// DiskTracer 是 TraceCache 磁盘兜底所需的 proxy 表面。
type DiskTracer interface {
	TracesDir() string
	FlushTraces()
}

// TraceCache 是有界环形内存 Trace 缓存 + callID 等待器 + 磁盘兜底。
type TraceCache struct {
	mu      sync.Mutex
	order   []string // ID 顺序（尾新头旧）
	records map[string]*TraceRecord
	max     int

	waiters map[string][]chan TraceRecord

	disk DiskTracer // 可空（测试）
}

// NewTraceCache 创建缓存（max <= 0 用默认值；disk 可空）。
func NewTraceCache(max int, disk DiskTracer) *TraceCache {
	if max <= 0 {
		max = defaultTraceCacheMax
	}
	return &TraceCache{
		records: make(map[string]*TraceRecord),
		max:     max,
		waiters: make(map[string][]chan TraceRecord),
		disk:    disk,
	}
}

// OnRequestRecord 实现 proxy.TraceSink：记录入库 + callID 等待器投递。
// 本方法运行在请求路径上，必须无阻塞：channel 全部非阻塞发送。
func (c *TraceCache) OnRequestRecord(entry usage.Entry, callID string) {
	rec := FromUsageEntry(entry, callID)
	c.mu.Lock()
	// 同 ID 重复到达（combo 多目标共享 reqID 的场景不存在——每目标独立
	// reqID；此处防御重复投递）：覆盖旧记录。
	if _, exists := c.records[rec.ID]; !exists {
		c.order = append(c.order, rec.ID)
		for len(c.order) > c.max {
			drop := c.order[0]
			c.order = c.order[1:]
			delete(c.records, drop)
		}
	}
	c.records[rec.ID] = &rec
	// callID 等待器投递。⚠️ 投递后**不**注销等待器：一次调用可能产生
	// 多条记录（combo fallback 多目标、无 key 终态失败 + 尝试错误），
	// 等待器由 Collect 在收口时统一注销。
	if callID != "" {
		if ws, ok := c.waiters[callID]; ok {
			for _, ch := range ws {
				select {
				case ch <- rec:
				default: // 等待器已收满/已离开：丢弃，绝不阻塞请求路径。
				}
			}
		}
	}
	c.mu.Unlock()
}

// Expect 注册一个 callID 等待器（invoke/probe 在发起调用前调用）。
func (c *TraceCache) Expect(callID string, buf int) chan TraceRecord {
	if buf <= 0 {
		buf = 4
	}
	ch := make(chan TraceRecord, buf)
	c.mu.Lock()
	c.waiters[callID] = append(c.waiters[callID], ch)
	c.mu.Unlock()
	return ch
}

// Collect 在 timeout 内收集某 callID 到达的全部记录（combo fallback
// 可能产生多条）。超时/无记录返回已收到的部分。
func (c *TraceCache) Collect(callID string, ch chan TraceRecord, timeout time.Duration) []TraceRecord {
	var out []TraceRecord
	deadline := time.After(timeout)
	// 安静窗口提前收口：recordUsage→sink 是同步投递，一次调用的全部
	// 记录在 proxy handler 返回前已入通道；收到首条记录后只等 quiet
	// 窗口确认无后续（combo 多目标），避免每次调用空耗整个 timeout。
	const quiet = 250 * time.Millisecond
	quietTimer := time.NewTimer(timeout)
	quietTimer.Stop()
	arm := func(d time.Duration) {
		if !quietTimer.Stop() {
			select {
			case <-quietTimer.C:
			default:
			}
		}
		quietTimer.Reset(d)
	}
	arm(timeout)
	defer quietTimer.Stop()
collect:
	for {
		select {
		case rec := <-ch:
			out = append(out, rec)
			arm(quiet)
		case <-quietTimer.C:
			break collect
		case <-deadline:
			break collect
		}
	}
	// 注销等待器：记录永不到达时（如钉选 key 不存在）不让 waiters
	// map 残留引用。记录本身仍安全：OnRequestRecord 先入库再投递，
	// 投递失败（通道已注销/已满）只影响本次 Collect 的关联性，
	// trace_get 仍能从缓存命中。
	c.mu.Lock()
	delete(c.waiters, callID)
	c.mu.Unlock()
	// 终态非阻塞排空：通道里可能还有已到达未收取的记录。
	// 注意：绝不 close(ch)——关闭后的通道接收立即返回零值，
	// 排空循环会无限自旋；且向已关闭通道发送会 panic。
	for {
		select {
		case rec := <-ch:
			out = append(out, rec)
		default:
			return out
		}
	}
}

// Cancel 注销 callID 等待器（幂等；Collect 已注销时为 no-op）。
// 调用方早退路径的兜底：任何 return 前未走到 Collect 的分支都必须
// 注销等待器，否则 TraceCache.waiters 永久泄漏该 callID 的通道引用。
func (c *TraceCache) Cancel(callID string) {
	c.mu.Lock()
	delete(c.waiters, callID)
	c.mu.Unlock()
}

// MarkError 把内存记录修正为 error 态（二轮盲测精修 P1-1/P2-1：桥接
// 200 外壳包错误体归一化 / 上游不可达归一化的回写路径）：Status 置
// "error"，errText 非空时覆盖 Error（替换泛化终态标记 "no available
// keys (all keys exhausted)" 或假成功的空错误）。记录不存在（已淘汰）
// 时 no-op。导出（trace_get/trace_list）即时反映修正。
func (c *TraceCache) MarkError(id string, errText string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.records[id]
	if !ok {
		return
	}
	// copy-on-write 替换指针（最终审核 P1-1）：Get()/List() 在解锁后把
	// 记录指针交给调用方读取，原地改写 *rec 会与这些解锁后的读形成
	// Data Race。替换映射条目后，读侧已持有的旧指针永不再被写入。
	cp := *rec
	cp.Status = "error"
	if errText != "" {
		cp.Error = errText
	}
	c.records[id] = &cp
}

// Get 按 ID 取记录（内存优先；miss 时返回 ok=false）。
func (c *TraceCache) Get(id string) (TraceRecord, bool) {
	c.mu.Lock()
	rec, ok := c.records[id]
	c.mu.Unlock()
	if !ok {
		return TraceRecord{}, false
	}
	return *rec, true
}

// Len 返回当前缓存条数。
func (c *TraceCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.records)
}

// TraceListFilter 是 trace_list 的过滤条件。
type TraceListFilter struct {
	Limit    int
	Provider string
	Model    string
	Status   string
	Q        string
}

// TraceListItem 是 trace_list 的单条摘要（不含载荷）。
type TraceListItem struct {
	ID           string    `json:"id"`
	Timestamp    time.Time `json:"timestamp"`
	Provider     string    `json:"provider,omitempty"`
	ProviderID   string    `json:"providerId,omitempty"`
	Model        string    `json:"model,omitempty"`
	KeyID        string    `json:"keyId,omitempty"`
	KeyName      string    `json:"keyName,omitempty"`
	Status       string    `json:"status,omitempty"`
	RespStatus   int       `json:"respStatus,omitempty"`
	LatencyMs    int64     `json:"latencyMs,omitempty"`
	InputTokens  int       `json:"inputTokens,omitempty"`
	OutputTokens int       `json:"outputTokens,omitempty"`
	Source       string    `json:"source,omitempty"`
	Error        string    `json:"error,omitempty"`
}

// List 返回过滤后的记录摘要（新→旧）。
func (c *TraceCache) List(f TraceListFilter) []TraceListItem {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	c.mu.Lock()
	// 复制顺序快照（新→旧）。
	ids := make([]string, len(c.order))
	copy(ids, c.order)
	recs := make([]*TraceRecord, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		if rec, ok := c.records[ids[i]]; ok {
			recs = append(recs, rec)
		}
	}
	c.mu.Unlock()

	q := strings.ToLower(f.Q)
	var out []TraceListItem
	for _, rec := range recs {
		if f.Provider != "" && rec.Provider != f.Provider && rec.ProviderID != f.Provider {
			continue
		}
		if f.Model != "" && rec.Model != f.Model && rec.OriginalModel != f.Model {
			continue
		}
		if f.Status != "" && rec.Status != f.Status {
			continue
		}
		if q != "" {
			hay := strings.ToLower(rec.ID + "|" + rec.Model + "|" + rec.Provider + "|" + rec.Error + "|" + rec.Decision)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, TraceListItem{
			ID: rec.ID, Timestamp: rec.Timestamp, Provider: rec.Provider,
			ProviderID: rec.ProviderID, Model: rec.Model, KeyID: rec.KeyID,
			KeyName: rec.KeyName, Status: rec.Status, RespStatus: rec.RespStatus,
			LatencyMs: rec.LatencyMs, InputTokens: rec.InputTokens,
			OutputTokens: rec.OutputTokens, Source: rec.Source, Error: rec.Error,
		})
		if len(out) >= f.Limit {
			break
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 磁盘兜底
// ---------------------------------------------------------------------------

// GetFromDisk 在内存 miss 后兜底：FlushTraces 落盘缓冲，然后扫描
// traces/req/<id>.jsonl（request 行 + attempt 行）。未命中返回 ok=false。
func (c *TraceCache) GetFromDisk(id string) (TraceRecord, []string, bool) {
	if c.disk == nil {
		return TraceRecord{}, nil, false
	}
	c.disk.FlushTraces()
	dir := c.disk.TracesDir()
	if dir == "" || !validTraceID(id) {
		return TraceRecord{}, nil, false
	}
	path := filepath.Join(dir, "req", id+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		return TraceRecord{}, nil, false
	}
	defer f.Close()

	var rec TraceRecord
	var rawLines []string
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		rawLines = append(rawLines, string(line))
		var probe struct {
			Type     string          `json:"type"`
			ReqID    string          `json:"reqID"`
			Status   string          `json:"status"`
			Error    string          `json:"error"`
			Decision string          `json:"decision"`
			Model    string          `json:"model"`
			Provider string          `json:"provider"`
			Latency  int64           `json:"latencyMs"`
			ReqBody  json.RawMessage `json:"reqBody"`
			RespBody json.RawMessage `json:"respBody"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		if probe.ReqID != "" && probe.ReqID != id {
			continue
		}
		if !found {
			rec = TraceRecord{ID: id, Provider: probe.Provider, Model: probe.Model}
			found = true
		}
		if probe.Status != "" {
			rec.Status = probe.Status
		}
		if probe.Error != "" {
			rec.Error = probe.Error
		}
		if probe.Decision != "" {
			rec.Decision = probe.Decision
		}
		if probe.Latency > 0 {
			rec.LatencyMs = probe.Latency
		}
		if len(probe.ReqBody) > 0 {
			rec.ReqPayload = probe.ReqBody
		}
		if len(probe.RespBody) > 0 {
			rec.RespPayload = probe.RespBody
		}
	}
	if !found {
		return TraceRecord{}, nil, false
	}
	return rec, rawLines, true
}

// validTraceID 校验 trace ID 只含安全字符（防路径穿越）。
func validTraceID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// 导出格式
// ---------------------------------------------------------------------------

// RenderStructured 输出结构化 JSON（内存记录或磁盘记录）。
func RenderStructured(rec TraceRecord) map[string]any {
	return map[string]any{
		"id": rec.ID, "timestamp": rec.Timestamp, "provider": rec.Provider,
		"providerId": rec.ProviderID, "model": rec.Model, "originalModel": rec.OriginalModel,
		"keyId": rec.KeyID, "keyName": rec.KeyName, "status": rec.Status,
		"respStatus": rec.RespStatus, "latencyMs": rec.LatencyMs, "ttftMs": rec.TTFTMs,
		"inputTokens": rec.InputTokens, "outputTokens": rec.OutputTokens,
		// 二轮盲测精修 P2-1：补齐 totalTokens（优先 respPayload.usage
		// 的 total_tokens，否则 inputTokens + outputTokens）。
		"totalTokens": structuredTotalTokens(rec),
		"error":       rec.Error, "decision": rec.Decision, "provenance": rec.Provenance,
		"source": rec.Source, "sessionKey": rec.SessionKey, "upstreamUrl": rec.UpstreamURL,
		"reqPayload": rec.ReqPayload, "respPayload": rec.RespPayload,
	}
}

// structuredTotalTokens totalTokens 补齐（二轮盲测精修 P2-1）：优先取
// respPayload.usage 的 total_tokens/totalTokens（OpenAI/Anthropic/Google
// usage 形状，含 response/result/body 一层嵌套）；否则回落
// inputTokens + outputTokens。
func structuredTotalTokens(rec TraceRecord) int {
	if total, ok := extractUsageTotal(rec.RespPayload); ok {
		return total
	}
	return rec.InputTokens + rec.OutputTokens
}

// extractUsageTotal 从载荷的 usage/usageMetadata 对象提取总 token 数。
func extractUsageTotal(payload []byte) (int, bool) {
	if len(payload) == 0 || !json.Valid(payload) {
		return 0, false
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return 0, false
	}
	candidates := []map[string]any{m}
	for _, k := range []string{"response", "result", "body"} {
		if sub, isMap := m[k].(map[string]any); isMap {
			candidates = append(candidates, sub)
		}
	}
	for _, c := range candidates {
		if u, isMap := c["usage"].(map[string]any); isMap {
			if t := jsonInt(u["total_tokens"]); t > 0 {
				return t, true
			}
			if t := jsonInt(u["totalTokens"]); t > 0 {
				return t, true
			}
		}
		if um, isMap := c["usageMetadata"].(map[string]any); isMap {
			if t := jsonInt(um["totalTokenCount"]); t > 0 {
				return t, true
			}
		}
	}
	return 0, false
}

// RenderRawJSONL 输出原始 JSONL 行（磁盘记录原样；内存记录重建一行）。
func RenderRawJSONL(rec TraceRecord, diskLines []string) string {
	if len(diskLines) > 0 {
		return strings.Join(diskLines, "\n")
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return ""
	}
	return string(b)
}

// RenderOTLPLite 输出精简 OTLP 风格 span（traceId/spanId 由记录 ID 派生，
// attributes 承载诊断字段；不含任何载荷明文——载荷已在 proxy 侧净化）。
func RenderOTLPLite(rec TraceRecord) map[string]any {
	traceID := fmt.Sprintf("%032x", fnv1a(rec.ID))
	spanID := fmt.Sprintf("%016x", fnv1a(rec.ID+":span"))
	startNs := rec.Timestamp.UnixNano()
	if startNs <= 0 {
		startNs = time.Now().UnixNano()
	}
	endNs := startNs + rec.LatencyMs*int64(time.Millisecond)
	statusCode := "STATUS_UNSET"
	if rec.Status == "error" {
		statusCode = "STATUS_ERROR"
	} else if rec.Status == "success" {
		statusCode = "STATUS_OK"
	}
	attrs := []map[string]any{
		{"key": "tinylab.provider", "value": map[string]any{"stringValue": rec.Provider}},
		{"key": "tinylab.model", "value": map[string]any{"stringValue": rec.Model}},
		{"key": "tinylab.key_id", "value": map[string]any{"stringValue": rec.KeyID}},
		{"key": "tinylab.key_name", "value": map[string]any{"stringValue": rec.KeyName}},
		{"key": "tinylab.http.status", "value": map[string]any{"intValue": fmt.Sprintf("%d", rec.RespStatus)}},
		{"key": "tinylab.decision", "value": map[string]any{"stringValue": rec.Decision}},
		{"key": "tinylab.source", "value": map[string]any{"stringValue": rec.Source}},
		{"key": "tinylab.upstream_url", "value": map[string]any{"stringValue": rec.UpstreamURL}},
	}
	if rec.Error != "" {
		attrs = append(attrs, map[string]any{"key": "tinylab.error", "value": map[string]any{"stringValue": rec.Error}})
	}
	if rec.InputTokens > 0 || rec.OutputTokens > 0 {
		attrs = append(attrs,
			map[string]any{"key": "tinylab.tokens.input", "value": map[string]any{"intValue": fmt.Sprintf("%d", rec.InputTokens)}},
			map[string]any{"key": "tinylab.tokens.output", "value": map[string]any{"intValue": fmt.Sprintf("%d", rec.OutputTokens)}},
		)
	}
	return map[string]any{
		"resourceSpans": []any{map[string]any{
			"resource": map[string]any{"attributes": []any{
				map[string]any{"key": "tinylab.service", "value": map[string]any{"stringValue": "tinylab"}},
			}},
			"scopeSpans": []any{map[string]any{
				"scope": map[string]any{"name": "tinylab.harness", "version": "1"},
				"spans": []any{map[string]any{
					"traceId":           traceID,
					"spanId":            spanID,
					"name":              "tinylab.proxy." + rec.Model,
					"kind":              3, // SPAN_KIND_SERVER — 代理转发的服务端 span
					"startTimeUnixNano": fmt.Sprintf("%d", startNs),
					"endTimeUnixNano":   fmt.Sprintf("%d", endNs),
					"attributes":        attrs,
					"status":            map[string]any{"code": statusCode, "message": rec.Error},
				}},
			}},
		}},
	}
}

// fnv1a 是 FNV-1a 32 位哈希（traceId/spanId 派生，稳定且无依赖）。
func fnv1a(s string) uint32 {
	var h uint32 = 2166136261
	for i := range len(s) {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

// SortTraceItems 按时间新→旧排序（磁盘索引合并后用）。
func SortTraceItems(items []TraceListItem) {
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Timestamp.After(items[j].Timestamp)
	})
}
