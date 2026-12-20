// harness_port_retry_test.go — P1-6 回归：次级 harness 端口监听失败后
// 状态失同步导致无法热重试的修复验证。
//
// 旧行为：app 启动路径预赋值 harnessPortCur，监听失败后 harnessSrv==nil
// 但 harnessPortCur==port，applyHarnessConfig 的 changed 判定恒 false →
// 同端口永远无法重试。修复后 harnessPortCur 只在监听成功后写入，
// stopHarnessServerLocked 归零，applyHarnessConfig 允许
// 「port>0 且 harnessSrv==nil」时重新启动。
package app

import (
	"net"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/registry"
)

func TestHarnessPortHotRetryAfterListenFailure(t *testing.T) {
	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	svc := harness.NewService(harness.Deps{Reg: reg, Logger: console.New(10)})
	a := &App{
		harnessService: svc,
		logger:         console.New(100),
		cfg:            cfg,
	}
	t.Cleanup(a.stopHarnessServer)

	hc := config.HarnessConfig{Port: 0, MaxInvokeBodyMB: 8, MaxConcurrency: 8, StreamTimeoutSec: 120}

	// 占用一个空闲端口，模拟监听失败。
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	hc.Port = blocker.Addr().(*net.TCPAddr).Port

	// 第一次 apply：监听失败 → 服务未起且端口状态必须归零（可重试）。
	a.applyHarnessConfig(hc)
	a.harnessMu.Lock()
	srvNil := a.harnessSrv == nil
	portCur := a.harnessPortCur
	a.harnessMu.Unlock()
	if !srvNil {
		t.Fatal("harnessSrv should be nil after failed listen")
	}
	if portCur != 0 {
		t.Fatalf("harnessPortCur = %d after failed listen, want 0 (state must not desync)", portCur)
	}

	// 释放占用端口。
	if err := blocker.Close(); err != nil {
		t.Fatalf("close blocker: %v", err)
	}

	// 第二次 apply（同端口值）：必须能热重试启动。
	a.applyHarnessConfig(hc)
	a.harnessMu.Lock()
	started := a.harnessSrv != nil && a.harnessPortCur == hc.Port
	a.harnessMu.Unlock()
	if !started {
		t.Fatalf("hot retry failed: harnessSrv==nil=%v harnessPortCur=%d, want listening on %d",
			a.harnessSrv == nil, a.harnessPortCur, hc.Port)
	}
}
