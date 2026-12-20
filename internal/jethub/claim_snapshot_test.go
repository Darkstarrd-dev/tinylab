package jethub

// claim 快照数据面单测（harness claim/credit 轮 §7.1）：accounts.json 原子写
// 往返、nil 初始化、同账号覆盖写、未知字段新旧构建兼容、备份导入丢失为预期
// 行为、RecordClaimOutcomeSnapshot 的成功/降级/非 claimed 三分支。

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
)

func TestClaimSnapshotRoundTripOverwriteAndOrder(t *testing.T) {
	env := newTestManager(t)
	m := env.m
	id1, ref1 := NewAccountID("minimax")
	id2, ref2 := NewAccountID("minimax")
	id3, ref3 := NewAccountID("trae")
	for _, a := range []Account{
		{ID: id1, Provider: "minimax", Enabled: true, CredentialRef: ref1},
		{ID: id2, Provider: "minimax", Enabled: true, CredentialRef: ref2},
		{ID: id3, Provider: "trae", Enabled: true, CredentialRef: ref3},
	} {
		if err := m.AddAccount(a); err != nil {
			t.Fatal(err)
		}
	}
	covers := true
	// 同账号覆盖写：只留最近一次。
	if err := m.RecordClaimSnapshot(id1, ClaimSnapshot{Provider: "minimax", At: 1000, BalanceAfter: 371.05, Unit: "credit", Delta: 5, CoversToday: &covers}); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordClaimSnapshot(id1, ClaimSnapshot{Provider: "minimax", At: 2000, BalanceAfter: 400, Delta: 29}); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordClaimSnapshot(id2, ClaimSnapshot{Provider: "minimax", At: 1500, BalanceAfter: 100}); err != nil {
		t.Fatal(err)
	}
	// 其他渠道的快照不混入。
	if err := m.RecordClaimSnapshot(id3, ClaimSnapshot{Provider: "trae", At: 3000, BalanceAfter: 7}); err != nil {
		t.Fatal(err)
	}

	got := m.LastClaimSnapshots("minimax")
	if len(got) != 2 {
		t.Fatalf("minimax snapshots = %d, want 2", len(got))
	}
	// At 降序（跨账号取最近 = 第一条）。
	if got[0].AccountID != id1 || got[0].Snapshot.At != 2000 || got[0].Snapshot.BalanceAfter != 400 {
		t.Fatalf("latest snapshot wrong: %+v", got[0])
	}
	if got[1].AccountID != id2 || got[1].Snapshot.At != 1500 {
		t.Fatalf("second snapshot wrong: %+v", got[1])
	}
	if got[0].Snapshot.CoversToday != nil {
		t.Fatal("overwrite must drop the old CoversToday pointer")
	}
	traeGot := m.LastClaimSnapshots("trae")
	if len(traeGot) != 1 || traeGot[0].Snapshot.BalanceAfter != 7 {
		t.Fatalf("trae snapshots wrong: %+v", traeGot)
	}
	if len(m.LastClaimSnapshots("nonexistent")) != 0 {
		t.Fatal("unknown provider must return empty")
	}

	// 原子写往返：重新加载后快照完整保留。
	m2, err := NewManager(env.dir, env.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	got2 := m2.LastClaimSnapshots("minimax")
	if len(got2) != 2 || got2[0].Snapshot.At != 2000 || got2[0].Snapshot.BalanceAfter != 400 {
		t.Fatalf("reload lost snapshots: %+v", got2)
	}
}

func TestClaimSnapshotFileCompat(t *testing.T) {
	// 旧构建文件（无 claimSnapshots 字段）→ 加载正常，map 惰性初始化。
	dir := t.TempDir()
	key, err := config.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(`{"accounts":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	mOld, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	idOld, refOld := NewAccountID("minimax")
	if err := mOld.AddAccount(Account{ID: idOld, Provider: "minimax", Enabled: true, CredentialRef: refOld}); err != nil {
		t.Fatal(err)
	}
	if err := mOld.RecordClaimSnapshot(idOld, ClaimSnapshot{Provider: "minimax", At: 9, BalanceAfter: 1}); err != nil {
		t.Fatal(err)
	}

	// 新构建文件（含 claimSnapshots + 未知未来字段）→ 旧字段照读、未知字段忽略。
	dir2 := t.TempDir()
	key2, err := config.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"accounts":[],"claimSnapshots":{"a1":{"provider":"minimax","at":5,"balanceAfter":1.5,"delta":1.5}},"futureField":{"x":1}}`
	if err := os.WriteFile(filepath.Join(dir2, "accounts.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	mNew, err := NewManager(dir2, key2, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := mNew.LastClaimSnapshots("minimax")
	if len(got) != 1 || got[0].AccountID != "a1" || got[0].Snapshot.BalanceAfter != 1.5 || got[0].Snapshot.At != 5 {
		t.Fatalf("compat load wrong: %+v", got)
	}
}

func TestClaimSnapshotsNotInBackup(t *testing.T) {
	// 设计 §3.3 选型 2：顶层快照字段**不进 BackupPayload**——导入丢快照是
	// 已接受代价（运行时状态），原版备份往返不被触碰。
	env := newTestManager(t)
	m := env.m
	id, ref := NewAccountID("minimax")
	if err := m.AddAccount(Account{ID: id, Provider: "minimax", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordClaimSnapshot(id, ClaimSnapshot{Provider: "minimax", At: 42, BalanceAfter: 3}); err != nil {
		t.Fatal(err)
	}
	payload, _ := m.ExportBackup()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "claimSnapshot") {
		t.Fatal("backup payload must not carry claim snapshots")
	}

	dir2 := t.TempDir()
	key2, err := config.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	m2, err := NewManager(dir2, key2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m2.ImportBackup(payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := m2.FindAccount(id); !ok {
		t.Fatal("control: account must import")
	}
	if got := m2.LastClaimSnapshots("minimax"); len(got) != 0 {
		t.Fatalf("snapshots must NOT survive backup import, got %+v", got)
	}
}

func TestRecordClaimOutcomeSnapshotNonClaimedNoop(t *testing.T) {
	// 仅 kind=claimed 才记录：already-claimed / nil 都不落快照、不查余额。
	m := newSeedMinimaxManager(t)
	id := firstMinimaxAccount(t, m)
	called := false
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Write([]byte(`{}`))
	})
	restoreMinimaxAPIHost(t, srv.URL)
	m.RecordClaimOutcomeSnapshot(context.Background(), id, &ClaimOutcome{Kind: "already-claimed"})
	m.RecordClaimOutcomeSnapshot(context.Background(), id, &ClaimOutcome{Kind: "inactive"})
	m.RecordClaimOutcomeSnapshot(context.Background(), id, nil)
	if called {
		t.Fatal("non-claimed outcomes must not query balance")
	}
	if got := m.LastClaimSnapshots("minimax"); len(got) != 0 {
		t.Fatalf("no snapshot expected, got %+v", got)
	}
}

func TestRecordClaimOutcomeSnapshotBalanceFailNoSnapshot(t *testing.T) {
	// 降级语义：领后余额查询失败 → 不记快照（claim 结果本身不受反噬，
	// 由调用方以 snapshotRecorded=false 表达）。无凭据账号的余额查询在
	// 本地即失败（不发网络请求）。
	env := newTestManager(t)
	m := env.m
	id, ref := NewAccountID("minimax")
	if err := m.AddAccount(Account{ID: id, Provider: "minimax", Enabled: true, CredentialRef: ref}); err != nil {
		t.Fatal(err)
	}
	called := false
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.Write([]byte(`{}`))
	})
	restoreMinimaxAPIHost(t, srv.URL)
	m.RecordClaimOutcomeSnapshot(context.Background(), id, &ClaimOutcome{Kind: "claimed", Credit: 5})
	if called {
		t.Fatal("credential-missing account must fail locally before any HTTP call")
	}
	if got := m.LastClaimSnapshots("minimax"); len(got) != 0 {
		t.Fatalf("failed balance query must not record a snapshot, got %+v", got)
	}
}

func TestRecordClaimOutcomeSnapshotSuccess(t *testing.T) {
	// 成功路径：claim 成功 → 主动查一次该账号余额（活查询，领后值）→ 落快照。
	m := newSeedMinimaxManager(t)
	id := firstMinimaxAccount(t, m)
	srv := newMockServer(t, func(w http.ResponseWriter, r *http.Request) {
		// credit/details 是 FLAT 信封（total_count + details 顶层）。
		w.Write([]byte(`{"base_resp":{"status_code":0},"total_count":1,"details":[{"remaining_amount":"371.05","package_name":"daily"}]}`))
	})
	restoreMinimaxAPIHost(t, srv.URL)
	covers := true
	m.RecordClaimOutcomeSnapshot(context.Background(), id, &ClaimOutcome{
		Kind: "claimed", Credit: 5, Unit: "credit", CoversToday: &covers,
	})
	got := m.LastClaimSnapshots("minimax")
	if len(got) != 1 {
		t.Fatalf("snapshots = %d, want 1", len(got))
	}
	s := got[0].Snapshot
	if got[0].AccountID != id {
		t.Fatalf("snapshot key = %q, want %q", got[0].AccountID, id)
	}
	if s.Provider != "minimax" {
		t.Fatalf("provider = %q", s.Provider)
	}
	if s.BalanceAfter != 371.05 {
		t.Fatalf("balanceAfter = %v, want 371.05", s.BalanceAfter)
	}
	if s.Delta != 5 || s.Unit != "credit" {
		t.Fatalf("delta/unit = %v/%q", s.Delta, s.Unit)
	}
	if s.At <= 0 {
		t.Fatalf("at = %d, want > 0", s.At)
	}
	if s.CoversToday == nil || !*s.CoversToday {
		t.Fatal("coversToday must pass through")
	}
}

func TestClaimSnapshotOldFormatDefaults(t *testing.T) {
	// P2-2 兼容：旧格式快照字节（无 unit / coversToday 键——minimax 空值快照
	// 在 omitempty 下的序列化形状，也是「字段未引入」旧版本的形状）读取不得
	// 报错。缺省语义：unit=""（= 积分/credit）、coversToday=nil（= 属今日）。
	// 20102 上已落盘的真实快照（含测试员留下的 minimax-7327fc1b）升级后照读。
	dir := t.TempDir()
	key, err := config.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"accounts":[],"claimSnapshots":{"minimax-legacy":{"provider":"minimax","at":1797784149295,"balanceAfter":776.05,"delta":400}}}`
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(dir, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := m.LastClaimSnapshots("minimax")
	if len(got) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(got))
	}
	snap := got[0].Snapshot
	if snap.Provider != "minimax" || snap.At != 1797784149295 || snap.BalanceAfter != 776.05 || snap.Delta != 400 {
		t.Fatalf("old-format snapshot fields wrong: %+v", snap)
	}
	if snap.Unit != "" {
		t.Fatalf("default unit must be \"\" (= credit), got %q", snap.Unit)
	}
	if snap.CoversToday != nil {
		t.Fatalf("default coversToday must be nil (= today), got %v", *snap.CoversToday)
	}
}

func TestClaimSnapshotUnitCoversTodayRoundTrip(t *testing.T) {
	// P2-2：新格式快照（带 unit + coversToday）写入 → 原子落盘 → 重载读回，
	// 全字段无损（额度制渠道 unit=token、coversToday=false 如实持久化）。
	env := newTestManager(t)
	m := env.m
	covers := false
	if err := m.RecordClaimSnapshot("zcode-abc", ClaimSnapshot{
		Provider: "zcode", At: 5000, BalanceAfter: 1000000, Unit: "token", Delta: 500000, CoversToday: &covers,
	}); err != nil {
		t.Fatal(err)
	}
	m2, err := NewManager(env.dir, env.key, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := m2.LastClaimSnapshots("zcode")
	if len(got) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(got))
	}
	snap := got[0].Snapshot
	if snap.Unit != "token" {
		t.Fatalf("unit = %q, want token", snap.Unit)
	}
	if snap.CoversToday == nil || *snap.CoversToday != false {
		t.Fatalf("coversToday = %v, want false", snap.CoversToday)
	}
	if snap.BalanceAfter != 1000000 || snap.Delta != 500000 || snap.At != 5000 {
		t.Fatalf("snapshot fields wrong: %+v", snap)
	}
}
