package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/usage"
)

// --- helpers for the retention sweep tests ---

func sweepTestHandler(dir string) *Handler {
	h := &Handler{}
	h.SetRequestLogDir(dir)
	return h
}

// sweepWriteIndex writes an index file with one JSONL line per reqID.
func sweepWriteIndex(t *testing.T, tracesDir, name string, reqIDs ...string) string {
	t.Helper()
	var sb strings.Builder
	for _, id := range reqIDs {
		fmt.Fprintf(&sb, `{"type":"index","reqID":%q,"model":"m","status":"success"}`+"\n", id)
	}
	path := filepath.Join(tracesDir, name)
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("write index %s: %v", name, err)
	}
	return path
}

// sweepWriteReq writes a req/<reqID>.jsonl detail file of the given size.
func sweepWriteReq(t *testing.T, tracesDir, reqID string, size int) string {
	t.Helper()
	reqDir := filepath.Join(tracesDir, "req")
	if err := os.MkdirAll(reqDir, 0o755); err != nil {
		t.Fatalf("mkdir req: %v", err)
	}
	path := filepath.Join(reqDir, reqID+".jsonl")
	body := fmt.Sprintf(`{"type":"request","reqID":%q,"pad":%q}`+"\n", reqID, strings.Repeat("x", size))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write req %s: %v", reqID, err)
	}
	return path
}

func sweepSetMTime(t *testing.T, path string, ts time.Time) {
	t.Helper()
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func sweepExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return err == nil
}

// sweepIndexReqIDs returns the set of reqIDs advertised by an index file.
func sweepIndexReqIDs(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read index %s: %v", path, err)
	}
	ids := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		reqID, ok := indexLineReqID([]byte(line))
		if !ok {
			continue
		}
		ids[reqID] = true
	}
	return ids
}

func sweepRemainingReqIDs(t *testing.T, tracesDir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(tracesDir, "req"))
	if err != nil {
		t.Fatalf("read req dir: %v", err)
	}
	ids := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ids[strings.TrimSuffix(e.Name(), ".jsonl")] = true
	}
	return ids
}

// TestSweepTracesOnce_AgeEvictionPurgesIndexLines covers age-based eviction: the
// expired req file disappears AND its index line goes with it, while live rows
// and unparsable lines survive.
func TestSweepTracesOnce_AgeEvictionPurgesIndexLines(t *testing.T) {
	dir := t.TempDir()
	indexPath := sweepWriteIndex(t, dir, "index-20200101.jsonl", "A", "B", "C")

	// A malformed line must be preserved verbatim (never lose data the sweep
	// cannot parse).
	f, err := os.OpenFile(indexPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open index for append: %v", err)
	}
	if _, err := f.WriteString("{not json\n"); err != nil {
		t.Fatalf("append malformed line: %v", err)
	}
	f.Close()

	for _, id := range []string{"A", "B", "C"} {
		sweepWriteReq(t, dir, id, 64)
	}

	old := time.Now().Add(-3 * 24 * time.Hour)
	sweepSetMTime(t, filepath.Join(dir, "req", "B.jsonl"), old)
	// The index itself stays young so only req-file age drives eviction.
	sweepSetMTime(t, indexPath, time.Now())

	h := sweepTestHandler(dir)
	h.SweepTracesOnce(2, 0)

	if sweepExists(t, filepath.Join(dir, "req", "B.jsonl")) {
		t.Error("expired req/B.jsonl should have been deleted")
	}
	for _, id := range []string{"A", "C"} {
		if !sweepExists(t, filepath.Join(dir, "req", id+".jsonl")) {
			t.Errorf("live req/%s.jsonl should have been kept", id)
		}
	}

	ids := sweepIndexReqIDs(t, indexPath)
	if ids["B"] {
		t.Error("index still lists evicted reqID B (ghost row with no detail file)")
	}
	for _, id := range []string{"A", "C"} {
		if !ids[id] {
			t.Errorf("index lost live reqID %s", id)
		}
	}

	data, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if !strings.Contains(string(data), "{not json") {
		t.Error("malformed index line was dropped; sweep must preserve lines it cannot parse")
	}
}

// TestSweepTracesOnce_DiskCapEvictionPurgesIndexLines covers disk-cap eviction:
// whatever the cap evicts, the index never advertises a reqID whose detail file
// is gone, and every surviving detail file keeps its index row.
func TestSweepTracesOnce_DiskCapEvictionPurgesIndexLines(t *testing.T) {
	dir := t.TempDir()
	ids := []string{"r1", "r2", "r3", "r4"}
	indexPath := sweepWriteIndex(t, dir, "index-20990101.jsonl", ids...)
	sweepSetMTime(t, indexPath, time.Now())

	base := time.Now().Add(-time.Hour)
	for i, id := range ids {
		p := sweepWriteReq(t, dir, id, 400*1024)
		// Distinct mtimes, oldest first, so eviction order is deterministic.
		sweepSetMTime(t, p, base.Add(time.Duration(i)*time.Minute))
	}

	h := sweepTestHandler(dir)
	h.SweepTracesOnce(30, 1) // 30 days retention: nothing expires by age

	remaining := sweepRemainingReqIDs(t, dir)
	if len(remaining) == len(ids) {
		t.Fatalf("disk cap did not evict anything (4x400KB > 1MB): %v", remaining)
	}

	// The oldest file must be the first to go.
	if remaining["r1"] {
		t.Error("oldest req file r1 should have been evicted by the disk cap")
	}

	advertised := sweepIndexReqIDs(t, indexPath)
	for _, id := range ids {
		if remaining[id] && !advertised[id] {
			t.Errorf("index lost line for surviving reqID %s", id)
		}
		if !remaining[id] && advertised[id] {
			t.Errorf("index still lists evicted reqID %s (ghost row with no detail file)", id)
		}
	}
	if len(advertised) != len(remaining) {
		t.Errorf("index advertises %d reqIDs but %d detail files remain", len(advertised), len(remaining))
	}
}

// TestSweepTracesOnce_NoEvictionLeavesIndexUntouched pins the "no change, no
// rewrite" rule: a sweep that deletes nothing must not churn index mtimes
// (the disk-cap pass orders candidates by mtime).
func TestSweepTracesOnce_NoEvictionLeavesIndexUntouched(t *testing.T) {
	dir := t.TempDir()
	indexPath := sweepWriteIndex(t, dir, "index-20990101.jsonl", "A", "B")
	stamp := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	sweepSetMTime(t, indexPath, stamp)
	sweepWriteReq(t, dir, "A", 64)
	sweepWriteReq(t, dir, "B", 64)

	h := sweepTestHandler(dir)
	h.SweepTracesOnce(30, 0)

	info, err := os.Stat(indexPath)
	if err != nil {
		t.Fatalf("stat index: %v", err)
	}
	if !info.ModTime().Equal(stamp) {
		t.Errorf("index rewritten despite no eviction: mtime %v, want %v", info.ModTime(), stamp)
	}
	ids := sweepIndexReqIDs(t, indexPath)
	if !ids["A"] || !ids["B"] {
		t.Errorf("index rows lost without eviction: %v", ids)
	}
}

// TestSweepTracesOnce_ReconcilesGhostIndexLines covers the reconcile path: an
// index line whose detail file is already gone (evicted by an earlier sweep or
// removed by hand) is dropped once it is older than the write-order grace,
// while a just-written line and lines with live detail files survive.
func TestSweepTracesOnce_ReconcilesGhostIndexLines(t *testing.T) {
	dir := t.TempDir()
	oldTS := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	freshTS := time.Now().Add(-30 * time.Second).Format(time.RFC3339Nano)

	var sb strings.Builder
	fmt.Fprintf(&sb, `{"type":"index","reqID":"ghost-old","ts":%q}`+"\n", oldTS)
	fmt.Fprintf(&sb, `{"type":"index","reqID":"ghost-fresh","ts":%q}`+"\n", freshTS)
	fmt.Fprintf(&sb, `{"type":"index","reqID":"live","ts":%q}`+"\n", oldTS)
	sb.WriteString("{not json\n")
	indexPath := filepath.Join(dir, "index-20200101.jsonl")
	if err := os.WriteFile(indexPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	// Only "live" has a detail file; ghost-old/ghost-fresh are ghosts.
	sweepWriteReq(t, dir, "live", 64)

	h := sweepTestHandler(dir)
	h.SweepTracesOnce(30, 0) // no age eviction, no disk cap: reconcile only

	ids := sweepIndexReqIDs(t, indexPath)
	if ids["ghost-old"] {
		t.Errorf("old ghost index line survived: %v", ids)
	}
	if !ids["ghost-fresh"] {
		t.Errorf("fresh index line dropped inside the write-order grace: %v", ids)
	}
	if !ids["live"] {
		t.Errorf("live index line dropped although its detail file exists: %v", ids)
	}
	data, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	if !strings.Contains(string(data), "{not json") {
		t.Errorf("unparsable line not preserved: %q", string(data))
	}
}

func TestSweepTracesOnce_DeletesEmptyIndexFile(t *testing.T) {
	dir := t.TempDir()
	indexPath := sweepWriteIndex(t, dir, "index-20261228.jsonl", "only-old")
	sweepWriteReq(t, dir, "only-old", 64)
	sweepSetMTime(t, filepath.Join(dir, "req", "only-old.jsonl"), time.Now().Add(-5*24*time.Hour))
	sweepSetMTime(t, indexPath, time.Now())

	h := sweepTestHandler(dir)
	h.SweepTracesOnce(2, 0)

	if sweepExists(t, indexPath) {
		t.Fatalf("expected empty index file %s to be deleted instead of leaving 0-byte ghost", indexPath)
	}
}

func TestSweepTracesOnce_MissingReqDirStillEnforcesDiskCapAndReconcile(t *testing.T) {
	dir := t.TempDir()
	// 故意不创建 req/ 目录，仅放两个大 index 文件（总计 > 1 MiB）
	bigLine := fmt.Sprintf(`{"type":"index","reqID":"ghost-1","ts":%q,"pad":%q}`+"\n",
		time.Now().Add(-2*time.Hour).Format(time.RFC3339Nano), strings.Repeat("x", 700*1024))
	p1 := filepath.Join(dir, "index-20261227.jsonl")
	p2 := filepath.Join(dir, "index-20261228.jsonl")
	if err := os.WriteFile(p1, []byte(bigLine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte(bigLine), 0o644); err != nil {
		t.Fatal(err)
	}
	sweepSetMTime(t, p1, time.Now().Add(-2*time.Hour))
	sweepSetMTime(t, p2, time.Now().Add(-1*time.Hour))

	h := sweepTestHandler(dir)
	h.SweepTracesOnce(30, 1)

	// p1 被 MaxDiskMB 驱逐，p2 的唯一幽灵行被 reconcile 清零后删除空文件
	if sweepExists(t, p1) || sweepExists(t, p2) {
		t.Fatalf("expected missing req/ dir sweep to enforce disk cap and remove empty index files (p1=%v, p2=%v)",
			sweepExists(t, p1), sweepExists(t, p2))
	}
}

func TestSweepTracesOnce_ConcurrentFlushSafe(t *testing.T) {
	dir := t.TempDir()
	h := &Handler{logger: console.New(100)}
	h.SetRequestLogDir(dir)
	h.SetLogRequestsProvider(func() bool { return true })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			id := fmt.Sprintf("conc-%d", i)
			h.writeRequestLogNoKey(id, "p1", "Prov", "m1", "alias-m1", "error", 10, "err", "no available keys", nil, []byte(`{"hi":1}`), "", "", "")
			if i%5 == 0 {
				h.FlushTraces()
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			h.SweepTracesOnce(30, 0)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	wg.Wait()
	h.FlushTraces()

	// 所有并发写入的 req 文件都应完整落盘且无损坏
	entries, err := os.ReadDir(filepath.Join(dir, "req"))
	if err != nil {
		t.Fatalf("read req dir: %v", err)
	}
	if len(entries) != 40 {
		t.Fatalf("expected 40 req files after concurrent write+sweep, got %d", len(entries))
	}
}

func TestSetTraceRetention_DynamicUpdate(t *testing.T) {
	h := &Handler{}
	if d, m := h.effectiveTraceRetention(5, 200); d != 5 || m != 200 {
		t.Fatalf("fallback retention = (%d,%d), want (5,200)", d, m)
	}
	h.SetTraceRetention(14, 1024)
	if d, m := h.effectiveTraceRetention(5, 200); d != 14 || m != 1024 {
		t.Fatalf("updated retention = (%d,%d), want (14,1024)", d, m)
	}
	// 非法 <=0 retainDays 自动兜底 2 天防误删
	h.SetTraceRetention(0, -10)
	if d, m := h.effectiveTraceRetention(5, 200); d != 2 || m != 0 {
		t.Fatalf("clamped retention = (%d,%d), want (2,0)", d, m)
	}
}

func TestUTF8SafeTruncation_MediaAndCapture(t *testing.T) {
	// 3 字节中文字符重复超过 tracePayloadMaxBytes，验证截断后仍为合法 UTF-8
	bigCN := []byte("x" + strings.Repeat("中文测", (tracePayloadMaxBytes/9)+200))
	outMedia := truncateTracePayload(bigCN)
	if !utf8.Valid(outMedia) {
		t.Fatal("truncateTracePayload produced invalid UTF-8 bytes")
	}

	// captureBody 同样保证多字节中文截断后不产生无效 UTF-8
	bigCapCN := []byte("x" + strings.Repeat("你好世界", (maxCapturedBodyBytes/12)+100))
	rawCap := captureBody(bigCapCN)
	var env struct {
		Raw            string `json:"raw"`
		Truncated      bool   `json:"truncated"`
		KeptBytes      int64  `json:"keptBytes"`
		TruncatedBytes int64  `json:"truncatedBytes"`
		TotalBytes     int64  `json:"totalBytes"`
	}
	if err := json.Unmarshal(rawCap, &env); err != nil {
		t.Fatalf("unmarshal captureBody envelope: %v", err)
	}
	if !env.Truncated || !utf8.ValidString(env.Raw) || strings.ContainsRune(env.Raw, utf8.RuneError) {
		t.Fatalf("captureBody produced corrupted UTF-8 raw payload (truncated=%v)", env.Truncated)
	}
	if env.KeptBytes != int64(len(env.Raw)) || env.KeptBytes+env.TruncatedBytes != env.TotalBytes {
		t.Fatalf("envelope accounting mismatch: kept=%d dropped=%d total=%d", env.KeptBytes, env.TruncatedBytes, env.TotalBytes)
	}
}

func TestRecordNoKeyFailure_PreservesOriginalModelAndReqBody(t *testing.T) {
	dir := t.TempDir()
	rb := usage.New(50)
	h := New(nil, nil, nil, rb, usage.NewQuotaTracker(), console.New(100), 0)
	h.SetRequestLogDir(dir)
	h.SetLogRequestsProvider(func() bool { return true })

	hdr := http.Header{"Content-Type": []string{"application/json"}}
	reqBody := []byte(`{"model":"my-alias","messages":[{"role":"user","content":"hello"}]}`)
	h.recordNoKeyFailure("req-nk-body", "prov-1", "ProvOne", "gpt-4o", "my-alias", "no available keys", hdr, reqBody, "sess-nk")
	h.FlushTraces()

	got, ok := rb.ByID("req-nk-body")
	if !ok {
		t.Fatal("usage ring missing req-nk-body")
	}
	if got.OriginalModel != "my-alias" {
		t.Fatalf("OriginalModel = %q, want my-alias", got.OriginalModel)
	}
	if !strings.Contains(string(got.ReqPayload), "hello") {
		t.Fatalf("ReqPayload missing request body: %s", string(got.ReqPayload))
	}

	raw, err := os.ReadFile(filepath.Join(dir, "req", "req-nk-body.jsonl"))
	if err != nil {
		t.Fatalf("read disk req file: %v", err)
	}
	if !strings.Contains(string(raw), `"originalModel":"my-alias"`) || !strings.Contains(string(raw), `"hello"`) {
		t.Fatalf("disk trace missing originalModel or reqBody: %s", string(raw))
	}
}
