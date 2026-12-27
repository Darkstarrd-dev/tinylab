package localtools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

func (p *LocalToolProvider) execWrite(_ context.Context, args map[string]any) assistant.ToolResult {
	rawPath, _ := args["path"].(string)
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return validationError("path is required")
	}
	content, ok := args["content"].(string)
	if !ok {
		return validationError("content must be a string")
	}
	data := []byte(content)
	if len(data) > MaxWritableFileBytes {
		return validationError(fmt.Sprintf("content exceeds %d MiB limit", MaxWritableFileBytes>>20))
	}

	resolved, displayRel, err := p.guard.Resolve(rawPath, OpWrite)
	if err != nil {
		return pathErrorToToolResult(err)
	}

	var result assistant.ToolResult
	lockErr := p.queue.WithLock(resolved, func() error {
		perm := os.FileMode(0o644)
		if info, statErr := os.Stat(resolved); statErr == nil {
			if !info.Mode().IsRegular() {
				result = validationError(fmt.Sprintf("%q exists and is not a regular file", displayRel))
				return nil
			}
			if p := info.Mode().Perm(); p != 0 {
				perm = p
			}
		} else if !os.IsNotExist(statErr) {
			result = assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("cannot inspect %q: %v", displayRel, statErr)},
			}
			return nil
		}

		if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
			result = assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("failed to create parent directory: %v", err)},
			}
			return nil
		}

		if err := atomicWriteWorkspaceFile(resolved, data, perm); err != nil {
			result = assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("failed to write %q: %v", displayRel, err)},
			}
			return nil
		}

		lines := 0
		if len(content) > 0 {
			lines = strings.Count(content, "\n") + 1
		}
		result = assistant.ToolResult{
			OK: true,
			Data: map[string]any{
				"path":         displayRel,
				"bytesWritten": len(data),
				"lines":        lines,
			},
			Metadata: map[string]any{"budgetManaged": true},
		}
		return nil
	})
	if lockErr != nil {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "IO_ERROR", Message: lockErr.Error()},
		}
	}
	return result
}
