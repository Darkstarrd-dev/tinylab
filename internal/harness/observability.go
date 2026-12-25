// observability.go — Harness 可观测性只读工具（monitor_snapshot、trace_dates、
// trace_diagnose、trace_session 以及升级后的 trace_list / trace_get）。
//
// 安全红线：
//  1. 绝不暴露或允许修改本地调试开关 trace.redactSensitive，也不暴露宿主机 logDir 路径。
//  2. 所有返回给智能体的 Trace/Monitor/Diagnose/Session 输出，在返回前一律经过
//     强制凭据/Cookie/CSRF/URL/媒体脱敏，即使本地 trace.redactSensitive=false。
package harness

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tinylab/tinylab/internal/usage"
)

// MonitorProxySurface 是 ProxySurface 的可选扩展接口，供可观测性工具读取在途
// 请求、实时速度与磁盘 Trace 开关状态。*proxy.Handler 结构化满足本接口；
// 测试中的最小 ProxySurface 替身无需实现即可编译。
type MonitorProxySurface interface {
	InflightEntries() []usage.Entry
	LiveKeySpeeds() map[string]float64
	LogRequestsEnabled() bool
}

func (s *Service) monitorProxy() MonitorProxySurface {
	if s.deps.Proxy == nil {
		return nil
	}
	mp, _ := s.deps.Proxy.(MonitorProxySurface)
	return mp
}

func (s *Service) allProviderCredentials() []string {
	if s.deps.Reg == nil {
		return nil
	}
	cfg := s.deps.Reg.Config()
	var raw []string
	for _, p := range cfg.Providers {
		for _, k := range p.Keys {
			if k.Key != "" {
				raw = append(raw, k.Key)
			}
		}
	}
	return filterLongCredentials(raw)
}

func (s *Service) traceDiskEnabled() bool {
	if mp := s.monitorProxy(); mp != nil {
		return mp.LogRequestsEnabled()
	}
	if s.deps.Reg != nil {
		return s.deps.Reg.Config().Trace.Enabled
	}
	return false
}

// ---------------------------------------------------------------------------
// 1. monitor_snapshot
// ---------------------------------------------------------------------------

// MonitorSnapshotRequest 是 monitor_snapshot 的参数。
type MonitorSnapshotRequest struct {
	IncludePlayground bool `json:"includePlayground,omitempty"`
	RecentErrorLimit  int  `json:"recentErrorLimit,omitempty"`
}

// MonitorInflightItem 是一条在途请求观测项（不含任何敏感凭据）。
type MonitorInflightItem struct {
	ID              string    `json:"id"`
	Timestamp       time.Time `json:"timestamp"`
	ElapsedMs       int64     `json:"elapsedMs"`
	StuckSuspected  bool      `json:"stuckSuspected"`
	Provider        string    `json:"provider,omitempty"`
	ProviderID      string    `json:"providerId,omitempty"`
	Model           string    `json:"model,omitempty"`
	OriginalModel   string    `json:"originalModel,omitempty"`
	KeyID           string    `json:"keyId,omitempty"`
	KeyName         string    `json:"keyName,omitempty"`
	Source          string    `json:"source,omitempty"`
	Provenance      string    `json:"provenance,omitempty"`
	SessionKey      string    `json:"sessionKey,omitempty"`
	TTFTMs          int64     `json:"ttftMs,omitempty"`
	InputTokens     int       `json:"inputTokens,omitempty"`
	OutputTokens    int       `json:"outputTokens,omitempty"`
	ReasoningTokens int       `json:"reasoningTokens,omitempty"`
	ContentTokens   int       `json:"contentTokens,omitempty"`
}

// MonitorSnapshot 返回 Monitor 全局实时运行态快照（只读、无明文 Key、无 redactSensitive/logDir）。
func (s *Service) MonitorSnapshot(req MonitorSnapshotRequest) (map[string]any, *APIError) {
	errLimit := req.RecentErrorLimit
	if errLimit <= 0 {
		errLimit = 10
	}
	if errLimit > 50 {
		errLimit = 50
	}

	creds := s.allProviderCredentials()
	byName, byPrefix := s.providerLookups()

	// 1. Usage summary from memory ring.
	var totalReq, okCount, errCount int
	var totalLatency int64
	var totalIn, totalOut int
	if s.deps.Usage != nil {
		entries := s.deps.Usage.All()
		for _, e := range entries {
			totalReq++
			if e.Status == "error" {
				errCount++
			} else {
				okCount++
			}
			totalLatency += e.LatencyMs
			totalIn += e.InputTokens
			totalOut += e.OutputTokens
		}
	}
	avgLatency := int64(0)
	if totalReq > 0 {
		avgLatency = totalLatency / int64(totalReq)
	}

	// 2. In-flight requests.
	inflight := make([]MonitorInflightItem, 0)
	now := time.Now()
	if mp := s.monitorProxy(); mp != nil {
		for _, e := range mp.InflightEntries() {
			elapsed := now.Sub(e.Timestamp).Milliseconds()
			if elapsed < 0 {
				elapsed = 0
			}
			pid := e.ProviderID
			if pid == "" {
				pid = resolveProviderID(e.Provider, byName, byPrefix)
			}
			inflight = append(inflight, MonitorInflightItem{
				ID:              e.ID,
				Timestamp:       e.Timestamp,
				ElapsedMs:       elapsed,
				StuckSuspected:  elapsed >= 5*60*1000,
				Provider:        e.Provider,
				ProviderID:      pid,
				Model:           e.Model,
				OriginalModel:   e.OriginalModel,
				KeyID:           e.KeyID,
				KeyName:         e.KeyName,
				Source:          e.Source,
				Provenance:      e.Provenance,
				SessionKey:      e.SessionKey,
				TTFTMs:          e.TTFTMs,
				InputTokens:     e.InputTokens,
				OutputTokens:    e.OutputTokens,
				ReasoningTokens: e.ReasoningTokens,
				ContentTokens:   e.ContentTokens,
			})
		}
		sort.SliceStable(inflight, func(i, j int) bool {
			return inflight[i].ElapsedMs > inflight[j].ElapsedMs
		})
	}

	// 3. Quotas & live key health summary.
	var quotas []map[string]any
	if s.deps.QuotaTracker != nil {
		for _, q := range s.deps.QuotaTracker.All() {
			quotas = append(quotas, map[string]any{
				"provider":      q.Provider,
				"model":         q.Model,
				"totalUsed":     q.TotalUsed,
				"totalCapacity": q.TotalCapacity,
				"hasQuota":      q.HasQuota,
				"successCount":  q.SuccessCount,
				"errorCount":    q.ErrorCount,
				"keyCount":      len(q.Keys),
			})
		}
	}
	if quotas == nil {
		quotas = []map[string]any{}
	}

	var lockedKeys []map[string]any
	if s.deps.Reg != nil {
		cfg := s.deps.Reg.Config()
		for _, p := range cfg.Providers {
			for _, k := range p.Keys {
				ks := s.deps.Reg.GetKeyState(p.ID, k.ID)
				if ks == nil {
					continue
				}
				ks.Lock()
				for m, until := range ks.ModelLocks {
					if until.After(now) {
						lockedKeys = append(lockedKeys, map[string]any{
							"providerId": p.ID,
							"provider":   p.Name,
							"keyId":      k.ID,
							"keyName":    k.Name,
							"model":      m,
							"status":     ks.ModelStatus[m],
							"unlocksAt":  until.Format(time.RFC3339),
							"lastError":  maskWithCreds(ks.ModelErrors[m], creds),
						})
					}
				}
				ks.Unlock()
			}
		}
	}
	if lockedKeys == nil {
		lockedKeys = []map[string]any{}
	}

	// 4. Recent errors from TraceCache (strictly redacted).
	recentErrs := s.traces.List(TraceListFilter{OnlyErrors: true, Limit: errLimit})
	for i := range recentErrs {
		s.enrichTraceListItem(&recentErrs[i], byName, byPrefix)
		redactTraceListItem(&recentErrs[i], creds)
	}
	if recentErrs == nil {
		recentErrs = []TraceListItem{}
	}

	// 5. Trace config (ONLY enabled/retainDays/maxDiskMB; NEVER redactSensitive or logDir).
	var retainDays, maxDiskMB int
	if s.deps.Reg != nil {
		tc := s.deps.Reg.Config().Trace
		retainDays = tc.RetainDays
		maxDiskMB = tc.MaxDiskMB
	}
	traceConfig := map[string]any{
		"enabled":    s.traceDiskEnabled(),
		"retainDays": retainDays,
		"maxDiskMB":  maxDiskMB,
	}

	res := map[string]any{
		"timestamp": now,
		"summary": map[string]any{
			"totalRequests":     totalReq,
			"successCount":      okCount,
			"errorCount":        errCount,
			"inflightCount":     len(inflight),
			"avgLatencyMs":      avgLatency,
			"totalInputTokens":  totalIn,
			"totalOutputTokens": totalOut,
		},
		"traceConfig":  traceConfig,
		"inflight":     inflight,
		"quotas":       quotas,
		"lockedKeys":   lockedKeys,
		"recentErrors": recentErrs,
	}
	if req.IncludePlayground && s.deps.PgUsage != nil {
		pgAll := s.deps.PgUsage.All()
		pgOk, pgErr := 0, 0
		for _, e := range pgAll {
			if e.Status == "error" {
				pgErr++
			} else {
				pgOk++
			}
		}
		res["playground"] = map[string]any{
			"totalRequests": len(pgAll),
			"successCount":  pgOk,
			"errorCount":    pgErr,
		}
	}
	return res, nil
}

// ---------------------------------------------------------------------------
// 2. trace_dates
// ---------------------------------------------------------------------------

// TraceDates 返回磁盘 Trace 日期清单（不含 redactSensitive 或宿主机目录路径）。
func (s *Service) TraceDates() (map[string]any, *APIError) {
	var retainDays, maxDiskMB int
	if s.deps.Reg != nil {
		tc := s.deps.Reg.Config().Trace
		retainDays = tc.RetainDays
		maxDiskMB = tc.MaxDiskMB
	}
	dates := s.traces.DiskDates()
	if dates == nil {
		dates = []TraceDateItem{}
	}
	return map[string]any{
		"traceDiskEnabled": s.traceDiskEnabled(),
		"retainDays":       retainDays,
		"maxDiskMB":        maxDiskMB,
		"dates":            dates,
	}, nil
}

// ---------------------------------------------------------------------------
// 3. 升级后的 trace_list 与 trace_get
// ---------------------------------------------------------------------------

// TraceListResult 是 trace_list 的响应。
type TraceListResult struct {
	Traces []TraceListItem `json:"traces"`
	Total  int             `json:"total"`
	Source string          `json:"source"` // "memory" | "disk" | "all"
}

// TraceList 实现工具 trace_list（支持 memory | disk | all、多维筛选、在途合并、强制脱敏）。
func (s *Service) TraceList(f TraceListFilter) (*TraceListResult, *APIError) {
	src := strings.ToLower(strings.TrimSpace(f.Source))
	if src == "" {
		if f.Date != "" {
			src = "disk"
		} else {
			src = "memory"
		}
	}
	switch src {
	case "memory", "disk", "all":
	default:
		return nil, NewAPIError(ErrCodeValidation, "invalid source "+src+" (legal: memory, disk, all)")
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if f.Offset > 5000 {
		f.Offset = 5000
	}

	creds := s.allProviderCredentials()
	byName, byPrefix := s.providerLookups()

	collectInflight := func() []TraceListItem {
		if !f.IncludeInflight {
			return nil
		}
		mp := s.monitorProxy()
		if mp == nil {
			return nil
		}
		now := time.Now()
		var out []TraceListItem
		for _, e := range mp.InflightEntries() {
			elapsed := now.Sub(e.Timestamp).Milliseconds()
			if elapsed < 0 {
				elapsed = 0
			}
			item := TraceListItem{
				ID:              e.ID,
				Timestamp:       e.Timestamp,
				Provider:        e.Provider,
				ProviderID:      e.ProviderID,
				Model:           e.Model,
				OriginalModel:   e.OriginalModel,
				KeyID:           e.KeyID,
				KeyName:         e.KeyName,
				Status:          "processing",
				TTFTMs:          e.TTFTMs,
				InputTokens:     e.InputTokens,
				OutputTokens:    e.OutputTokens,
				ReasoningTokens: e.ReasoningTokens,
				ContentTokens:   e.ContentTokens,
				Provenance:      e.Provenance,
				Source:          e.Source,
				SessionKey:      e.SessionKey,
				Inflight:        true,
				ElapsedMs:       elapsed,
			}
			if matchTraceItemFilter(item, f) {
				out = append(out, item)
			}
		}
		return out
	}

	var combined []TraceListItem
	total := 0

	switch src {
	case "memory":
		allMem := s.traces.SnapshotAll()
		var matched []TraceListItem
		if inf := collectInflight(); len(inf) > 0 {
			matched = append(matched, inf...)
		}
		seen := make(map[string]bool, len(matched))
		for _, it := range matched {
			seen[it.ID] = true
		}
		for i := range allMem {
			item := traceRecordToItem(&allMem[i])
			if seen[item.ID] {
				continue
			}
			if matchTraceItemFilter(item, f) {
				matched = append(matched, item)
			}
		}
		SortTraceItems(matched)
		total = len(matched)
		if f.Offset < total {
			end := f.Offset + f.Limit
			if end > total {
				end = total
			}
			combined = matched[f.Offset:end]
		}
	case "disk":
		date := f.Date
		if date == "" {
			dates := s.traces.DiskDates()
			if len(dates) == 0 {
				return &TraceListResult{Traces: []TraceListItem{}, Total: 0, Source: "disk"}, nil
			}
			date = dates[0].Date
		}
		items, diskTotal, err := s.traces.ListFromDisk(date, f)
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, err.Error())
		}
		combined = items
		total = diskTotal
	case "all":
		seen := make(map[string]bool)
		var merged []TraceListItem
		for _, it := range collectInflight() {
			if !seen[it.ID] {
				seen[it.ID] = true
				merged = append(merged, it)
			}
		}
		for _, rec := range s.traces.SnapshotAll() {
			r := rec
			item := traceRecordToItem(&r)
			if seen[item.ID] || !matchTraceItemFilter(item, f) {
				continue
			}
			seen[item.ID] = true
			merged = append(merged, item)
		}
		date := f.Date
		if date == "" {
			if dates := s.traces.DiskDates(); len(dates) > 0 {
				date = dates[0].Date
			}
		}
		if date != "" {
			diskFilter := f
			diskFilter.Offset = 0
			diskFilter.Limit = 200
			diskItems, _, err := s.traces.ListFromDisk(date, diskFilter)
			if err != nil {
				return nil, NewAPIError(ErrCodeValidation, err.Error())
			}
			for _, it := range diskItems {
				if seen[it.ID] {
					continue
				}
				seen[it.ID] = true
				merged = append(merged, it)
			}
		}
		SortTraceItems(merged)
		total = len(merged)
		if f.Offset < total {
			end := f.Offset + f.Limit
			if end > total {
				end = total
			}
			combined = merged[f.Offset:end]
		}
	}

	if combined == nil {
		combined = []TraceListItem{}
	}
	for i := range combined {
		s.enrichTraceListItem(&combined[i], byName, byPrefix)
		redactTraceListItem(&combined[i], creds)
	}
	return &TraceListResult{Traces: combined, Total: total, Source: src}, nil
}

// TraceGetResult 是 trace_get 的响应。
type TraceGetResult struct {
	Format string `json:"format"`
	Source string `json:"source"` // "memory" | "disk"
	Data   any    `json:"data"`
	Raw    string `json:"raw,omitempty"` // raw-jsonl 格式的原文（经强制脱敏）
}

// TraceGet 是 TraceGetWithOptions 的兼容包装器。
func (s *Service) TraceGet(id, format string) (*TraceGetResult, *APIError) {
	return s.TraceGetWithOptions(id, TraceGetOptions{Format: format})
}

// TraceGetWithOptions 实现升级版 trace_get：内存 0ms 优先 + 磁盘完整兜底 +
// 强制脱敏（不受本地 trace.redactSensitive=false 影响）+ 有界 body preview/SSE 折叠。
func (s *Service) TraceGetWithOptions(id string, opts TraceGetOptions) (*TraceGetResult, *APIError) {
	format, _, bodyView, _ := opts.normalized()
	switch format {
	case "structured", "raw-jsonl", "otlp-lite":
	default:
		return nil, NewAPIError(ErrCodeValidation, "unknown format "+format+" (legal: structured, raw-jsonl, otlp-lite)")
	}
	switch bodyView {
	case "preview", "raw", "none":
	default:
		return nil, NewAPIError(ErrCodeValidation, "unknown bodyView "+bodyView+" (legal: preview, raw, none)")
	}
	if !validTraceID(id) {
		return nil, NewAPIError(ErrCodeValidation, "invalid trace id")
	}

	rec, ok := s.traces.Get(id)
	source := "memory"
	var diskLines []string
	if !ok {
		var found bool
		rec, diskLines, found = s.traces.GetFromDisk(id)
		if !found {
			return nil, NewAPIError(ErrCodeNotFound, "trace "+id+" not found (memory cache and trace files)")
		}
		source = "disk"
	} else if format == "raw-jsonl" {
		// If caller asked for raw-jsonl and disk file exists, return redacted disk lines.
		if _, lines, found := s.traces.GetFromDisk(id); found && len(lines) > 0 {
			diskLines = lines
		}
	}

	byName, byPrefix := s.providerLookups()
	s.enrichTraceRecord(&rec, byName, byPrefix)

	// Mandatory Harness redaction (regardless of local trace.redactSensitive).
	creds := s.allProviderCredentials()
	redactTraceRecord(&rec, creds)
	if len(diskLines) > 0 {
		diskLines = redactRawJSONLLines(diskLines, creds)
	}

	out := &TraceGetResult{Format: format, Source: source}
	switch format {
	case "structured":
		out.Data = RenderStructuredWithOptions(rec, opts)
	case "raw-jsonl":
		out.Raw = RenderRawJSONL(rec, diskLines)
	case "otlp-lite":
		out.Data = RenderOTLPLite(rec)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 4. trace_diagnose
// ---------------------------------------------------------------------------

// TraceDiagnoseRequest 是 trace_diagnose 的参数。
type TraceDiagnoseRequest struct {
	WindowMinutes int    `json:"windowMinutes,omitempty"`
	Date          string `json:"date,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Model         string `json:"model,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// TraceDiagnose 面向智能体自动排障：按时间窗口/日期聚合错误簇、延迟分位、受影响 Key 与建议动作。
func (s *Service) TraceDiagnose(req TraceDiagnoseRequest) (map[string]any, *APIError) {
	windowMin := req.WindowMinutes
	if windowMin <= 0 {
		windowMin = 60
	}
	if windowMin > 1440 {
		windowMin = 1440
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}

	creds := s.allProviderCredentials()
	byName, byPrefix := s.providerLookups()
	cutoff := time.Now().Add(-time.Duration(windowMin) * time.Minute)

	var items []TraceListItem
	if req.Date != "" {
		diskItems, _, err := s.traces.ListFromDisk(req.Date, TraceListFilter{
			Provider: req.Provider,
			Model:    req.Model,
			Limit:    limit,
		})
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, err.Error())
		}
		items = diskItems
	} else {
		seen := make(map[string]bool)
		for _, rec := range s.traces.SnapshotAll() {
			r := rec
			if !r.Timestamp.IsZero() && r.Timestamp.Before(cutoff) {
				continue
			}
			it := traceRecordToItem(&r)
			if !matchTraceItemFilter(it, TraceListFilter{Provider: req.Provider, Model: req.Model}) {
				continue
			}
			if !seen[it.ID] {
				seen[it.ID] = true
				items = append(items, it)
				if len(items) >= limit {
					break
				}
			}
		}
	}

	for i := range items {
		s.enrichTraceListItem(&items[i], byName, byPrefix)
		redactTraceListItem(&items[i], creds)
	}

	type clusterAcc struct {
		Provider    string
		ProviderID  string
		Model       string
		RespStatus  int
		Category    string
		Count       int
		SampleIDs   []string
		SampleError string
		Keys        map[string]bool
	}
	clusters := make(map[string]*clusterAcc)
	var latencies, ttfts []int64
	okCount, errCount := 0, 0
	affectedKeySet := make(map[string]struct{ ProviderID, KeyID, KeyName string })

	for _, it := range items {
		if it.LatencyMs > 0 {
			latencies = append(latencies, it.LatencyMs)
		}
		if it.TTFTMs > 0 {
			ttfts = append(ttfts, it.TTFTMs)
		}
		if it.Status == "error" {
			errCount++
			cat := classifyDiagnosticCategory(it.RespStatus, it.Error, it.Decision)
			ck := fmt.Sprintf("%s|%s|%d|%s", it.Provider, it.Model, it.RespStatus, cat)
			acc, ok := clusters[ck]
			if !ok {
				acc = &clusterAcc{
					Provider:    it.Provider,
					ProviderID:  it.ProviderID,
					Model:       it.Model,
					RespStatus:  it.RespStatus,
					Category:    cat,
					SampleError: clipDiagnosticStr(it.Error, 240),
					Keys:        make(map[string]bool),
				}
				clusters[ck] = acc
			}
			acc.Count++
			if len(acc.SampleIDs) < 5 {
				acc.SampleIDs = append(acc.SampleIDs, it.ID)
			}
			if it.KeyID != "" {
				acc.Keys[it.KeyID] = true
				affectedKeySet[it.ProviderID+"|"+it.KeyID] = struct{ ProviderID, KeyID, KeyName string }{
					ProviderID: it.ProviderID, KeyID: it.KeyID, KeyName: it.KeyName,
				}
			}
		} else {
			okCount++
		}
	}

	clusterList := make([]map[string]any, 0, len(clusters))
	suggestedSet := make(map[string]bool)
	var suggested []string
	addSuggestion := func(msg string) {
		if !suggestedSet[msg] {
			suggestedSet[msg] = true
			suggested = append(suggested, msg)
		}
	}

	for _, acc := range clusters {
		keyList := make([]string, 0, len(acc.Keys))
		for k := range acc.Keys {
			keyList = append(keyList, k)
		}
		sort.Strings(keyList)
		clusterList = append(clusterList, map[string]any{
			"provider":       acc.Provider,
			"providerId":     acc.ProviderID,
			"model":          acc.Model,
			"respStatus":     acc.RespStatus,
			"category":       acc.Category,
			"count":          acc.Count,
			"sampleTraceIds": acc.SampleIDs,
			"sampleError":    acc.SampleError,
			"affectedKeyIds": keyList,
		})
		switch acc.Category {
		case "auth_error":
			addSuggestion(fmt.Sprintf("检查 %s 的 Key 凭据有效性（可用 model_probe mode=key-test 精准验证）", acc.Provider))
		case "rate_limit_or_quota":
			addSuggestion(fmt.Sprintf("检查 %s/%s 的限速与日配额状态（可查看 monitor_snapshot.lockedKeys 或补充备用 Key/FreeHub 每日领取）", acc.Provider, acc.Model))
		case "upstream_unreachable":
			addSuggestion(fmt.Sprintf("检查 %s 的上游网络连通性、代理设置或本地引擎状态（engine_status）", acc.Provider))
		case "timeout":
			addSuggestion(fmt.Sprintf("检查 %s/%s 的超时或流空闲中断，必要时用 trace_get 查看完整 attempts 时间线", acc.Provider, acc.Model))
		case "no_available_key":
			addSuggestion(fmt.Sprintf("检查 %s/%s 的可用 Key 池与冷却锁状态（provider_get / availability_overview）", acc.Provider, acc.Model))
		default:
			addSuggestion(fmt.Sprintf("使用 trace_get(id=%q, includeHeaders=true) 进一步检查 %s/%s 的失败详情", firstOrEmpty(acc.SampleIDs), acc.Provider, acc.Model))
		}
	}
	sort.Slice(clusterList, func(i, j int) bool {
		return clusterList[i]["count"].(int) > clusterList[j]["count"].(int)
	})

	// Affected keys with live lock/cooldown state.
	now := time.Now()
	affectedKeys := make([]map[string]any, 0, len(affectedKeySet))
	for _, ak := range affectedKeySet {
		entry := map[string]any{
			"providerId": ak.ProviderID,
			"keyId":      ak.KeyID,
			"keyName":    ak.KeyName,
		}
		if s.deps.Reg != nil && ak.ProviderID != "" && ak.KeyID != "" {
			if ks := s.deps.Reg.GetKeyState(ak.ProviderID, ak.KeyID); ks != nil {
				ks.Lock()
				entry["backoffLevel"] = ks.BackoffLevel
				entry["inFlight"] = ks.InFlight
				var locks []LockInfo
				for m, until := range ks.ModelLocks {
					if until.After(now) {
						locks = append(locks, LockInfo{
							Model:     m,
							Status:    ks.ModelStatus[m],
							UnlocksAt: until.Format(time.RFC3339),
							LastError: maskWithCreds(ks.ModelErrors[m], creds),
						})
					}
				}
				ks.Unlock()
				if len(locks) > 0 {
					entry["lockedModels"] = locks
				}
			}
		}
		affectedKeys = append(affectedKeys, entry)
	}

	// Top 5 slowest requests.
	sortedByLatency := make([]TraceListItem, len(items))
	copy(sortedByLatency, items)
	sort.Slice(sortedByLatency, func(i, j int) bool {
		return sortedByLatency[i].LatencyMs > sortedByLatency[j].LatencyMs
	})
	slowCount := 5
	if len(sortedByLatency) < slowCount {
		slowCount = len(sortedByLatency)
	}
	slowest := make([]map[string]any, 0, slowCount)
	for _, it := range sortedByLatency[:slowCount] {
		if it.LatencyMs <= 0 {
			continue
		}
		slowest = append(slowest, map[string]any{
			"id":         it.ID,
			"provider":   it.Provider,
			"model":      it.Model,
			"status":     it.Status,
			"latencyMs":  it.LatencyMs,
			"ttftMs":     it.TTFTMs,
			"respStatus": it.RespStatus,
		})
	}

	if suggested == nil {
		suggested = []string{}
	}

	errorRate := 0.0
	if len(items) > 0 {
		errorRate = float64(errCount) / float64(len(items))
	}

	return map[string]any{
		"windowMinutes": windowMin,
		"date":          req.Date,
		"totalScanned":  len(items),
		"successCount":  okCount,
		"errorCount":    errCount,
		"errorRate":     errorRate,
		"latencyMs": map[string]any{
			"p50": percentileInt64(latencies, 50),
			"p95": percentileInt64(latencies, 95),
		},
		"ttftMs": map[string]any{
			"p50": percentileInt64(ttfts, 50),
			"p95": percentileInt64(ttfts, 95),
		},
		"errorClusters":    clusterList,
		"affectedKeys":     affectedKeys,
		"slowestRequests":  slowest,
		"suggestedActions": suggested,
	}, nil
}

// ---------------------------------------------------------------------------
// 5. trace_session
// ---------------------------------------------------------------------------

// TraceSessionRequest 是 trace_session 的参数。
type TraceSessionRequest struct {
	SessionKey string `json:"sessionKey"`
	Date       string `json:"date,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// TraceSession 按 sessionKey 还原同一会话的请求时间线、Token 增长与 Provider/Model/Key 切换。
func (s *Service) TraceSession(req TraceSessionRequest) (map[string]any, *APIError) {
	sk := strings.TrimSpace(req.SessionKey)
	if sk == "" {
		return nil, NewAPIError(ErrCodeValidation, "sessionKey is required")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}

	creds := s.allProviderCredentials()
	byName, byPrefix := s.providerLookups()

	seen := make(map[string]bool)
	var items []TraceListItem
	for _, rec := range s.traces.SnapshotAll() {
		r := rec
		if r.SessionKey != sk {
			continue
		}
		it := traceRecordToItem(&r)
		if !seen[it.ID] {
			seen[it.ID] = true
			items = append(items, it)
		}
	}
	date := req.Date
	if date == "" && len(items) == 0 {
		if dates := s.traces.DiskDates(); len(dates) > 0 {
			date = dates[0].Date
		}
	}
	if date != "" {
		diskItems, _, err := s.traces.ListFromDisk(date, TraceListFilter{
			SessionKey: sk,
			Limit:      limit,
		})
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, err.Error())
		}
		for _, it := range diskItems {
			if !seen[it.ID] {
				seen[it.ID] = true
				items = append(items, it)
			}
		}
	}

	// Chronological order (oldest -> newest) for session timeline.
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Timestamp.Before(items[j].Timestamp)
	})
	if len(items) > limit {
		items = items[len(items)-limit:]
	}

	var totalIn, totalOut, errCount int
	var totalLatency int64
	var switches []map[string]any
	prevProv, prevModel, prevKey := "", "", ""

	for i := range items {
		s.enrichTraceListItem(&items[i], byName, byPrefix)
		redactTraceListItem(&items[i], creds)
		it := items[i]
		totalIn += it.InputTokens
		totalOut += it.OutputTokens
		totalLatency += it.LatencyMs
		if it.Status == "error" {
			errCount++
		}
		if i > 0 && (it.Provider != prevProv || it.Model != prevModel || it.KeyID != prevKey) {
			switches = append(switches, map[string]any{
				"atTraceId":    it.ID,
				"timestamp":    it.Timestamp,
				"fromProvider": prevProv,
				"toProvider":   it.Provider,
				"fromModel":    prevModel,
				"toModel":      it.Model,
				"fromKeyId":    prevKey,
				"toKeyId":      it.KeyID,
			})
		}
		prevProv, prevModel, prevKey = it.Provider, it.Model, it.KeyID
	}
	if items == nil {
		items = []TraceListItem{}
	}
	if switches == nil {
		switches = []map[string]any{}
	}

	return map[string]any{
		"sessionKey":        sk,
		"requestCount":      len(items),
		"errorCount":        errCount,
		"totalInputTokens":  totalIn,
		"totalOutputTokens": totalOut,
		"totalLatencyMs":    totalLatency,
		"switches":          switches,
		"timeline":          items,
	}, nil
}

// ---------------------------------------------------------------------------
// 诊断辅助
// ---------------------------------------------------------------------------

func classifyDiagnosticCategory(respStatus int, errMsg, decision string) string {
	low := strings.ToLower(errMsg + " " + decision)
	switch {
	case respStatus == 401 || respStatus == 403 || strings.Contains(low, "unauthorized") || strings.Contains(low, "invalid api key"):
		return "auth_error"
	case respStatus == 429 || strings.Contains(low, "rate limit") || strings.Contains(low, "quota"):
		return "rate_limit_or_quota"
	case strings.Contains(low, "no available keys"):
		return "no_available_key"
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded") || respStatus == 504:
		return "timeout"
	case strings.Contains(low, "connection refused") || strings.Contains(low, "no such host") || strings.Contains(low, "unreachable") || strings.Contains(low, "eof"):
		return "upstream_unreachable"
	case respStatus >= 500:
		return "upstream_5xx"
	case respStatus >= 400:
		return "upstream_4xx"
	default:
		return "other_error"
	}
}

func percentileInt64(vals []int64, pct int) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]int64, len(vals))
	copy(cp, vals)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := (pct * (len(cp) - 1)) / 100
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func clipDiagnosticStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func firstOrEmpty(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	return ss[0]
}
