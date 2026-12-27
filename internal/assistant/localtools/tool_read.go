package localtools

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tinylab/tinylab/internal/assistant"
)

func (p *LocalToolProvider) execRead(_ context.Context, args map[string]any) assistant.ToolResult {
	rawPath, _ := args["path"].(string)
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return validationError("path is required")
	}

	offset := intArg(args, "offset", 1)
	if offset < 1 {
		offset = 1
	}
	limit := intArg(args, "limit", DefaultReadMaxLines)
	if limit < 1 {
		limit = 1
	}
	if limit > DefaultReadMaxLines {
		limit = DefaultReadMaxLines
	}

	resolved, displayRel, err := p.guard.Resolve(rawPath, OpRead)
	if err != nil {
		return pathErrorToToolResult(err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("cannot access %q: %v", displayRel, err)},
		}
	}
	if !info.Mode().IsRegular() {
		return validationError(fmt.Sprintf("%q is not a regular file", displayRel))
	}

	f, err := os.Open(resolved)
	if err != nil {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("cannot open %q: %v", displayRel, err)},
		}
	}
	defer f.Close()

	// Binary sniff on first 8 KiB.
	sniffBuf := make([]byte, BinarySniffBytes)
	sniffN, sniffErr := io.ReadFull(f, sniffBuf)
	if sniffErr != nil && sniffErr != io.EOF && sniffErr != io.ErrUnexpectedEOF {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("failed to read %q: %v", displayRel, sniffErr)},
		}
	}
	if bytes.IndexByte(sniffBuf[:sniffN], 0) >= 0 {
		return assistant.ToolResult{
			OK: true,
			Data: map[string]any{
				"path":      displayRel,
				"binary":    true,
				"sizeBytes": info.Size(),
				"message":   "binary file cannot be read as text",
			},
			Metadata: map[string]any{"budgetManaged": true},
		}
	}

	// Rewind to beginning and stream line-by-line with bufio.Reader.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return assistant.ToolResult{
			OK:    false,
			Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("failed to seek %q: %v", displayRel, err)},
		}
	}

	reader := bufio.NewReaderSize(f, 32*1024)
	var out strings.Builder
	var scannedBytes int64
	lineNum := 0
	startLine := 0
	endLine := 0
	returnedLines := 0
	hasMore := false
	byteBudgetHit := false

	for {
		lineBytes, readErr := reader.ReadBytes('\n')
		if len(lineBytes) > 0 {
			scannedBytes += int64(len(lineBytes))
			if scannedBytes > MaxReadScanBytes {
				return validationError(fmt.Sprintf("file scan exceeded %d MiB safety limit; use a smaller offset or filter with local_shell", MaxReadScanBytes>>20))
			}
			lineNum++
			if lineNum >= offset {
				if returnedLines >= limit {
					hasMore = true
					break
				}
				// Strip trailing \n and optional \r for clean line formatting.
				cleanLine := strings.TrimSuffix(string(lineBytes), "\n")
				cleanLine = strings.TrimSuffix(cleanLine, "\r")
				if len(cleanLine) > MaxReadLineBytes {
					truncLine, _ := TruncateUTF8Bytes(cleanLine, MaxReadLineBytes)
					cleanLine = truncLine + "... [line truncated]"
				}

				// Check 32 KiB byte budget before appending (always allow at least 1 line).
				addLen := len(cleanLine)
				if out.Len() > 0 {
					addLen++ // '\n'
				}
				if out.Len() > 0 && out.Len()+addLen > MaxReadBytes {
					hasMore = true
					byteBudgetHit = true
					break
				}
				if out.Len() > 0 {
					out.WriteByte('\n')
				}
				out.WriteString(cleanLine)
				if startLine == 0 {
					startLine = lineNum
				}
				endLine = lineNum
				returnedLines++
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return assistant.ToolResult{
				OK:    false,
				Error: &assistant.ToolError{Code: "IO_ERROR", Message: fmt.Sprintf("read error on %q: %v", displayRel, readErr)},
			}
		}
	}

	content := RedactLocalOutput(out.String())
	if hasMore {
		note := fmt.Sprintf("\n[Showing lines %d-%d", startLine, endLine)
		if byteBudgetHit {
			note += " (byte budget 32 KiB reached)"
		}
		note += fmt.Sprintf(". Use offset=%d to continue reading.]", endLine+1)
		content += note
	}

	return assistant.ToolResult{
		OK:        true,
		Truncated: hasMore,
		Data: map[string]any{
			"path":       displayRel,
			"content":    content,
			"startLine":  startLine,
			"endLine":    endLine,
			"linesRead":  returnedLines,
			"hasMore":    hasMore,
			"sizeBytes":  info.Size(),
			"nextOffset": endLine + 1,
		},
		Metadata: map[string]any{"budgetManaged": true},
	}
}
