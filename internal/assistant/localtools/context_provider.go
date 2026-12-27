package localtools

import (
	"context"
	"fmt"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

// LocalWorkspaceContextProvider injects Advanced Mode local tool guidelines
// into the system prompt (Priority 30) only during an Advanced Mode run.
type LocalWorkspaceContextProvider struct {
	WorkspaceLabel  string
	Shell           string
	HarnessReadOnly bool
}

func (LocalWorkspaceContextProvider) ID() string    { return "local_workspace_context" }
func (LocalWorkspaceContextProvider) Priority() int { return 30 }

func (p LocalWorkspaceContextProvider) BuildContext(_ context.Context, _ assistant.ContextBuildInput) (string, error) {
	label := strings.TrimSpace(p.WorkspaceLabel)
	if label == "" {
		label = "workspace"
	}
	shell := strings.TrimSpace(p.Shell)
	if shell == "" {
		shell = "powershell"
	}
	var b strings.Builder
	b.WriteString("## Advanced Mode — Local Workspace Tools\n")
	b.WriteString(fmt.Sprintf("- Active workspace: `%s` (use relative paths inside this workspace; shell: `%s`).\n", label, shell))
	b.WriteString("- Available local tools: `local_read` (paginated UTF-8 file read, max 2000 lines / 32 KiB), `local_edit` (exact unique-match atomic edit), `local_write` (atomic file create/overwrite, max 2 MiB), `local_shell` (bounded non-interactive command execution).\n")
	b.WriteString("- Always use `local_read` to inspect files (never shell `cat`/`type`/`Get-Content`), and prefer `local_edit` over rewriting whole files.\n")
	b.WriteString("- If `local_shell` output is truncated and returns an `overflowLogId` (`@shell-out/...`), read it with `local_read` using `offset`/`limit`.\n")
	b.WriteString("- Sensitive credentials, `.env` secrets, SSH/cloud keys, and TinyLab internal config/state files are strictly blocked.\n")
	if p.HarnessReadOnly {
		b.WriteString("- READ-ONLY LOCKDOWN ACTIVE: `local_edit`, `local_write`, and non-read-only `local_shell` commands are disabled.\n")
	}
	return b.String(), nil
}
