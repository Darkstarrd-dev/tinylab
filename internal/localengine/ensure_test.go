package localengine

import (
	"context"
	"errors"
	"testing"
)

func TestManagerEnsureReadyBindingAndShutdownAll(t *testing.T) {
	starter := &fakeStarter{}
	manager := newTestManager(starter, &fakeProbe{})
	spec := testSpec(t, "engine", 19111, "ensure-group")
	spec.ProviderID = "local-provider"
	if err := manager.Register(spec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.EnsureReady(ctx, "unbound", "m1"); err != nil {
		t.Fatalf("unbound provider must be a no-op: %v", err)
	}
	if starter.callCount() != 0 {
		t.Fatal("unbound provider started a process")
	}
	if !manager.IsLocalEngineProvider("local-provider") || manager.IsLocalEngineProvider("unbound") {
		t.Fatal("provider binding lookup is incorrect")
	}
	if err := manager.EnsureReady(ctx, "local-provider", "m1"); err != nil {
		t.Fatalf("EnsureReady: %v", err)
	}
	if starter.callCount() != 1 {
		t.Fatalf("starter calls = %d, want 1", starter.callCount())
	}
	if budget := manager.LocalEngineColdStartBudget("local-provider", "m1"); budget != 0 {
		t.Fatalf("ready engine has cold-start budget %v", budget)
	}
	if err := manager.EnsureReady(ctx, "local-provider", "m1"); err != nil {
		t.Fatalf("ready EnsureReady: %v", err)
	}
	if starter.callCount() != 1 {
		t.Fatal("ready engine was started twice")
	}
	if err := manager.ShutdownAll(ctx); err != nil {
		t.Fatalf("ShutdownAll: %v", err)
	}
	if !starter.process(0).isStopped() {
		t.Fatal("ShutdownAll did not stop the owned process")
	}
}

func TestManagerEnsureReadyReadyInstanceIgnoresReadOnlyForInference(t *testing.T) {
	starter := &fakeStarter{}
	manager := newTestManager(starter, &fakeProbe{})
	spec := testSpec(t, "readonly-ready", 19127, "readonly-ready")
	spec.ProviderID = "local-provider"
	if err := manager.Register(spec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.EnsureReady(ctx, "local-provider", "m1"); err != nil {
		t.Fatal(err)
	}
	manager.SetReadOnly(true)
	if err := manager.EnsureReady(ctx, "local-provider", "m1"); err != nil {
		t.Fatalf("readOnly blocked an already-ready inference: %v", err)
	}
	if err := manager.EnsureReady(ctx, "local-provider", "different-model"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("readOnly control error = %v, want ErrReadOnly", err)
	}
	if starter.callCount() != 1 {
		t.Fatalf("readOnly ready inference started another process: %d", starter.callCount())
	}
	manager.SetReadOnly(false)
	if err := manager.ShutdownAll(ctx); err != nil {
		t.Fatal(err)
	}
}
