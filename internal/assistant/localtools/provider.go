package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

// LocalToolProvider implements assistant.ToolProvider for a single Advanced Mode
// run, bound to its effective workspace, ownerID, sessionID, and RuntimeConfig.
type LocalToolProvider struct {
	cfg       RuntimeConfig
	guard     *PathGuard
	queue     *FileMutationQueue
	overflow  *OverflowStore
	ownerID   string
	sessionID string
}

// NewLocalToolProvider constructs a per-run LocalToolProvider.
func NewLocalToolProvider(cfg RuntimeConfig, workspaceDir, ownerID, sessionID string, queue *FileMutationQueue, overflow *OverflowStore) *LocalToolProvider {
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		ws = cfg.WorkspaceRoot
	}
	if queue == nil {
		queue = NewFileMutationQueue()
	}
	return &LocalToolProvider{
		cfg: cfg,
		guard: &PathGuard{
			WorkspaceRoot:         ws,
			AllowOutsideWorkspace: cfg.AllowOutsideWorkspace,
			ConfigDir:             cfg.ConfigDir,
			Overflow:              overflow,
			OwnerID:               ownerID,
			SessionID:             sessionID,
		},
		queue:     queue,
		overflow:  overflow,
		ownerID:   ownerID,
		sessionID: sessionID,
	}
}

func (p *LocalToolProvider) ID() string { return SourceLocalAdvanced }

// PathGuard returns this provider's PathGuard for pre-execution policy checks.
func (p *LocalToolProvider) PathGuard() *PathGuard { return p.guard }

// WorkspaceLabel returns a safe display basename for the active workspace.
func (p *LocalToolProvider) WorkspaceLabel() string {
	if p == nil || p.guard == nil || strings.TrimSpace(p.guard.WorkspaceRoot) == "" {
		return "workspace"
	}
	base := filepath.Base(filepath.Clean(p.guard.WorkspaceRoot))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "workspace"
	}
	return base
}

// Tools returns the exact 4 Pi-boundary local tools.
func (p *LocalToolProvider) Tools(_ context.Context) []assistant.ToolSpec {
	return ToolSpecs()
}

// ToolSpecs returns the canonical 4 local tool definitions.
func ToolSpecs() []assistant.ToolSpec {
	return []assistant.ToolSpec{
		{
			Name:        ToolNameRead,
			Domain:      DomainLocal,
			Source:      SourceLocalAdvanced,
			Description: "Read a UTF-8 text file inside the allowed workspace with line pagination (offset/limit, max 2000 lines / 32 KiB per call). Also supports reading '@shell-out/...' overflow logs from the current session.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "File path relative to workspace root (or absolute path within allowed workspace, or '@shell-out/...' overflow log ID)",
					},
					"offset": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"description": "1-indexed starting line number (default 1)",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     DefaultReadMaxLines,
						"description": "Maximum number of lines to read (default 2000, max 2000)",
					},
				},
				"required": []string{"path"},
			},
			Risk:       assistant.RiskRead,
			ReadOnly:   true,
			CoreDirect: true,
			Tags:       []string{"local", "file", "read", "advanced"},
		},
		{
			Name:        ToolNameEdit,
			Domain:      DomainLocal,
			Source:      SourceLocalAdvanced,
			Description: "Apply one or more exact unique-match text replacements to an existing UTF-8 text file in the workspace. Preserves CRLF/LF line endings and writes atomically.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "File path relative to workspace root",
					},
					"edits": map[string]any{
						"type":     "array",
						"minItems": 1,
						"maxItems": MaxEditsPerCall,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"oldText": map[string]any{
									"type":        "string",
									"minLength":   1,
									"description": "Exact existing text to replace (must appear uniquely once in the file)",
								},
								"newText": map[string]any{
									"type":        "string",
									"description": "Replacement text",
								},
							},
							"required": []string{"oldText", "newText"},
						},
					},
				},
				"required": []string{"path", "edits"},
			},
			Risk:       assistant.RiskWrite,
			ReadOnly:   false,
			CoreDirect: true,
			Tags:       []string{"local", "file", "edit", "write", "advanced"},
		},
		{
			Name:        ToolNameWrite,
			Domain:      DomainLocal,
			Source:      SourceLocalAdvanced,
			Description: "Create or atomically overwrite a UTF-8 text file in the workspace (max 2 MiB). Automatically creates missing parent directories.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "File path relative to workspace root",
					},
					"content": map[string]any{
						"type":        "string",
						"description": "Full UTF-8 file content to write (max 2 MiB)",
					},
				},
				"required": []string{"path", "content"},
			},
			Risk:       assistant.RiskWrite,
			ReadOnly:   false,
			CoreDirect: true,
			Tags:       []string{"local", "file", "write", "advanced"},
		},
		{
			Name:        ToolNameShell,
			Domain:      DomainLocal,
			Source:      SourceLocalAdvanced,
			Description: "Execute a bounded, non-interactive shell command inside the workspace with process-tree containment, hard timeout, and stall detection.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"minLength":   1,
						"maxLength":   MaxShellCommandBytes,
						"description": "Non-interactive shell command to execute",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "Optional working directory relative to workspace root",
					},
					"timeout": map[string]any{
						"type":        "integer",
						"minimum":     MinTimeoutSec,
						"maximum":     MaxTimeoutSec,
						"description": "Timeout in seconds (default 120, max 600)",
					},
				},
				"required": []string{"command"},
			},
			Risk:       assistant.RiskWrite,
			ReadOnly:   false,
			CoreDirect: true,
			Tags:       []string{"local", "shell", "command", "advanced"},
		},
	}
}

// LLMToolDefs converts the 4 local ToolSpecs into OpenAI function definitions.
func (p *LocalToolProvider) LLMToolDefs() []assistant.LLMToolDef {
	specs := ToolSpecs()
	defs := make([]assistant.LLMToolDef, 0, len(specs))
	for _, s := range specs {
		defs = append(defs, assistant.LLMToolDef{
			Type: "function",
			Function: assistant.LLMFunctionSpec{
				Name:        s.Name,
				Description: s.Description,
				Parameters:  s.InputSchema,
			},
		})
	}
	return defs
}

// Execute dispatches one of the 4 local tools.
func (p *LocalToolProvider) Execute(ctx context.Context, name string, args map[string]any) assistant.ToolResult {
	switch name {
	case ToolNameRead:
		return p.execRead(ctx, args)
	case ToolNameEdit:
		return p.execEdit(ctx, args)
	case ToolNameWrite:
		return p.execWrite(ctx, args)
	case ToolNameShell:
		return p.execShell(ctx, args)
	default:
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "TOOL_NOT_FOUND", Message: fmt.Sprintf("unknown local tool %q", name)},
		}
	}
}

func validationError(msg string) assistant.ToolResult {
	return assistant.ToolResult{
		OK:    false,
		Error: &assistant.ToolError{Code: "VALIDATION_ERROR", Message: msg},
	}
}

func pathErrorToToolResult(err error) assistant.ToolResult {
	code := "PATH_DENIED"
	if errors.Is(err, ErrPathInvalid) {
		code = "VALIDATION_ERROR"
	} else if errors.Is(err, ErrPathSensitiveBlocked) || errors.Is(err, ErrPathOutsideWorkspace) || errors.Is(err, ErrOverflowAccessDenied) {
		code = "POLICY_DENIED"
	}
	return assistant.ToolResult{
		OK:       false,
		Rejected: code == "POLICY_DENIED",
		Error:    &assistant.ToolError{Code: code, Message: err.Error()},
	}
}

func intArg(args map[string]any, key string, fallback int) int {
	raw, ok := args[key]
	if !ok || raw == nil {
		return fallback
	}
	switch v := raw.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fallback
		}
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}
