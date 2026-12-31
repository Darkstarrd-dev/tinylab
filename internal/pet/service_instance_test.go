package pet

import (
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

func TestService_PerInstanceRuntimeIsolationAndPrimaryMirror(t *testing.T) {
	en := true
	cfg := config.PetConfig{
		Enabled: true,
		Instances: []config.PetInstanceConfig{
			{ID: config.DefaultPetInstanceID, PetID: config.DefaultBuiltinID, Name: "Main", Enabled: &en, IsPrimary: true},
			{ID: "pet-neko-2", PetID: config.DefaultBuiltinID, Name: "Neko", Enabled: &en, IsPrimary: false},
		},
	}
	svc := NewService(t.TempDir(), cfg, nil)
	defer svc.Close()
	now := time.UnixMilli(1_700_000_000_000)
	svc.nowFn = func() time.Time { return now }

	// 1. 副实例运行与待审批不应污染主实例顶层镜像
	svc.OnRunStartInstance("pet-neko-2", "run-2")
	snap := svc.Snapshot()
	if snap.BaseAnimation != AnimIdle || snap.ActiveRuns != 0 {
		t.Fatalf("primary mirror polluted by secondary run: %+v", snap)
	}
	st2 := snap.InstanceStates["pet-neko-2"]
	if st2.BaseAnimation != AnimRunning || st2.ActiveRuns != 1 {
		t.Fatalf("secondary instance expected running, got %+v", st2)
	}

	svc.OnApprovalPendingInstance("pet-neko-2", "run-2", "ap-2")
	snap = svc.Snapshot()
	if snap.InstanceStates["pet-neko-2"].BaseAnimation != AnimWaiting || snap.PendingApprovals != 0 {
		t.Fatalf("approval state mismatch: %+v", snap.InstanceStates)
	}

	// 2. 主实例独立触发挥手/动作/完成
	svc.WakeInstance(config.DefaultPetInstanceID, 5*time.Second)
	snap = svc.Snapshot()
	if snap.BaseAnimation != AnimWaving {
		t.Fatalf("primary expected waving, got %s", snap.BaseAnimation)
	}
	if snap.InstanceStates["pet-neko-2"].BaseAnimation != AnimWaiting {
		t.Fatalf("secondary expected still waiting, got %s", snap.InstanceStates["pet-neko-2"].BaseAnimation)
	}

	// 3. 副实例出错并确认，不影响主实例
	svc.OnRunEndInstance("pet-neko-2", "run-2", "error", "boom")
	snap = svc.Snapshot()
	if snap.InstanceStates["pet-neko-2"].BaseAnimation != AnimFailed {
		t.Fatalf("secondary expected failed, got %s", snap.InstanceStates["pet-neko-2"].BaseAnimation)
	}
	if snap.BaseAnimation != AnimWaving {
		t.Fatalf("primary should remain waving, got %s", snap.BaseAnimation)
	}
	svc.AcknowledgeInstance("pet-neko-2")
	snap = svc.Snapshot()
	if snap.InstanceStates["pet-neko-2"].BaseAnimation != AnimIdle {
		t.Fatalf("secondary expected idle after ack, got %s", snap.InstanceStates["pet-neko-2"].BaseAnimation)
	}

	// 4. 空 instanceId 的 OnRunEnd 自动匹配持有该 runID 的副实例
	now = now.Add(50 * time.Millisecond)
	svc.OnRunStartInstance("pet-neko-2", "run-auto")
	now = now.Add(50 * time.Millisecond)
	svc.OnRunEnd("run-auto", "completed", "")
	snap = svc.Snapshot()
	if snap.InstanceStates["pet-neko-2"].BaseAnimation != AnimReview || snap.Unreviewed {
		t.Fatalf("expected run-auto routed to pet-neko-2 review, got primary unreviewed=%v secondary=%+v", snap.Unreviewed, snap.InstanceStates["pet-neko-2"])
	}
}
