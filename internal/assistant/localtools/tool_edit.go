package localtools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

type editOp struct {
	oldText string
	newText string
}

type editMatch struct {
	start   int
	end     int
	oldText string
	newText string
}

func (p *LocalToolProvider) execEdit(_ context.Context, args map[string]any) assistant.ToolResult {
	rawPath, _ := args["path"].(string)
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return validationError("path is required")
	}

	edits, err := parseEditsArg(args["edits"])
	if err != nil {
		return validationError(err.Error())
	}

	resolved, displayRel, err := p.guard.Resolve(rawPath, OpWrite)
	if err != nil {
		return pathErrorToToolResult(err)
	}

	var result assistant.ToolResult
	lockErr := p.queue.WithLock(resolved, func() error {
		info, err := os.Stat(resolved)
		if err != nil {
			result = assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("cannot access %q: %v", displayRel, err)},
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			result = validationError(fmt.Sprintf("%q is not a regular file", displayRel))
			return nil
		}
		if info.Size() > MaxEditableFileBytes {
			result = validationError(fmt.Sprintf("file %q exceeds %d MiB editable limit", displayRel, MaxEditableFileBytes>>20))
			return nil
		}

		rawBytes, err := os.ReadFile(resolved)
		if err != nil {
			result = assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("cannot read %q: %v", displayRel, err)},
			}
			return nil
		}
		sniffLen := len(rawBytes)
		if sniffLen > BinarySniffBytes {
			sniffLen = BinarySniffBytes
		}
		if bytes.IndexByte(rawBytes[:sniffLen], 0) >= 0 {
			result = validationError(fmt.Sprintf("binary file %q cannot be edited", displayRel))
			return nil
		}

		origText := string(rawBytes)
		useCRLF := strings.Contains(origText, "\r\n")
		normOrig := strings.ReplaceAll(origText, "\r\n", "\n")

		// Locate every edit uniquely on the pre-edit normalized text.
		matches := make([]editMatch, 0, len(edits))
		for i, ed := range edits {
			normOld := strings.ReplaceAll(ed.oldText, "\r\n", "\n")
			normNew := strings.ReplaceAll(ed.newText, "\r\n", "\n")
			first := strings.Index(normOrig, normOld)
			if first < 0 {
				result = assistant.ToolResult{
					OK: false,
					Error: &assistant.ToolError{
						Code:    "EDIT_NOT_FOUND",
						Message: fmt.Sprintf("edits[%d].oldText not found in %q", i, displayRel),
					},
				}
				return nil
			}
			// Check uniqueness: search after first+1 to catch even overlapping duplicates.
			if strings.Index(normOrig[first+1:], normOld) >= 0 {
				result = assistant.ToolResult{
					OK: false,
					Error: &assistant.ToolError{
						Code:    "EDIT_AMBIGUOUS",
						Message: fmt.Sprintf("edits[%d].oldText appears multiple times in %q; provide more surrounding context lines", i, displayRel),
					},
				}
				return nil
			}
			matches = append(matches, editMatch{
				start:   first,
				end:     first + len(normOld),
				oldText: normOld,
				newText: normNew,
			})
		}

		// Sort ascending by start offset and reject any overlap.
		sort.Slice(matches, func(i, j int) bool {
			return matches[i].start < matches[j].start
		})
		for i := 1; i < len(matches); i++ {
			if matches[i-1].end > matches[i].start {
				result = assistant.ToolResult{
					OK: false,
					Error: &assistant.ToolError{
						Code:    "EDIT_OVERLAP",
						Message: fmt.Sprintf("edit ranges overlap in %q", displayRel),
					},
				}
				return nil
			}
		}

		// Stitch replacement result in ascending order.
		var rebuilt strings.Builder
		cursor := 0
		for _, m := range matches {
			rebuilt.WriteString(normOrig[cursor:m.start])
			rebuilt.WriteString(m.newText)
			cursor = m.end
		}
		rebuilt.WriteString(normOrig[cursor:])

		outText := rebuilt.String()
		if useCRLF {
			outText = strings.ReplaceAll(outText, "\n", "\r\n")
		}
		outBytes := []byte(outText)
		if len(outBytes) > MaxEditableFileBytes {
			result = validationError(fmt.Sprintf("edited output exceeds %d MiB limit", MaxEditableFileBytes>>20))
			return nil
		}

		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		if err := atomicWriteWorkspaceFile(resolved, outBytes, perm); err != nil {
			result = assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("failed to write %q: %v", displayRel, err)},
			}
			return nil
		}

		diffSummary := RedactLocalOutput(buildCompactDiffSummary(matches))
		result = assistant.ToolResult{
			OK: true,
			Data: map[string]any{
				"path":         displayRel,
				"editsApplied": len(matches),
				"bytesWritten": len(outBytes),
				"diffSummary":  diffSummary,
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

func parseEditsArg(raw any) ([]editOp, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, fmt.Errorf("edits must be a non-empty array")
	}
	if len(items) > MaxEditsPerCall {
		return nil, fmt.Errorf("edits exceeds maximum of %d items per call", MaxEditsPerCall)
	}
	out := make([]editOp, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("edits[%d] must be an object", i)
		}
		oldText, okOld := m["oldText"].(string)
		newText, okNew := m["newText"].(string)
		if !okOld || oldText == "" {
			return nil, fmt.Errorf("edits[%d].oldText must be a non-empty string", i)
		}
		if !okNew {
			return nil, fmt.Errorf("edits[%d].newText must be a string", i)
		}
		out = append(out, editOp{oldText: oldText, newText: newText})
	}
	return out, nil
}

func buildCompactDiffSummary(matches []editMatch) string {
	var b strings.Builder
	for i, m := range matches {
		if i > 0 {
			b.WriteString("\n---\n")
		}
		for _, line := range strings.Split(m.oldText, "\n") {
			b.WriteString("- ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
		for _, line := range strings.Split(m.newText, "\n") {
			b.WriteString("+ ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
		if b.Len() >= MaxEditDiffSummaryBytes {
			break
		}
	}
	s := strings.TrimRight(b.String(), "\n")
	if len(s) > MaxEditDiffSummaryBytes {
		trunc, _ := TruncateUTF8Bytes(s, MaxEditDiffSummaryBytes)
		return trunc + "\n... [diff truncated]"
	}
	return s
}
