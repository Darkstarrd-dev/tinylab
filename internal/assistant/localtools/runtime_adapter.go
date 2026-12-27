package localtools

import (
	"fmt"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

// Enabled reports whether Advanced Mode is currently enabled globally.
func (r *Runtime) Enabled() bool {
	if r == nil {
		return false
	}
	return r.Snapshot().Enabled
}

// EffectiveShell returns the concrete shell family ("powershell" or "bash").
func (r *Runtime) EffectiveShell() string {
	if r == nil {
		return ""
	}
	return r.Snapshot().EffectiveShell()
}

// WorkspaceLabel returns the safe basename of the configured workspace root.
func (r *Runtime) WorkspaceLabel() string {
	if r == nil {
		return ""
	}
	return r.Snapshot().WorkspaceLabel()
}

// PrepareRun validates the Advanced Mode request and constructs the per-run
// isolated provider, context provider, policy wrapper, and tool definitions.
func (r *Runtime) PrepareRun(
	ownerID, sessionID, workspaceDir string,
	basePolicy assistant.PolicyEngine,
	harnessReadOnly bool,
) (assistant.AdvancedRunBundle, error) {
	if r == nil {
		return assistant.AdvancedRunBundle{}, assistant.ErrAdvancedModeDisabled
	}
	cfg := r.Snapshot()
	if !cfg.Enabled {
		return assistant.AdvancedRunBundle{}, assistant.ErrAdvancedModeDisabled
	}

	effectiveWS := cfg.WorkspaceRoot
	if strings.TrimSpace(workspaceDir) != "" {
		rootGuard := &PathGuard{
			WorkspaceRoot:         cfg.WorkspaceRoot,
			AllowOutsideWorkspace: cfg.AllowOutsideWorkspace,
			ConfigDir:             cfg.ConfigDir,
		}
		resolved, _, err := rootGuard.Resolve(workspaceDir, OpCwd)
		if err != nil {
			return assistant.AdvancedRunBundle{}, fmt.Errorf("%w: %v", assistant.ErrInvalidWorkspaceDir, err)
		}
		effectiveWS = resolved
	}

	prov := NewLocalToolProvider(cfg, effectiveWS, ownerID, sessionID, r.queue, r.overflow)
	label := prov.WorkspaceLabel()
	ctxProv := LocalWorkspaceContextProvider{
		WorkspaceLabel:  label,
		Shell:           cfg.EffectiveShell(),
		HarnessReadOnly: harnessReadOnly,
	}
	policyWrapper := &AdvancedPolicyWrapper{
		Base:            basePolicy,
		Guard:           prov.PathGuard(),
		Config:          cfg,
		HarnessReadOnly: harnessReadOnly,
	}

	return assistant.AdvancedRunBundle{
		Provider:        prov,
		ContextProvider: ctxProv,
		Policy:          policyWrapper,
		WorkspaceLabel:  label,
		ExtraLLMTools:   prov.LLMToolDefs(),
	}, nil
}
