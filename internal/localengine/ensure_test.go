package localengine

import (
	"context"
	"errors"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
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

func TestManagerEnsureReadyFixedModelEngineWithoutOverride(t *testing.T) {
	starter := &fakeStarter{}
	manager := newTestManager(starter, &fakeProbe{})
	spec := testSpec(t, "fixed-engine", 19128, "fixed-group")
	spec.ProviderID = "local-fixed"
	spec.AllowedOverrides = nil
	if err := manager.Register(spec); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Start(ctx, "fixed-engine"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if budget := manager.LocalEngineColdStartBudget("local-fixed", "Muse-Glimmer-1.5"); budget != 0 {
		t.Fatalf("ready fixed-model engine cold-start budget = %v, want 0", budget)
	}
	if err := manager.EnsureReady(ctx, "local-fixed", "Muse-Glimmer-1.5"); err != nil {
		t.Fatalf("EnsureReady on fixed-model engine failed: %v", err)
	}
	if starter.callCount() != 1 {
		t.Fatalf("fixed-model engine restarted unexpectedly: calls=%d", starter.callCount())
	}
	if err := manager.ShutdownAll(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagerUnifiedLocalEngineAutoStartTargetAndDisabled(t *testing.T) {
	starter := &fakeStarter{}
	manager := newTestManager(starter, &fakeProbe{})

	specA := testSpec(t, "llama-qwen35-256", 19131, "gpu-a")
	specA.UpstreamModel = "qwen3.5-35b"
	specB := testSpec(t, "strata-qwen4-384", 19132, "gpu-b")
	disabled := false
	specB.Enabled = &disabled

	if err := manager.Register(specA); err != nil {
		t.Fatal(err)
	}
	if err := manager.Register(specB); err != nil {
		t.Fatal(err)
	}

	if !manager.IsLocalEngineProvider(config.LocalEngineProviderID) {
		t.Fatal("unified localengine provider must be managed")
	}

	baseURL, upstreamModel, ok := manager.ResolveLocalEngineTarget(config.LocalEngineProviderID, "llama-qwen35-256")
	if !ok || baseURL != "http://127.0.0.1:19131" || upstreamModel != "qwen3.5-35b" {
		t.Fatalf("ResolveLocalEngineTarget(A) = (%q, %q, %v)", baseURL, upstreamModel, ok)
	}

	ctx := context.Background()
	if err := manager.EnsureReady(ctx, config.LocalEngineProviderID, "strata-qwen4-384"); !errors.Is(err, ErrEngineDisabled) {
		t.Fatalf("EnsureReady(disabled) = %v, want ErrEngineDisabled", err)
	}
	if err := manager.Start(ctx, "strata-qwen4-384"); !errors.Is(err, ErrEngineDisabled) {
		t.Fatalf("Start(disabled) = %v, want ErrEngineDisabled", err)
	}
	if _, _, ok := manager.ResolveLocalEngineTarget(config.LocalEngineProviderID, "strata-qwen4-384"); ok {
		t.Fatal("disabled engine must not resolve target")
	}

	if err := manager.EnsureReady(ctx, config.LocalEngineProviderID, "llama-qwen35-256"); err != nil {
		t.Fatalf("EnsureReady(A): %v", err)
	}
	if starter.callCount() != 1 {
		t.Fatalf("starter calls = %d, want 1", starter.callCount())
	}
	if err := manager.ShutdownAll(ctx); err != nil {
		t.Fatalf("ShutdownAll: %v", err)
	}
}
