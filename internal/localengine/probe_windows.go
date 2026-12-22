//go:build windows

package localengine

import (
	"errors"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// isConnectionRefused 识别 Windows 上的连接拒绝错误。
// Windows connectex 返回 WSAECONNREFUSED (10061)，与 Go Windows syscall.ECONNREFUSED 不同，
// 且错误文本为 "actively refused" 而非 "connection refused"。
func isConnectionRefused(err error) bool {
	if errors.Is(err, windows.WSAECONNREFUSED) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "connection refused") || strings.Contains(lower, "actively refused")
}
