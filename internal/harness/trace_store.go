// trace_store.go — 内存 Trace 缓存（TraceCache）+ 磁盘兜底 + 强制脱敏 + 三种导出格式。
//
// TraceCache 实现 proxy.TraceSink：proxy 记录路径在媒体净化与凭据脱敏
// 完成后把整条 usage.Entry 投递进来（含 captureBody 截断后的载荷）。
// 查询优先级：内存 0ms → 磁盘 FlushTraces 兜底（traces/req/<id>.jsonl）。
//
// 安全红线：
//   - 即使本地调试关闭了 trace.redactSensitive，所有经由 Harness 返回给智能体
//     的 Trace（内存 / 磁盘 / raw-jsonl / otlp-lite）都必须执行强制凭据与头部脱敏
//     （API Key / Cookie / Set-Cookie / CSRF / Authorization / URL 凭据），并经由
//     proxy.RedactBodyForTrace 净化多模态载荷。
package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tinylab/tinylab/internal/logredact"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/usage"
)

// defaultTraceCacheMax 是内存 Trace 缓存的默认条数上限（环形淘汰）。
const defaultTraceCacheMax = 512

// maxAttemptsPerTrace 单条 Trace 在内存中最多保留的尝试次数，防重试风暴 OOM。
const maxAttemptsPerTrace = 16

const (
	defaultMaxBodyBytes = 8 * 1024
	hardMaxBodyBytes    = 64 * 1024
	minCredentialLen    = 8
)

var (
	traceIndexFileRe = regexp.MustCompile(`^index-(\d{8})\.jsonl$`)
	traceYYYYMMDDRe  = regexp.MustCompile(`^\d{8}$`)
)

// TraceAttempt 记录同一 reqID 的单次上游尝试明细。
type TraceAttempt struct {
	N               int                 `json:"n"`
	Timestamp       time.Time           `json:"timestamp"`
	ProviderID      string              `json:"providerId,omitempty"`
	Provider        string              `json:"provider,omitempty"`
	Model           string              `json:"model,omitempty"`
	KeyID           string              `json:"keyId,omitempty"`
	KeyName         string              `json:"keyName,omitempty"`
	UpstreamURL     string              `json:"upstreamUrl,omitempty"`
	Status          string              `json:"status,omitempty"`
	RespStatus      int                 `json:"respStatus,omitempty"`
	LatencyMs       int64               `json:"latencyMs,omitempty"`
	TTFTMs          int64               `json:"ttftMs,omitempty"`
	InputTokens     int                 `json:"inputTokens,omitempty"`
	OutputTokens    int                 `json:"outputTokens,omitempty"`
	ReasoningTokens int                 `json:"reasoningTokens,omitempty"`
	ContentTokens   int                 `json:"contentTokens,omitempty"`
	Decision        string              `json:"decision,omitempty"`
	Error           string              `json:"error,omitempty"`
	ReqHeaders      map[string][]string `json:"reqHeaders,omitempty"`
	RespHeaders     map[string][]string `json:"respHeaders,omitempty"`
	RespPayload     json.RawMessage     `json:"respPayload,omitempty"`
}

// TraceRecord 是内存 Trace 缓存中的一条记录（字段镜像 usage.Entry +
// 多尝试时间线 + Harness 调用关联 ID）。载荷已在 proxy 侧净化，且导出前
// 再做强制脱敏。
type TraceRecord struct {
	ID              string              `json:"id"`
	Timestamp       time.Time           `json:"timestamp"`
	Provider        string              `json:"provider,omitempty"`
	ProviderID      string              `json:"providerId,omitempty"`
	Model           string              `json:"model,omitempty"`
	OriginalModel   string              `json:"originalModel,omitempty"`
	KeyID           string              `json:"keyId,omitempty"`
	KeyName         string              `json:"keyName,omitempty"`
	Status          string              `json:"status,omitempty"`
	LatencyMs       int64               `json:"latencyMs,omitempty"`
	TTFTMs          int64               `json:"ttftMs,omitempty"`
	InputTokens     int                 `json:"inputTokens,omitempty"`
	OutputTokens    int                 `json:"outputTokens,omitempty"`
	ReasoningTokens int                 `json:"reasoningTokens,omitempty"`
	ContentTokens   int                 `json:"contentTokens,omitempty"`
	Error           string              `json:"error,omitempty"`
	Decision        string              `json:"decision,omitempty"`
	Provenance      string              `json:"provenance,omitempty"`
	Source          string              `json:"source,omitempty"`
	SessionKey      string              `json:"sessionKey,omitempty"`
	RespStatus      int                 `json:"respStatus,omitempty"`
	UpstreamURL     string              `json:"upstreamUrl,omitempty"`
	ReqHeaders      map[string][]string `json:"reqHeaders,omitempty"`
	RespHeaders     map[string][]string `json:"respHeaders,omitempty"`
	ReqPayload      json.RawMessage     `json:"reqPayload,omitempty"`
	RespPayload     json.RawMessage     `json:"respPayload,omitempty"`
	Attempts        []TraceAttempt      `json:"attempts,omitempty"`
	// CallID 是 Harness 调用关联 ID（内部路由用，绝不出现在导出格式中）。
	CallID string `json:"-"`
}

// FromUsageEntry 把 usage.Entry 转换为 TraceRecord。头部始终过 logredact
// 脱敏复制，不保留原始指针引用。
func FromUsageEntry(e usage.Entry, callID string) TraceRecord {
	reqH := logredact.MaskHeaderMap(e.ReqHeaders, "")
	respH := logredact.MaskHeaderMap(e.RespHeaders, "")
	att := TraceAttempt{
		N:               1,
		Timestamp:       e.Timestamp,
		ProviderID:      e.ProviderID,
		Provider:        e.Provider,
		Model:           e.Model,
		KeyID:           e.KeyID,
		KeyName:         e.KeyName,
		UpstreamURL:     logredact.MaskURL(e.UpstreamURL, ""),
		Status:          e.Status,
		RespStatus:      e.RespStatus,
		LatencyMs:       e.LatencyMs,
		TTFTMs:          e.TTFTMs,
		InputTokens:     e.InputTokens,
		OutputTokens:    e.OutputTokens,
		ReasoningTokens: e.ReasoningTokens,
		ContentTokens:   e.ContentTokens,
		Decision:        e.Decision,
		Error:           e.Error,
		ReqHeaders:      reqH,
		RespHeaders:     respH,
		RespPayload:     cloneRawMessage(e.RespPayload),
	}
	return TraceRecord{
		ID:              e.ID,
		Timestamp:       e.Timestamp,
		Provider:        e.Provider,
		ProviderID:      e.ProviderID,
		Model:           e.Model,
		OriginalModel:   e.OriginalModel,
		KeyID:           e.KeyID,
		KeyName:         e.KeyName,
		Status:          e.Status,
		LatencyMs:       e.LatencyMs,
		TTFTMs:          e.TTFTMs,
		InputTokens:     e.InputTokens,
		OutputTokens:    e.OutputTokens,
		ReasoningTokens: e.ReasoningTokens,
		ContentTokens:   e.ContentTokens,
		Error:           e.Error,
		Decision:        e.Decision,
		Provenance:      e.Provenance,
		Source:          e.Source,
		SessionKey:      e.SessionKey,
		RespStatus:      e.RespStatus,
		UpstreamURL:     logredact.MaskURL(e.UpstreamURL, ""),
		ReqHeaders:      reqH,
		RespHeaders:     respH,
		ReqPayload:      cloneRawMessage(e.ReqPayload),
		RespPayload:     cloneRawMessage(e.RespPayload),
		Attempts:        []TraceAttempt{att},
		CallID:          callID,
	}
}

func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)
	return cp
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

// Clear 线程安全地清空内存 Trace 缓存，返回被清理的记录条数（不影响活跃 waiters）。
func (c *TraceCache) Clear() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	cleared := len(c.records)
	c.order = nil
	c.records = make(map[string]*TraceRecord)
	return cleared
}

// OnRequestRecord 实现 proxy.TraceSink：记录入库 + 同 ID 多尝试累积 + callID 等待器投递。
// 本方法运行在请求路径上，必须无阻塞：channel 全部非阻塞发送。
func (c *TraceCache) OnRequestRecord(entry usage.Entry, callID string) {
	rec := FromUsageEntry(entry, callID)
	c.mu.Lock()
	if existing, exists := c.records[rec.ID]; !exists {
		c.order = append(c.order, rec.ID)
		for len(c.order) > c.max {
			drop := c.order[0]
			c.order = c.order[1:]
			delete(c.records, drop)
		}
		c.records[rec.ID] = &rec
	} else {
		// Copy-on-write: merge attempts on retry so agents see full failover
		// timeline rather than only the final attempt.
		merged := rec
		prevAttempts := make([]TraceAttempt, len(existing.Attempts))
		copy(prevAttempts, existing.Attempts)
		if len(rec.Attempts) > 0 {
			nextAtt := rec.Attempts[0]
			nextAtt.N = len(prevAttempts) + 1
			if len(prevAttempts) >= maxAttemptsPerTrace {
				prevAttempts = append(prevAttempts[1:], nextAtt)
			} else {
				prevAttempts = append(prevAttempts, nextAtt)
			}
		}
		merged.Attempts = prevAttempts
		if len(merged.ReqPayload) == 0 {
			merged.ReqPayload = existing.ReqPayload
		}
		if len(merged.ReqHeaders) == 0 {
			merged.ReqHeaders = existing.ReqHeaders
		}
		if merged.OriginalModel == "" {
			merged.OriginalModel = existing.OriginalModel
		}
		if merged.Provenance == "" {
			merged.Provenance = existing.Provenance
		}
		if merged.Source == "" {
			merged.Source = existing.Source
		}
		if merged.SessionKey == "" {
			merged.SessionKey = existing.SessionKey
		}
		c.records[rec.ID] = &merged
		rec = merged
	}
	// callID 等待器投递。⚠️ 投递后**不**注销等待器：一次调用可能产生
	// 多条记录（combo fallback 多目标、无 key 终态失败 + 尝试错误），
	// 等待器由 Collect 在收口时统一注销。
	if callID != "" {
		if ws, ok := c.waiters[callID]; ok {
			for _, ch := range ws {
				select {
				case ch <- rec:
				default:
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
	c.mu.Lock()
	delete(c.waiters, callID)
	c.mu.Unlock()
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
func (c *TraceCache) Cancel(callID string) {
	c.mu.Lock()
	delete(c.waiters, callID)
	c.mu.Unlock()
}

// MarkError 把内存记录修正为 error 态（copy-on-write 替换指针，避免 data race）。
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
	cp := *rec
	cp.Status = "error"
	if errText != "" {
		cp.Error = errText
	}
	if len(rec.Attempts) > 0 {
		atts := make([]TraceAttempt, len(rec.Attempts))
		copy(atts, rec.Attempts)
		atts[len(atts)-1].Status = "error"
		if errText != "" {
			atts[len(atts)-1].Error = errText
		}
		cp.Attempts = atts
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
	cp := *rec
	if len(rec.Attempts) > 0 {
		cp.Attempts = make([]TraceAttempt, len(rec.Attempts))
		copy(cp.Attempts, rec.Attempts)
	}
	return cp, true
}

// Len 返回当前缓存条数。
func (c *TraceCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.records)
}

// SnapshotAll 返回内存缓存中全部记录的副本（新→旧）。
func (c *TraceCache) SnapshotAll() []TraceRecord {
	c.mu.Lock()
	ids := make([]string, len(c.order))
	copy(ids, c.order)
	out := make([]TraceRecord, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		if rec, ok := c.records[ids[i]]; ok {
			cp := *rec
			if len(rec.Attempts) > 0 {
				cp.Attempts = make([]TraceAttempt, len(rec.Attempts))
				copy(cp.Attempts, rec.Attempts)
			}
			out = append(out, cp)
		}
	}
	c.mu.Unlock()
	return out
}

// TraceListFilter 是 trace_list 的过滤条件。
type TraceListFilter struct {
	Source          string `json:"source,omitempty"` // "memory" | "disk" | "all"
	Date            string `json:"date,omitempty"`   // YYYY-MM-DD or YYYYMMDD
	Origin          string `json:"origin,omitempty"` // "proxy" | "playground" | "harness" | "all"
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	KeyID           string `json:"keyId,omitempty"`
	SessionKey      string `json:"sessionKey,omitempty"`
	Provenance      string `json:"provenance,omitempty"`
	Status          string `json:"status,omitempty"`
	OnlyErrors      bool   `json:"onlyErrors,omitempty"`
	IncludeInflight bool   `json:"includeInflight,omitempty"`
	Dedup           *bool  `json:"dedup,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Offset          int    `json:"offset,omitempty"`
	Q               string `json:"q,omitempty"`
}

// TraceListItem 是 trace_list 的单条摘要（不含载荷）。
type TraceListItem struct {
	ID              string    `json:"id"`
	Timestamp       time.Time `json:"timestamp"`
	Provider        string    `json:"provider,omitempty"`
	ProviderID      string    `json:"providerId,omitempty"`
	Model           string    `json:"model,omitempty"`
	OriginalModel   string    `json:"originalModel,omitempty"`
	KeyID           string    `json:"keyId,omitempty"`
	KeyName         string    `json:"keyName,omitempty"`
	Status          string    `json:"status,omitempty"`
	RespStatus      int       `json:"respStatus,omitempty"`
	LatencyMs       int64     `json:"latencyMs,omitempty"`
	TTFTMs          int64     `json:"ttftMs,omitempty"`
	InputTokens     int       `json:"inputTokens,omitempty"`
	OutputTokens    int       `json:"outputTokens,omitempty"`
	ReasoningTokens int       `json:"reasoningTokens,omitempty"`
	ContentTokens   int       `json:"contentTokens,omitempty"`
	Decision        string    `json:"decision,omitempty"`
	Provenance      string    `json:"provenance,omitempty"`
	Source          string    `json:"source,omitempty"`
	SessionKey      string    `json:"sessionKey,omitempty"`
	AttemptCount    int       `json:"attemptCount,omitempty"`
	Inflight        bool      `json:"inflight,omitempty"`
	ElapsedMs       int64     `json:"elapsedMs,omitempty"`
	Error           string    `json:"error,omitempty"`
}

// TraceDateItem 是磁盘 Trace 日期清单条目。
type TraceDateItem struct {
	Date      string `json:"date"`
	Count     int    `json:"count"`
	LineCount int    `json:"lineCount"`
	SizeBytes int64  `json:"sizeBytes"`
}

func matchOrigin(origin, source, provenance string) bool {
	origin = strings.ToLower(strings.TrimSpace(origin))
	if origin == "" || origin == "all" {
		return true
	}
	switch origin {
	case "playground":
		return strings.EqualFold(source, "playground")
	case "harness":
		return strings.HasPrefix(strings.ToLower(provenance), "harness:") || strings.EqualFold(source, "harness")
	case "proxy":
		return !strings.EqualFold(source, "playground") && !strings.HasPrefix(strings.ToLower(provenance), "harness:")
	default:
		return true
	}
}

func matchTraceItemFilter(item TraceListItem, f TraceListFilter) bool {
	if f.Provider != "" && item.Provider != f.Provider && item.ProviderID != f.Provider {
		return false
	}
	if f.Model != "" && item.Model != f.Model && item.OriginalModel != f.Model {
		return false
	}
	if f.KeyID != "" && item.KeyID != f.KeyID && item.KeyName != f.KeyID {
		return false
	}
	if f.SessionKey != "" && item.SessionKey != f.SessionKey {
		return false
	}
	if f.Provenance != "" && !strings.Contains(strings.ToLower(item.Provenance), strings.ToLower(f.Provenance)) {
		return false
	}
	if !matchOrigin(f.Origin, item.Source, item.Provenance) {
		return false
	}
	if f.OnlyErrors && item.Status != "error" {
		return false
	}
	if f.Status != "" && item.Status != f.Status {
		return false
	}
	if f.Q != "" {
		q := strings.ToLower(f.Q)
		hay := strings.ToLower(item.ID + "|" + item.Model + "|" + item.OriginalModel + "|" +
			item.Provider + "|" + item.ProviderID + "|" + item.KeyName + "|" +
			item.SessionKey + "|" + item.Provenance + "|" + item.Error + "|" + item.Decision)
		if !strings.Contains(hay, q) {
			return false
		}
	}
	return true
}

func traceRecordToItem(rec *TraceRecord) TraceListItem {
	attCount := len(rec.Attempts)
	if attCount == 0 {
		attCount = 1
	}
	return TraceListItem{
		ID:              rec.ID,
		Timestamp:       rec.Timestamp,
		Provider:        rec.Provider,
		ProviderID:      rec.ProviderID,
		Model:           rec.Model,
		OriginalModel:   rec.OriginalModel,
		KeyID:           rec.KeyID,
		KeyName:         rec.KeyName,
		Status:          rec.Status,
		RespStatus:      rec.RespStatus,
		LatencyMs:       rec.LatencyMs,
		TTFTMs:          rec.TTFTMs,
		InputTokens:     rec.InputTokens,
		OutputTokens:    rec.OutputTokens,
		ReasoningTokens: rec.ReasoningTokens,
		ContentTokens:   rec.ContentTokens,
		Decision:        rec.Decision,
		Provenance:      rec.Provenance,
		Source:          rec.Source,
		SessionKey:      rec.SessionKey,
		AttemptCount:    attCount,
		Error:           rec.Error,
	}
}

// List 返回内存缓存中过滤后的记录摘要（新→旧）。
func (c *TraceCache) List(f TraceListFilter) []TraceListItem {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > 5000 {
		offset = 5000
	}
	recs := c.SnapshotAll()
	var matched []TraceListItem
	for i := range recs {
		item := traceRecordToItem(&recs[i])
		if !matchTraceItemFilter(item, f) {
			continue
		}
		matched = append(matched, item)
	}
	if offset >= len(matched) {
		return nil
	}
	end := offset + limit
	if end > len(matched) {
		end = len(matched)
	}
	return matched[offset:end]
}

// ---------------------------------------------------------------------------
// 磁盘兜底：日期清单、按日索引列表、单条详情完整还原
// ---------------------------------------------------------------------------

func normalizeHarnessTraceDate(date string) (string, bool) {
	fileDate := strings.ReplaceAll(strings.TrimSpace(date), "-", "")
	if !traceYYYYMMDDRe.MatchString(fileDate) {
		return "", false
	}
	if _, err := time.Parse("20060102", fileDate); err != nil {
		return "", false
	}
	return fileDate, true
}

// DiskDates 列出磁盘 traces 目录中所有日期索引文件（降序），先 FlushTraces。
func (c *TraceCache) DiskDates() []TraceDateItem {
	if c.disk == nil {
		return nil
	}
	c.disk.FlushTraces()
	dir := c.disk.TracesDir()
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []TraceDateItem
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m := traceIndexFileRe.FindStringSubmatch(entry.Name())
		if m == nil {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		ds := m[1]
		formatted := ds[:4] + "-" + ds[4:6] + "-" + ds[6:]
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		unique := make(map[string]struct{})
		lineCount := 0
		anonCount := 0
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				continue
			}
			lineCount++
			var meta struct {
				ReqID string `json:"reqID"`
			}
			if json.Unmarshal([]byte(line), &meta) == nil && meta.ReqID != "" {
				unique[meta.ReqID] = struct{}{}
			} else {
				anonCount++
			}
		}
		f.Close()
		out = append(out, TraceDateItem{
			Date:      formatted,
			Count:     len(unique) + anonCount,
			LineCount: lineCount,
			SizeBytes: info.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date > out[j].Date })
	return out
}

// ListFromDisk 从 index-YYYYMMDD.jsonl 流式读取并筛选（默认按 reqID 去重保留最后一条）。
func (c *TraceCache) ListFromDisk(date string, f TraceListFilter) ([]TraceListItem, int, error) {
	if c.disk == nil {
		return nil, 0, nil
	}
	c.disk.FlushTraces()
	dir := c.disk.TracesDir()
	if dir == "" {
		return nil, 0, nil
	}
	fileDate, ok := normalizeHarnessTraceDate(date)
	if !ok {
		return nil, 0, fmt.Errorf("invalid date format: %q (expected YYYY-MM-DD or YYYYMMDD)", date)
	}
	path := filepath.Join(dir, "index-"+fileDate+".jsonl")
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer file.Close()

	dedup := true
	if f.Dedup != nil {
		dedup = *f.Dedup
	}

	type diskRow struct {
		lineNo int
		item   TraceListItem
	}
	latestByReq := make(map[string]diskRow)
	attemptCounts := make(map[string]int)
	var rawRows []diskRow

	lineNo := 0
	sc := bufio.NewScanner(file)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		lineNo++
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		var rec struct {
			TS              string `json:"ts"`
			ReqID           string `json:"reqID"`
			ProviderID      string `json:"providerId"`
			Provider        string `json:"provider"`
			Model           string `json:"model"`
			OriginalModel   string `json:"originalModel"`
			KeyID           string `json:"keyID"`
			KeyName         string `json:"keyName"`
			Status          string `json:"status"`
			RespStatus      int    `json:"respStatus"`
			LatencyMs       int64  `json:"latencyMs"`
			TTFTMs          int64  `json:"ttftMs"`
			InputTokens     int    `json:"inputTokens"`
			OutputTokens    int    `json:"outputTokens"`
			ReasoningTokens int    `json:"reasoningTokens"`
			ContentTokens   int    `json:"contentTokens"`
			Decision        string `json:"decision"`
			Provenance      string `json:"provenance"`
			Source          string `json:"source"`
			Session         string `json:"session"`
			Error           string `json:"error"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		ts, _ := time.Parse(time.RFC3339Nano, rec.TS)
		status := rec.Status
		if status == "" {
			if rec.Error != "" || rec.RespStatus == 0 || rec.RespStatus >= 400 {
				status = "error"
			} else {
				status = "success"
			}
		}
		item := TraceListItem{
			ID:              rec.ReqID,
			Timestamp:       ts,
			Provider:        rec.Provider,
			ProviderID:      rec.ProviderID,
			Model:           rec.Model,
			OriginalModel:   rec.OriginalModel,
			KeyID:           rec.KeyID,
			KeyName:         rec.KeyName,
			Status:          status,
			RespStatus:      rec.RespStatus,
			LatencyMs:       rec.LatencyMs,
			TTFTMs:          rec.TTFTMs,
			InputTokens:     rec.InputTokens,
			OutputTokens:    rec.OutputTokens,
			ReasoningTokens: rec.ReasoningTokens,
			ContentTokens:   rec.ContentTokens,
			Decision:        rec.Decision,
			Provenance:      rec.Provenance,
			Source:          rec.Source,
			SessionKey:      rec.Session,
			AttemptCount:    1,
			Error:           rec.Error,
		}
		if rec.ReqID != "" {
			attemptCounts[rec.ReqID]++
		}
		if dedup && rec.ReqID != "" {
			latestByReq[rec.ReqID] = diskRow{lineNo: lineNo, item: item}
		} else {
			rawRows = append(rawRows, diskRow{lineNo: lineNo, item: item})
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}

	var rows []diskRow
	if dedup {
		rows = make([]diskRow, 0, len(latestByReq)+len(rawRows))
		for _, r := range latestByReq {
			r.item.AttemptCount = attemptCounts[r.item.ID]
			rows = append(rows, r)
		}
		rows = append(rows, rawRows...)
	} else {
		rows = rawRows
	}
	// Newest-first by file order (descending lineNo).
	sort.Slice(rows, func(i, j int) bool { return rows[i].lineNo > rows[j].lineNo })

	var filtered []TraceListItem
	for _, r := range rows {
		if matchTraceItemFilter(r.item, f) {
			filtered = append(filtered, r.item)
		}
	}
	total := len(filtered)
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return nil, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return filtered[offset:end], total, nil
}

// GetFromDisk 在内存 miss 后兜底：FlushTraces 落盘缓冲，然后完整还原
// traces/req/<id>.jsonl（request 行 + 所有 attempt 行）。未命中返回 ok=false。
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
	attemptIdx := 0

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		rawLines = append(rawLines, string(line))
		var probe struct {
			Type            string              `json:"type"`
			TS              string              `json:"ts"`
			ReqID           string              `json:"reqID"`
			N               int                 `json:"n"`
			ProviderID      string              `json:"providerId"`
			Provider        string              `json:"provider"`
			Model           string              `json:"model"`
			OriginalModel   string              `json:"originalModel"`
			Key             string              `json:"key"`
			KeyID           string              `json:"keyID"`
			KeyName         string              `json:"keyName"`
			Status          string              `json:"status"`
			RespStatus      int                 `json:"respStatus"`
			LatencyMs       int64               `json:"latencyMs"`
			TTFTMs          int64               `json:"ttftMs"`
			InputTokens     int                 `json:"inputTokens"`
			OutputTokens    int                 `json:"outputTokens"`
			ReasoningTokens int                 `json:"reasoningTokens"`
			ContentTokens   int                 `json:"contentTokens"`
			Error           string              `json:"error"`
			Decision        string              `json:"decision"`
			Provenance      string              `json:"provenance"`
			Source          string              `json:"source"`
			Session         string              `json:"session"`
			UpstreamURL     string              `json:"upstreamURL"`
			UpstreamURLBase string              `json:"upstreamURLBase"`
			ReqHeaders      map[string][]string `json:"reqHeaders"`
			RespHeaders     map[string][]string `json:"respHeaders"`
			ReqBody         json.RawMessage     `json:"reqBody"`
			RespBody        json.RawMessage     `json:"respBody"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		if probe.ReqID != "" && probe.ReqID != id {
			continue
		}
		ts, _ := time.Parse(time.RFC3339Nano, probe.TS)
		if !found {
			rec = TraceRecord{ID: id, Timestamp: ts}
			found = true
		}
		if !ts.IsZero() {
			rec.Timestamp = ts
		}
		if probe.ProviderID != "" {
			rec.ProviderID = probe.ProviderID
		}
		if probe.Provider != "" {
			rec.Provider = probe.Provider
		}
		if probe.Model != "" {
			rec.Model = probe.Model
		}
		if probe.OriginalModel != "" {
			rec.OriginalModel = probe.OriginalModel
		}
		keyID := probe.Key
		if keyID == "" {
			keyID = probe.KeyID
		}
		upstreamURL := probe.UpstreamURL
		if upstreamURL == "" {
			upstreamURL = probe.UpstreamURLBase
		}
		if keyID != "" {
			rec.KeyID = keyID
		}
		if probe.KeyName != "" {
			rec.KeyName = probe.KeyName
		}
		if probe.Provenance != "" {
			rec.Provenance = probe.Provenance
		}
		if probe.Source != "" {
			rec.Source = probe.Source
		}
		if probe.Session != "" {
			rec.SessionKey = probe.Session
		}
		if upstreamURL != "" {
			rec.UpstreamURL = upstreamURL
		}
		if len(probe.ReqHeaders) > 0 {
			rec.ReqHeaders = probe.ReqHeaders
		}
		if len(probe.RespHeaders) > 0 {
			rec.RespHeaders = probe.RespHeaders
		}
		if len(probe.ReqBody) > 0 {
			rec.ReqPayload = cloneRawMessage(probe.ReqBody)
		}
		if len(probe.RespBody) > 0 {
			rec.RespPayload = cloneRawMessage(probe.RespBody)
		}

		if probe.Type == "request" {
			continue
		}

		// Attempt line (or management / legacy line).
		attemptIdx++
		n := probe.N
		if n <= 0 {
			n = attemptIdx
		}
		status := probe.Status
		if status == "" {
			if probe.Error != "" || probe.RespStatus == 0 || probe.RespStatus >= 400 {
				status = "error"
			} else {
				status = "success"
			}
		}
		rec.Status = status
		rec.RespStatus = probe.RespStatus
		rec.LatencyMs = probe.LatencyMs
		rec.TTFTMs = probe.TTFTMs
		rec.InputTokens = probe.InputTokens
		rec.OutputTokens = probe.OutputTokens
		rec.ReasoningTokens = probe.ReasoningTokens
		rec.ContentTokens = probe.ContentTokens
		rec.Decision = probe.Decision
		rec.Error = probe.Error

		att := TraceAttempt{
			N:               n,
			Timestamp:       ts,
			ProviderID:      probe.ProviderID,
			Provider:        probe.Provider,
			Model:           probe.Model,
			KeyID:           keyID,
			KeyName:         probe.KeyName,
			UpstreamURL:     upstreamURL,
			Status:          status,
			RespStatus:      probe.RespStatus,
			LatencyMs:       probe.LatencyMs,
			TTFTMs:          probe.TTFTMs,
			InputTokens:     probe.InputTokens,
			OutputTokens:    probe.OutputTokens,
			ReasoningTokens: probe.ReasoningTokens,
			ContentTokens:   probe.ContentTokens,
			Decision:        probe.Decision,
			Error:           probe.Error,
			ReqHeaders:      probe.ReqHeaders,
			RespHeaders:     probe.RespHeaders,
			RespPayload:     cloneRawMessage(probe.RespBody),
		}
		if len(rec.Attempts) >= maxAttemptsPerTrace {
			rec.Attempts = append(rec.Attempts[1:], att)
		} else {
			rec.Attempts = append(rec.Attempts, att)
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
// Harness 强制脱敏红线（绝不受本地 trace.redactSensitive=false 影响）
// ---------------------------------------------------------------------------

func maskWithCreds(s string, creds []string) string {
	if s == "" {
		return s
	}
	for _, cred := range creds {
		s = logredact.MaskString(s, cred)
	}
	return s
}

func maskHeadersWithCreds(h map[string][]string, creds []string) map[string][]string {
	if h == nil {
		return nil
	}
	masked := logredact.MaskHeaderMap(h, "")
	if len(creds) == 0 {
		return masked
	}
	for k, vals := range masked {
		for i, v := range vals {
			masked[k][i] = maskWithCreds(v, creds)
		}
	}
	return masked
}

func maskURLWithCreds(raw string, creds []string) string {
	if raw == "" {
		return ""
	}
	u := logredact.MaskURL(raw, "")
	for _, cred := range creds {
		u = logredact.MaskURL(u, cred)
	}
	return u
}

func redactPayloadForHarness(raw json.RawMessage, creds []string) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	s := maskWithCreds(string(raw), creds)
	// Enforce media redaction as well (e.g. legacy disk traces).
	cleaned := proxy.RedactBodyForTrace([]byte(s), "application/json")
	return json.RawMessage(cleaned)
}

// redactTraceRecord enforces mandatory Harness credential/header/media
// redaction on every field and every attempt of rec (even if disk trace was
// written while local trace.redactSensitive=false).
func redactTraceRecord(rec *TraceRecord, creds []string) {
	if rec == nil {
		return
	}
	rec.Error = maskWithCreds(rec.Error, creds)
	rec.Decision = maskWithCreds(rec.Decision, creds)
	rec.UpstreamURL = maskURLWithCreds(rec.UpstreamURL, creds)
	rec.ReqHeaders = maskHeadersWithCreds(rec.ReqHeaders, creds)
	rec.RespHeaders = maskHeadersWithCreds(rec.RespHeaders, creds)
	rec.ReqPayload = redactPayloadForHarness(rec.ReqPayload, creds)
	rec.RespPayload = redactPayloadForHarness(rec.RespPayload, creds)
	if len(rec.Attempts) > 0 {
		atts := make([]TraceAttempt, len(rec.Attempts))
		for i, a := range rec.Attempts {
			a.Error = maskWithCreds(a.Error, creds)
			a.Decision = maskWithCreds(a.Decision, creds)
			a.UpstreamURL = maskURLWithCreds(a.UpstreamURL, creds)
			a.ReqHeaders = maskHeadersWithCreds(a.ReqHeaders, creds)
			a.RespHeaders = maskHeadersWithCreds(a.RespHeaders, creds)
			a.RespPayload = redactPayloadForHarness(a.RespPayload, creds)
			atts[i] = a
		}
		rec.Attempts = atts
	}
}

func redactTraceListItem(item *TraceListItem, creds []string) {
	if item == nil {
		return
	}
	item.Error = maskWithCreds(item.Error, creds)
	item.Decision = maskWithCreds(item.Decision, creds)
}

func redactRawJSONLLines(lines []string, creds []string) []string {
	if len(lines) == 0 {
		return nil
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, redactSingleJSONLLine(line, creds))
	}
	return out
}

func redactSingleJSONLLine(line string, creds []string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		return maskWithCreds(line, creds)
	}
	structural := map[string]any{}
	for _, f := range []string{"ts", "reqID", "type"} {
		if v, ok := m[f]; ok {
			structural[f] = v
		}
	}
	m = maskAnyWithCreds(m, creds).(map[string]any)
	for f, v := range structural {
		m[f] = v
	}
	for _, hf := range []string{"reqHeaders", "respHeaders"} {
		if hm, ok := m[hf].(map[string]any); ok {
			conv := make(map[string][]string, len(hm))
			for k, rawVals := range hm {
				if arr, ok := rawVals.([]any); ok {
					ss := make([]string, len(arr))
					for i, x := range arr {
						ss[i] = fmt.Sprint(x)
					}
					conv[k] = ss
				} else {
					conv[k] = []string{fmt.Sprint(rawVals)}
				}
			}
			m[hf] = maskHeadersWithCreds(conv, creds)
		}
	}
	for _, uf := range []string{"upstreamURL", "upstreamURLBase", "upstreamUrl"} {
		if raw, ok := m[uf].(string); ok {
			m[uf] = maskURLWithCreds(raw, creds)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return maskWithCreds(line, creds)
	}
	return string(b)
}

func maskAnyWithCreds(v any, creds []string) any {
	switch t := v.(type) {
	case string:
		return maskWithCreds(t, creds)
	case map[string]any:
		for k, sub := range t {
			t[k] = maskAnyWithCreds(sub, creds)
		}
		return t
	case []any:
		for i, sub := range t {
			t[i] = maskAnyWithCreds(sub, creds)
		}
		return t
	default:
		return v
	}
}

func filterLongCredentials(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s != "" && utf8.RuneCountInString(s) >= minCredentialLen {
			out = append(out, s)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 有界 Body 视图与 SSE 折叠摘要
// ---------------------------------------------------------------------------

// TraceGetOptions 控制 trace_get 的细节裁剪与展示形态。
type TraceGetOptions struct {
	Format         string `json:"format,omitempty"`         // "structured" | "raw-jsonl" | "otlp-lite"
	IncludeHeaders bool   `json:"includeHeaders,omitempty"` // 是否包含脱敏后的 reqHeaders/respHeaders
	IncludeBodies  *bool  `json:"includeBodies,omitempty"`  // 默认 true
	BodyView       string `json:"bodyView,omitempty"`       // "preview" (默认) | "raw" | "none"
	MaxBodyBytes   int    `json:"maxBodyBytes,omitempty"`   // 默认 8192，最大 65536
	Attempt        int    `json:"attempt,omitempty"`        // 0=全部摘要；>0=指定第 N 次尝试
}

func (o TraceGetOptions) normalized() (format string, includeBodies bool, bodyView string, maxBytes int) {
	format = o.Format
	if format == "" {
		format = "structured"
	}
	includeBodies = o.IncludeBodies == nil || *o.IncludeBodies
	bodyView = strings.ToLower(strings.TrimSpace(o.BodyView))
	if bodyView == "" {
		bodyView = "preview"
	}
	if !includeBodies {
		bodyView = "none"
	}
	maxBytes = o.MaxBodyBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBodyBytes
	}
	if maxBytes > hardMaxBodyBytes {
		maxBytes = hardMaxBodyBytes
	}
	return format, includeBodies, bodyView, maxBytes
}

func clipTextUTF8(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	if maxBytes <= 0 {
		return "", true
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// unwrapSSEText checks whether raw is an SSE payload (either a JSON string
// containing "data:" lines or a truncation envelope {raw, truncated, totalBytes}).
func unwrapSSEText(raw json.RawMessage) (text string, wasTruncated bool, origTotal int64, isSSE bool) {
	if len(raw) == 0 {
		return "", false, 0, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false, 0, false
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			if looksLikeSSE(s) {
				return s, false, int64(len(s)), true
			}
		}
		return "", false, 0, false
	}
	if trimmed[0] == '{' {
		var env struct {
			Raw        string `json:"raw"`
			Truncated  bool   `json:"truncated"`
			TotalBytes int64  `json:"totalBytes"`
		}
		if json.Unmarshal(trimmed, &env) == nil && env.Truncated && env.Raw != "" {
			if looksLikeSSE(env.Raw) {
				total := env.TotalBytes
				if total <= 0 {
					total = int64(len(env.Raw))
				}
				return env.Raw, true, total, true
			}
		}
	}
	return "", false, 0, false
}

func looksLikeSSE(s string) bool {
	return strings.Contains(s, "data: ") || strings.HasPrefix(strings.TrimSpace(s), "data:") ||
		strings.Contains(s, "\nevent:")
}

// foldSSESummary collapses raw SSE chunks into an agent-friendly structured
// summary bounded to maxBytes.
func foldSSESummary(sseText string, alreadyTruncated bool, totalBytes int64, maxBytes int) map[string]any {
	var assistantBuf strings.Builder
	var reasoningBuf strings.Builder
	var finishReason string
	var usageObj any
	toolCallsMap := make(map[int]map[string]any)
	var toolCallOrder []int
	chunkCount := 0

	for _, line := range strings.Split(sseText, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "data:") {
			continue
		}
		payload := strings.TrimSpace(t[5:])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		chunkCount++
		var obj map[string]any
		if json.Unmarshal([]byte(payload), &obj) != nil {
			continue
		}
		if u, ok := obj["usage"]; ok && u != nil {
			usageObj = u
		}
		if um, ok := obj["usageMetadata"]; ok && um != nil {
			usageObj = um
		}
		// OpenAI Chat Completions stream shape
		if choices, ok := obj["choices"].([]any); ok {
			for _, c := range choices {
				cm, ok := c.(map[string]any)
				if !ok {
					continue
				}
				if fr, ok := cm["finish_reason"].(string); ok && fr != "" {
					finishReason = fr
				}
				if delta, ok := cm["delta"].(map[string]any); ok {
					if content, ok := delta["content"].(string); ok && content != "" {
						assistantBuf.WriteString(content)
					}
					for _, rk := range []string{"reasoning_content", "reasoning", "thinking"} {
						if rv, ok := delta[rk].(string); ok && rv != "" {
							reasoningBuf.WriteString(rv)
							break
						}
					}
					if tcs, ok := delta["tool_calls"].([]any); ok {
						for _, tc := range tcs {
							tm, ok := tc.(map[string]any)
							if !ok {
								continue
							}
							idx := jsonInt(tm["index"])
							entry, exists := toolCallsMap[idx]
							if !exists {
								entry = map[string]any{"index": idx}
								toolCallsMap[idx] = entry
								toolCallOrder = append(toolCallOrder, idx)
							}
							if id, ok := tm["id"].(string); ok && id != "" {
								entry["id"] = id
							}
							if fn, ok := tm["function"].(map[string]any); ok {
								if name, ok := fn["name"].(string); ok && name != "" {
									entry["name"] = name
								}
								if args, ok := fn["arguments"].(string); ok && args != "" {
									prev, _ := entry["arguments"].(string)
									entry["arguments"] = prev + args
								}
							}
						}
					}
				}
			}
		}
		// Anthropic Messages SSE shape
		if typ, ok := obj["type"].(string); ok {
			switch typ {
			case "content_block_delta":
				if delta, ok := obj["delta"].(map[string]any); ok {
					if txt, ok := delta["text"].(string); ok {
						assistantBuf.WriteString(txt)
					}
					if th, ok := delta["thinking"].(string); ok {
						reasoningBuf.WriteString(th)
					}
				}
			case "message_delta":
				if delta, ok := obj["delta"].(map[string]any); ok {
					if sr, ok := delta["stop_reason"].(string); ok && sr != "" {
						finishReason = sr
					}
				}
			case "response.output_text.delta":
				if d, ok := obj["delta"].(string); ok {
					assistantBuf.WriteString(d)
				}
			case "response.completed":
				if respObj, ok := obj["response"].(map[string]any); ok {
					if u, ok := respObj["usage"]; ok && u != nil {
						usageObj = u
					}
					if st, ok := respObj["status"].(string); ok && st != "" {
						finishReason = st
					}
				}
			}
		}
	}

	halfBudget := maxBytes / 2
	if halfBudget < 1024 {
		halfBudget = maxBytes
	}
	assistantText, aTrunc := clipTextUTF8(assistantBuf.String(), halfBudget)
	reasoningText, rTrunc := clipTextUTF8(reasoningBuf.String(), halfBudget)

	summary := map[string]any{
		"kind":       "sse_summary",
		"chunks":     chunkCount,
		"totalBytes": totalBytes,
		"truncated":  alreadyTruncated || aTrunc || rTrunc,
	}
	if assistantText != "" {
		summary["assistantText"] = assistantText
	}
	if reasoningText != "" {
		summary["reasoningText"] = reasoningText
	}
	if finishReason != "" {
		summary["finishReason"] = finishReason
	}
	if usageObj != nil {
		summary["usage"] = usageObj
	}
	if len(toolCallOrder) > 0 {
		sort.Ints(toolCallOrder)
		tcs := make([]map[string]any, 0, len(toolCallOrder))
		for _, idx := range toolCallOrder {
			entry := toolCallsMap[idx]
			if args, ok := entry["arguments"].(string); ok && len(args) > 1024 {
				clipped, _ := clipTextUTF8(args, 1024)
				entry["arguments"] = clipped + "...(truncated)"
			}
			tcs = append(tcs, entry)
		}
		summary["toolCalls"] = tcs
	}
	return summary
}

func formatBodyForHarness(raw json.RawMessage, bodyView string, maxBytes int) any {
	if len(raw) == 0 || bodyView == "none" {
		return nil
	}
	if bodyView == "preview" {
		if sseText, wasTrunc, total, ok := unwrapSSEText(raw); ok {
			return foldSSESummary(sseText, wasTrunc, total, maxBytes)
		}
	}
	if len(raw) <= maxBytes {
		return raw
	}
	preview, _ := clipTextUTF8(string(raw), maxBytes)
	return map[string]any{
		"preview":    preview,
		"truncated":  true,
		"totalBytes": len(raw),
	}
}

// ---------------------------------------------------------------------------
// 导出格式
// ---------------------------------------------------------------------------

// RenderStructured 输出结构化 JSON（兼容既有契约；默认 preview 有界裁剪）。
func RenderStructured(rec TraceRecord) map[string]any {
	return RenderStructuredWithOptions(rec, TraceGetOptions{})
}

// RenderStructuredWithOptions 按 TraceGetOptions 输出结构化 Trace。
func RenderStructuredWithOptions(rec TraceRecord, opts TraceGetOptions) map[string]any {
	_, _, bodyView, maxBytes := opts.normalized()

	out := map[string]any{
		"id": rec.ID, "timestamp": rec.Timestamp, "provider": rec.Provider,
		"providerId": rec.ProviderID, "model": rec.Model, "originalModel": rec.OriginalModel,
		"keyId": rec.KeyID, "keyName": rec.KeyName, "status": rec.Status,
		"respStatus": rec.RespStatus, "latencyMs": rec.LatencyMs, "ttftMs": rec.TTFTMs,
		"inputTokens": rec.InputTokens, "outputTokens": rec.OutputTokens,
		"reasoningTokens": rec.ReasoningTokens, "contentTokens": rec.ContentTokens,
		"totalTokens": structuredTotalTokens(rec),
		"error":       rec.Error, "decision": rec.Decision, "provenance": rec.Provenance,
		"source": rec.Source, "sessionKey": rec.SessionKey, "upstreamUrl": rec.UpstreamURL,
	}
	if opts.IncludeHeaders {
		if len(rec.ReqHeaders) > 0 {
			out["reqHeaders"] = rec.ReqHeaders
		}
		if len(rec.RespHeaders) > 0 {
			out["respHeaders"] = rec.RespHeaders
		}
	}
	if bodyView != "none" {
		if v := formatBodyForHarness(rec.ReqPayload, bodyView, maxBytes); v != nil {
			out["reqPayload"] = v
		}
		if v := formatBodyForHarness(rec.RespPayload, bodyView, maxBytes); v != nil {
			out["respPayload"] = v
		}
	}
	if len(rec.Attempts) > 0 {
		out["attemptCount"] = len(rec.Attempts)
		attemptsOut := make([]map[string]any, 0, len(rec.Attempts))
		for _, a := range rec.Attempts {
			if opts.Attempt > 0 && a.N != opts.Attempt {
				continue
			}
			am := map[string]any{
				"n": a.N, "timestamp": a.Timestamp,
				"providerId": a.ProviderID, "provider": a.Provider,
				"model": a.Model, "keyId": a.KeyID, "keyName": a.KeyName,
				"upstreamUrl": a.UpstreamURL, "status": a.Status,
				"respStatus": a.RespStatus, "latencyMs": a.LatencyMs,
				"ttftMs": a.TTFTMs, "inputTokens": a.InputTokens,
				"outputTokens": a.OutputTokens, "reasoningTokens": a.ReasoningTokens,
				"contentTokens": a.ContentTokens, "decision": a.Decision,
				"error": a.Error,
			}
			if opts.IncludeHeaders {
				if len(a.ReqHeaders) > 0 {
					am["reqHeaders"] = a.ReqHeaders
				}
				if len(a.RespHeaders) > 0 {
					am["respHeaders"] = a.RespHeaders
				}
			}
			// Include per-attempt respPayload when caller drilled into a specific
			// attempt OR when there are multiple attempts (bounded to <=4KiB each).
			if bodyView != "none" && len(a.RespPayload) > 0 && (opts.Attempt > 0 || len(rec.Attempts) > 1) {
				perAttemptCap := maxBytes
				if opts.Attempt == 0 && perAttemptCap > 4096 {
					perAttemptCap = 4096
				}
				if v := formatBodyForHarness(a.RespPayload, bodyView, perAttemptCap); v != nil {
					am["respPayload"] = v
				}
			}
			attemptsOut = append(attemptsOut, am)
		}
		out["attempts"] = attemptsOut
	}
	return out
}

// structuredTotalTokens 优先取 respPayload.usage 的 total_tokens/totalTokens，
// 否则回落 inputTokens + outputTokens。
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

// RenderRawJSONL 输出脱敏后的原始 JSONL 行（磁盘记录经强制脱敏；内存记录重建一行）。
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
// attributes 承载诊断字段；不含任何载荷明文）。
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
					"kind":              3,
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
