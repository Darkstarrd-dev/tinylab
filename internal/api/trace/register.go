package trace

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/logredact"
)

// cachedDateInfo 按文件元信息缓存单个 index-YYYYMMDD.jsonl 的统计计数，
// 避免每次打开 Log Reader 全量反序列化多日大文件。
type cachedDateInfo struct {
	size            int64
	modTimeUnixNano int64
	count           int
	lineCount       int
}

// Handler wires the trace HTTP handlers to the shared dependencies.
type Handler struct {
	d             *apibase.Deps
	dateCacheMu   sync.Mutex
	dateStatCache map[string]cachedDateInfo
}

// NewHandler creates a trace Handler.
func NewHandler(d *apibase.Deps) *Handler {
	return &Handler{
		d:             d,
		dateStatCache: make(map[string]cachedDateInfo),
	}
}

// Register mounts the trace routes on the given router.
func (h *Handler) Register(r chi.Router) {
	r.Get("/dates", h.getDates)
	r.Get("/index", h.getIndex)
	r.Get("/req/{reqID}", h.getReq)
	r.Post("/clear", h.clearTraces)
}

// Trace read bounds (F-22). Trace files are append-only and unbounded on disk;
// every read path below streams lines instead of loading a file, caps the
// number of lines and total response bytes, and stops early on cancellation.
const (
	defaultIndexLimit     = 200
	maxIndexLimit         = 1000
	maxReqDetailLines     = 1000
	maxTraceResponseBytes = 16 << 20 // 16 MiB of trace payload per response
	maxTraceLineBytes     = 8 << 20  // 8 MiB 单行扫描上限，与 request_log / harness 对齐
	maxQFilterLen         = 256
	maxReqIDLen           = 256
)

var dateFilenameRe = regexp.MustCompile(`^index-(\d{8})\.jsonl$`)
var yyyymmddRe = regexp.MustCompile(`^\d{8}$`)

// sanitizePathParam rejects path traversal attempts in user-supplied
// path parameters used in filepath.Join.
func sanitizePathParam(s string) bool {
	if strings.ContainsAny(s, "/\\") {
		return false
	}
	if strings.Contains(s, "..") {
		return false
	}
	if strings.ContainsRune(s, 0) {
		return false
	}
	return true
}

// normalizeTraceDate validates the date parameter (YYYYMMDD or YYYY-MM-DD)
// and returns the on-disk YYYYMMDD form. Impossible calendar dates such as
// 2026-13-99 are rejected, not just structurally malformed ones.
func normalizeTraceDate(date string) (string, bool) {
	fileDate := strings.ReplaceAll(date, "-", "")
	if !yyyymmddRe.MatchString(fileDate) {
		return "", false
	}
	if !sanitizePathParam(fileDate) {
		return "", false
	}
	if _, err := time.Parse("20060102", fileDate); err != nil {
		return "", false
	}
	return fileDate, true
}

// matchIndexFilters applies the status and q filters to an index line. q is a
// case-insensitive substring match over the same fields the log reader UI
// displays. 当 redact=true 且 qLower 非空时，先对参与匹配的文本字段做脱敏，
// 防止通过 q 搜索命中历史未脱敏日志中的凭据（侧信道防护）。
func matchIndexFilters(record map[string]any, statusFilter, qLower string, creds []string, redact bool) bool {
	if statusFilter != "" && stringField(record, "status") != statusFilter {
		return false
	}
	if qLower != "" {
		fieldVal := func(k string) string {
			v := stringField(record, k)
			if v == "" || !redact {
				return v
			}
			for _, cred := range creds {
				v = logredact.MaskString(v, cred)
			}
			return logredact.MaskString(v, "")
		}
		if !containsFold(fieldVal("model"), qLower) &&
			!containsFold(fieldVal("provider"), qLower) &&
			!containsFold(fieldVal("provenance"), qLower) &&
			!containsFold(fieldVal("error"), qLower) &&
			!containsFold(stringField(record, "reqID"), qLower) &&
			!containsFold(fieldVal("session"), qLower) {
			return false
		}
	}
	return true
}

func stringField(record map[string]any, key string) string {
	value, _ := record[key].(string)
	return value
}

func (h *Handler) redactSensitive() bool {
	if h.d == nil || h.d.RedactSensitive == nil {
		return true
	}
	return h.d.RedactSensitive.Load()
}

func (h *Handler) normalizeTraceRecord(record map[string]any, credentials []string, redact bool) map[string]any {
	if !redact {
		return record
	}
	// Structural fields carry meaning by their exact bytes: the frontend parses
	// ts into a Date, uses reqID for detail lookups, and switches on type.
	// Stash them and restore after masking so a credential that happens to be a
	// digit or a short token cannot rewrite them.
	structural := make(map[string]any, len(traceStructuralFields))
	for _, field := range traceStructuralFields {
		if value, ok := record[field]; ok {
			structural[field] = value
		}
	}
	if masked, ok := maskTraceValue(record, credentials).(map[string]any); ok {
		record = masked
	}
	for field, value := range structural {
		record[field] = value
	}
	for _, field := range []string{"reqHeaders", "respHeaders"} {
		if headers, ok := record[field].(map[string]any); ok {
			record[field] = normalizeHeaderRecord(headers)
		}
	}
	for _, field := range []string{"upstreamURL", "upstreamURLBase"} {
		if raw, ok := record[field].(string); ok {
			record[field] = logredact.MaskURL(raw, "")
		}
	}
	return record
}

// traceStructuralFields are the record keys that must pass through credential
// masking verbatim.
var traceStructuralFields = []string{"ts", "reqID", "type"}

// minTraceCredentialLen is the shortest provider key value used for trace
// masking. Single-character or short placeholder keys ("1", "sk-", ...) match
// inside unrelated text and would corrupt structural fields such as timestamps
// and request ids, so they are skipped.
const minTraceCredentialLen = 8

func (h *Handler) traceCredentials() []string {
	if h.d == nil || h.d.Reg == nil {
		return nil
	}
	cfg := h.d.Reg.Config()
	var credentials []string
	for _, provider := range cfg.Providers {
		for _, key := range provider.Keys {
			if key.Key == "" || utf8.RuneCountInString(key.Key) < minTraceCredentialLen {
				continue
			}
			credentials = append(credentials, key.Key)
		}
	}
	return credentials
}

func maskTraceValue(value any, credentials []string) any {
	switch typed := value.(type) {
	case string:
		for _, credential := range credentials {
			typed = logredact.MaskString(typed, credential)
		}
		return typed
	case map[string]any:
		for key, nested := range typed {
			typed[key] = maskTraceValue(nested, credentials)
		}
	case []any:
		for i, nested := range typed {
			typed[i] = maskTraceValue(nested, credentials)
		}
	}
	return value
}

func normalizeHeaderRecord(headers map[string]any) map[string][]string {
	result := make(map[string][]string, len(headers))
	for name, rawValues := range headers {
		values, ok := rawValues.([]any)
		if !ok {
			result[name] = []string{fmt.Sprint(rawValues)}
			continue
		}
		stringsValues := make([]string, len(values))
		for i, raw := range values {
			stringsValues[i] = fmt.Sprint(raw)
		}
		masked := logredact.MaskHeaderMap(map[string][]string{name: stringsValues}, "")
		result[name] = masked[name]
	}
	return result
}

func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), substr)
}

// newTraceScanner returns a scanner with the trace line-size cap. Lines longer
// than the cap terminate the scan with a controlled error (ErrTooLong) instead
// of allocating unbounded memory.
func newTraceScanner(f *os.File) *bufio.Scanner {
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxTraceLineBytes)
	return scanner
}

func (h *Handler) getDates(w http.ResponseWriter, r *http.Request) {
	if h.d.ProxyHandler != nil {
		h.d.ProxyHandler.FlushTraces()
	}
	tracesDir := h.d.ProxyHandler.TracesDir()
	w.Header().Set("Content-Type", "application/json")

	if tracesDir == "" {
		json.NewEncoder(w).Encode(map[string]any{
			"dates": []any{},
			"dir":   "",
		})
		return
	}

	entries, err := os.ReadDir(tracesDir)
	if err != nil {
		// A freshly configured (not-yet-created) traces directory is not an
		// error: it is created on the first trace write. Return an empty date
		// list with the configured dir so the log reader shows an empty state
		// instead of a 500. Any other read failure is a real error.
		if os.IsNotExist(err) {
			json.NewEncoder(w).Encode(map[string]any{
				"dates": []any{},
				"dir":   tracesDir,
			})
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to read traces directory")
		return
	}

	type dateInfo struct {
		Date      string `json:"date"`
		Count     int    `json:"count"`
		LineCount int    `json:"lineCount"`
		SizeBytes int64  `json:"sizeBytes"`
	}

	dates := make([]dateInfo, 0)
	seenPaths := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		m := dateFilenameRe.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		dateStr := m[1] // YYYYMMDD
		formatted := dateStr[:4] + "-" + dateStr[4:6] + "-" + dateStr[6:]

		info, err := entry.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(tracesDir, name)
		seenPaths[fullPath] = struct{}{}
		size := info.Size()
		modNano := info.ModTime().UnixNano()

		// 命中文件元信息缓存（大小与修改时间均未变）时直接复用统计结果。
		h.dateCacheMu.Lock()
		cached, hit := h.dateStatCache[fullPath]
		h.dateCacheMu.Unlock()
		if hit && cached.size == size && cached.modTimeUnixNano == modNano {
			dates = append(dates, dateInfo{
				Date:      formatted,
				Count:     cached.count,
				LineCount: cached.lineCount,
				SizeBytes: size,
			})
			continue
		}

		// Count unique reqIDs (plus raw line count) by streaming the file.
		lineCount := 0
		uniqueReqs := make(map[string]struct{})
		anonCount := 0
		f, err := os.Open(fullPath)
		if err != nil {
			continue
		}
		scanner := newTraceScanner(f)
		for scanner.Scan() {
			if r.Context().Err() != nil {
				f.Close()
				return
			}
			line := scanner.Text()
			if line == "" {
				continue
			}
			lineCount++
			var meta struct {
				ReqID string `json:"reqID"`
			}
			if err := json.Unmarshal([]byte(line), &meta); err == nil && meta.ReqID != "" {
				uniqueReqs[meta.ReqID] = struct{}{}
			} else {
				anonCount++
			}
		}
		scanErr := scanner.Err()
		f.Close()
		if scanErr != nil {
			if h.d != nil && h.d.Logger != nil {
				h.d.Logger.Warn("trace dates: scanner error reading %s: %v", fullPath, scanErr)
			}
		}

		count := len(uniqueReqs) + anonCount
		if scanErr == nil {
			h.dateCacheMu.Lock()
			if h.dateStatCache == nil {
				h.dateStatCache = make(map[string]cachedDateInfo)
			}
			h.dateStatCache[fullPath] = cachedDateInfo{
				size:            size,
				modTimeUnixNano: modNano,
				count:           count,
				lineCount:       lineCount,
			}
			h.dateCacheMu.Unlock()
		}

		dates = append(dates, dateInfo{
			Date:      formatted,
			Count:     count,
			LineCount: lineCount,
			SizeBytes: size,
		})
	}

	// 顺带回收已被删除/轮转的旧文件缓存键，防止长时间运行后缓存膨胀。
	h.dateCacheMu.Lock()
	for p := range h.dateStatCache {
		if _, ok := seenPaths[p]; !ok {
			delete(h.dateStatCache, p)
		}
	}
	h.dateCacheMu.Unlock()

	// Sort by date DESC.
	sort.Slice(dates, func(i, j int) bool {
		return dates[i].Date > dates[j].Date
	})

	json.NewEncoder(w).Encode(map[string]any{
		"dates": dates,
		"dir":   tracesDir,
	})
}

func (h *Handler) getIndex(w http.ResponseWriter, r *http.Request) {
	if h.d.ProxyHandler != nil {
		h.d.ProxyHandler.FlushTraces()
	}
	tracesDir := h.d.ProxyHandler.TracesDir()
	w.Header().Set("Content-Type", "application/json")

	if tracesDir == "" {
		apibase.WriteAPIError(w, http.StatusNotFound, "tracing not configured")
		return
	}

	date := r.URL.Query().Get("date")
	if date == "" {
		apibase.WriteAPIError(w, http.StatusBadRequest, "missing date parameter")
		return
	}
	// Accept both YYYYMMDD (8 digits) and YYYY-MM-DD (dashed, as emitted by
	// getDates). Normalize to YYYYMMDD for the on-disk filename lookup (files
	// are written as index-20060127.jsonl by the proxy's now.Format("20060102")).
	fileDate, ok := normalizeTraceDate(date)
	if !ok {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid date format, expected YYYYMMDD or YYYY-MM-DD")
		return
	}

	limit := defaultIndexLimit
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxIndexLimit {
		limit = maxIndexLimit
	}

	offset := 0
	if o := r.URL.Query().Get("offset"); o != "" {
		if n, err := strconv.Atoi(o); err == nil && n > 0 {
			offset = n
		}
	}

	dedup := true
	if d := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("dedup"))); d == "false" || d == "0" {
		dedup = false
	}

	statusFilter := r.URL.Query().Get("status")
	qFilter := r.URL.Query().Get("q")
	if len(qFilter) > maxQFilterLen {
		apibase.WriteAPIError(w, http.StatusBadRequest, "q filter too long")
		return
	}
	qLower := strings.ToLower(qFilter)

	indexPath := filepath.Join(tracesDir, "index-"+fileDate+".jsonl")
	f, err := os.Open(indexPath)
	if err != nil {
		if os.IsNotExist(err) {
			apibase.WriteAPIError(w, http.StatusNotFound, "no index file for date")
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to open index file")
		return
	}
	defer f.Close()

	redact := h.redactSensitive()
	var creds []string
	if redact {
		creds = h.traceCredentials()
	}

	if dedup {
		matchingLineNos, err := h.collectDedupIndexLineNos(r.Context(), f, statusFilter, qLower, creds, redact)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to read index file")
			return
		}
		total := len(matchingLineNos)
		if offset >= total {
			writeIndexEnvelope(w, nil, total, false)
			return
		}
		loIdx := total - offset - limit
		if loIdx < 0 {
			loIdx = 0
		}
		hiIdx := total - offset
		wantedSlice := matchingLineNos[loIdx:hiIdx]
		page, truncated, err := h.collectIndexByLineNos(r.Context(), f, wantedSlice, creds, redact)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to read index file")
			return
		}
		for i, j := 0, len(page)-1; i < j; i, j = i+1, j-1 {
			page[i], page[j] = page[j], page[i]
		}
		writeIndexEnvelope(w, page, total, truncated)
		return
	}

	// Pass 1 (dedup=false): count filtered lines by streaming the file.
	total, err := h.countIndexMatches(r.Context(), f, statusFilter, qLower, creds, redact)
	if err != nil {
		// On cancellation the client is gone: drop the handle (deferred) and
		// return without writing anything.
		if r.Context().Err() != nil {
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to read index file")
		return
	}

	// offset >= total yields an empty page (matches the pre-streaming
	// behavior where the reversed slice was sliced past its end).
	if offset >= total {
		writeIndexEnvelope(w, nil, total, false)
		return
	}

	// Pass 2: rewind and stream again, keeping only the filtered lines whose
	// 1-based match position m falls in (total-offset-limit, total-offset].
	lo := total - offset - limit + 1
	hi := total - offset
	if lo < 1 {
		lo = 1
	}
	page, truncated, err := h.collectIndexPage(r.Context(), f, statusFilter, qLower, lo, hi, creds, redact)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to read index file")
		return
	}

	// Lines were collected oldest-first within the window; reverse to
	// newest-first for the response.
	for i, j := 0, len(page)-1; i < j; i, j = i+1, j-1 {
		page[i], page[j] = page[j], page[i]
	}

	writeIndexEnvelope(w, page, total, truncated)
}

// collectDedupIndexLineNos streams the index file once, retaining only the
// latest (last-written) line per reqID, and returns the sorted 1-based line
// numbers whose final record matches statusFilter and qLower.
func (h *Handler) collectDedupIndexLineNos(ctx context.Context, f *os.File, statusFilter, qLower string, creds []string, redact bool) ([]int, error) {
	type lineRec struct {
		lineNo  int
		matched bool
	}
	latestByReq := make(map[string]lineRec)
	var anonMatched []int
	lineNo := 0
	scanner := newTraceScanner(f)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lineNo++
		line := scanner.Text()
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			h.d.Logger.Warn("trace index: skipping malformed line: %v", err)
			continue
		}
		matched := matchIndexFilters(record, statusFilter, qLower, creds, redact)
		reqID := stringField(record, "reqID")
		if reqID == "" {
			if matched {
				anonMatched = append(anonMatched, lineNo)
			}
			continue
		}
		latestByReq[reqID] = lineRec{lineNo: lineNo, matched: matched}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	matchedLines := make([]int, 0, len(latestByReq)+len(anonMatched))
	for _, rec := range latestByReq {
		if rec.matched {
			matchedLines = append(matchedLines, rec.lineNo)
		}
	}
	matchedLines = append(matchedLines, anonMatched...)
	sort.Ints(matchedLines)
	return matchedLines, nil
}

// collectIndexByLineNos rewinds f and reads only the 1-based line numbers in
// wanted (which must be sorted ascending), returning normalized JSON records.
func (h *Handler) collectIndexByLineNos(ctx context.Context, f *os.File, wanted []int, creds []string, redact bool) ([][]byte, bool, error) {
	if len(wanted) == 0 {
		return nil, false, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, err
	}
	wantSet := make(map[int]struct{}, len(wanted))
	maxLine := 0
	for _, n := range wanted {
		wantSet[n] = struct{}{}
		if n > maxLine {
			maxLine = n
		}
	}
	var page [][]byte
	var totalBytes int
	truncated := false
	lineNo := 0
	scanner := newTraceScanner(f)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		lineNo++
		if lineNo > maxLine {
			break
		}
		if _, ok := wantSet[lineNo]; !ok {
			continue
		}
		line := scanner.Text()
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			continue
		}
		b, err := json.Marshal(h.normalizeTraceRecord(record, creds, redact))
		if err != nil {
			continue
		}
		if totalBytes+len(b) > maxTraceResponseBytes {
			truncated = true
			break
		}
		page = append(page, b)
		totalBytes += len(b)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	return page, truncated, nil
}

// countIndexMatches streams the index file once, returning the number of
// lines matching the status/q filters. It checks request cancellation between
// lines.
func (h *Handler) countIndexMatches(ctx context.Context, f *os.File, statusFilter, qLower string, creds []string, redact bool) (int, error) {
	total := 0
	scanner := newTraceScanner(f)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		line := scanner.Text()
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			h.d.Logger.Warn("trace index: skipping malformed line: %v", err)
			continue
		}
		if matchIndexFilters(record, statusFilter, qLower, creds, redact) {
			total++
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	return total, nil
}

// collectIndexPage streams the index file a second time and returns the
// complete trace records whose 1-based match position falls in [lo, hi], stopping
// early once the window is passed or a response cap is hit. The returned
// pages are in file order (oldest first).
func (h *Handler) collectIndexPage(ctx context.Context, f *os.File, statusFilter, qLower string, lo, hi int, creds []string, redact bool) ([][]byte, bool, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, err
	}
	var page [][]byte
	var totalBytes int
	truncated := false
	m := 0
	scanner := newTraceScanner(f)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		line := scanner.Text()
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			h.d.Logger.Warn("trace index: skipping malformed line: %v", err)
			continue
		}
		if !matchIndexFilters(record, statusFilter, qLower, creds, redact) {
			continue
		}
		m++
		if m > hi {
			break // past the requested window; nothing newer is needed
		}
		if m < lo {
			continue
		}
		b, err := json.Marshal(h.normalizeTraceRecord(record, creds, redact))
		if err != nil {
			h.d.Logger.Warn("trace index: skipping unmarshalable line: %v", err)
			continue
		}
		if totalBytes+len(b) > maxTraceResponseBytes {
			truncated = true
			break
		}
		page = append(page, b)
		totalBytes += len(b)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	return page, truncated, nil
}

// writeIndexEnvelope streams the response envelope incrementally instead of
// buffering the full page a second time. The page itself is already bounded by
// the caps enforced during collection.
func writeIndexEnvelope(w http.ResponseWriter, page [][]byte, total int, truncated bool) {
	io.WriteString(w, `{"lines":[`)
	for i, b := range page {
		if i > 0 {
			io.WriteString(w, ",")
		}
		_, _ = w.Write(b)
	}
	io.WriteString(w, "]")
	fmt.Fprintf(w, `,"total":%d`, total)
	if truncated {
		io.WriteString(w, `,"truncated":true`)
	}
	io.WriteString(w, "}")
}

func (h *Handler) getReq(w http.ResponseWriter, r *http.Request) {
	if h.d.ProxyHandler != nil {
		h.d.ProxyHandler.FlushTraces()
	}
	tracesDir := h.d.ProxyHandler.TracesDir()
	w.Header().Set("Content-Type", "application/json")

	if tracesDir == "" {
		apibase.WriteAPIError(w, http.StatusNotFound, "tracing not configured")
		return
	}

	reqID := chi.URLParam(r, "reqID")
	if !sanitizePathParam(reqID) || len(reqID) > maxReqIDLen {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid reqID parameter")
		return
	}

	reqPath := filepath.Join(tracesDir, "req", reqID+".jsonl")
	f, err := os.Open(reqPath)
	if err != nil {
		if os.IsNotExist(err) {
			apibase.WriteAPIError(w, http.StatusNotFound, fmt.Sprintf("no trace file for reqID %s", reqID))
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to open request trace file")
		return
	}
	defer f.Close()

	redact := h.redactSensitive()
	var creds []string
	if redact {
		creds = h.traceCredentials()
	}

	// Stream the file once, keeping at most maxReqDetailLines lines and
	// maxTraceResponseBytes of DTO payload. Chronological order is preserved
	// (request line first, then attempts).
	page, truncated, err := h.collectDetailPage(r.Context(), reqID, f, creds, redact)
	if err != nil {
		// On cancellation the client is gone: drop the handle (deferred) and
		// return without writing anything.
		if r.Context().Err() != nil {
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to read request trace file")
		return
	}

	writeReqEnvelope(w, reqID, page, truncated)
}

// collectDetailPage streams a per-request trace file, returning complete
// records in file order. Collection stops early on request cancellation, on the line
// cap, or on the response byte budget (setting truncated).
func (h *Handler) collectDetailPage(ctx context.Context, reqID string, f *os.File, creds []string, redact bool) ([][]byte, bool, error) {
	var page [][]byte
	var totalBytes int
	truncated := false
	scanner := newTraceScanner(f)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		line := scanner.Text()
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			h.d.Logger.Warn("trace req %s: skipping malformed line: %v", reqID, err)
			continue
		}
		b, err := json.Marshal(h.normalizeTraceRecord(record, creds, redact))
		if err != nil {
			h.d.Logger.Warn("trace req %s: skipping unmarshalable line: %v", reqID, err)
			continue
		}
		if len(page) >= maxReqDetailLines || totalBytes+len(b) > maxTraceResponseBytes {
			truncated = true
			break
		}
		page = append(page, b)
		totalBytes += len(b)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	return page, truncated, nil
}

// writeReqEnvelope streams the per-request response envelope incrementally.
func writeReqEnvelope(w http.ResponseWriter, reqID string, page [][]byte, truncated bool) {
	reqIDJSON, _ := json.Marshal(reqID)
	io.WriteString(w, `{"reqID":`)
	_, _ = w.Write(reqIDJSON)
	io.WriteString(w, `,"lines":[`)
	for i, b := range page {
		if i > 0 {
			io.WriteString(w, ",")
		}
		_, _ = w.Write(b)
	}
	io.WriteString(w, "]")
	if truncated {
		io.WriteString(w, `,"truncated":true`)
	}
	io.WriteString(w, "}")
}

// ClearTracesResult 描述磁盘 Trace 清理统计（绝不含宿主机目录路径）。
type ClearTracesResult struct {
	ClearedFiles int   `json:"clearedFiles"`
	ClearedBytes int64 `json:"clearedBytes"`
}

// ClearTraces 清空全部磁盘 Trace 文件（index-*.jsonl 与 req/*）并刷新内存缓冲，
// 保留目录结构供后续写入。返回清理统计与磁盘目录是否已配置标志（绝不返回宿主机路径）。
func (h *Handler) ClearTraces() (ClearTracesResult, bool) {
	if h.d == nil || h.d.ProxyHandler == nil {
		return ClearTracesResult{}, false
	}
	var res ClearTracesResult
	configured := false
	// 在 WithExclusiveTraceIO 内持 writer ioMu 并先排空缓冲，避免与后台定时写盘竞态。
	h.d.ProxyHandler.WithExclusiveTraceIO(func() {
		h.d.ProxyHandler.ClearAttemptCounters()
		h.dateCacheMu.Lock()
		clear(h.dateStatCache)
		h.dateCacheMu.Unlock()

		tracesDir := h.d.ProxyHandler.TracesDir()
		if tracesDir == "" {
			return
		}
		configured = true
		// Remove top-level index-*.jsonl files.
		if entries, err := os.ReadDir(tracesDir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				if !strings.HasPrefix(name, "index-") || !strings.HasSuffix(name, ".jsonl") {
					continue
				}
				var size int64
				if info, err := e.Info(); err == nil {
					size = info.Size()
				}
				p := filepath.Join(tracesDir, name)
				if err := os.Remove(p); err == nil {
					res.ClearedFiles++
					res.ClearedBytes += size
				} else if !os.IsNotExist(err) && h.d.Logger != nil {
					h.d.Logger.Warn("trace clear: failed to remove index %s: %v", p, err)
				}
			}
		}
		// Remove every file under req/.
		reqDir := filepath.Join(tracesDir, "req")
		if reqEntries, err := os.ReadDir(reqDir); err == nil {
			for _, e := range reqEntries {
				if e.IsDir() {
					continue
				}
				var size int64
				if info, err := e.Info(); err == nil {
					size = info.Size()
				}
				p := filepath.Join(reqDir, e.Name())
				if err := os.Remove(p); err == nil {
					res.ClearedFiles++
					res.ClearedBytes += size
				} else if !os.IsNotExist(err) && h.d.Logger != nil {
					h.d.Logger.Warn("trace clear: failed to remove req %s: %v", p, err)
				}
			}
		}
	})
	return res, configured
}

// clearTraces wipes all trace data (index-*.jsonl files and every file under
// req/) from the traces directory. It keeps the directory structure so
// in-flight and future writes continue to work. Tracing must be stopped or
// allowed to race-best-effort with new writes. Returns the count of removed
// files and their total size in bytes.
func (h *Handler) clearTraces(w http.ResponseWriter, r *http.Request) {
	res, configured := h.ClearTraces()
	w.Header().Set("Content-Type", "application/json")
	if !configured {
		apibase.WriteAPIError(w, http.StatusNotFound, "tracing not configured")
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"clearedFiles": res.ClearedFiles,
		"clearedBytes": res.ClearedBytes,
	})
}
