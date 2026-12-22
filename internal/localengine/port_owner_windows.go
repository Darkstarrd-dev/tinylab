//go:build windows

package localengine

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	afInet              = 2
	afInet6             = 23
	tcpTableOwnerPIDAll = 5
)

type mibTCPRowOwnerPID struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPID  uint32
}

type mibTCP6RowOwnerPID struct {
	LocalAddr     [16]byte
	LocalScopeID  uint32
	LocalPort     uint32
	RemoteAddr    [16]byte
	RemoteScopeID uint32
	RemotePort    uint32
	State         uint32
	OwningPID     uint32
}

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// lookupPortOwner reads the OS TCP owner table. It is diagnostic only: the
// returned PID is never opened for termination by this package.
func lookupPortOwner(host string, port int) (uint32, bool) {
	if host == "" {
		host = "127.0.0.1"
	}
	if strings.EqualFold(host, "localhost") {
		if pid, ok := lookupTCP4Owner("127.0.0.1", port); ok {
			return pid, true
		}
		return lookupTCP6Owner("::1", port)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return 0, false
	}
	if ipv4 := ip.To4(); ipv4 != nil {
		return lookupTCP4Owner(host, port)
	}
	return lookupTCP6Owner(host, port)
}

func lookupTCP4Owner(host string, port int) (uint32, bool) {
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return 0, false
	}
	buffer, err := readTCPTable(afInet)
	if err != nil || len(buffer) < 4 {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint32(buffer[0:4]))
	rowSize := int(unsafe.Sizeof(mibTCPRowOwnerPID{}))
	if count < 0 || len(buffer) < 4+count*rowSize {
		return 0, false
	}
	for i := range count {
		row := buffer[4+i*rowSize : 4+(i+1)*rowSize]
		if networkPort(binary.LittleEndian.Uint32(row[8:12])) != port {
			continue
		}
		address := []byte{row[4], row[5], row[6], row[7]}
		if string(address) == string(ip) {
			return binary.LittleEndian.Uint32(row[20:24]), true
		}
	}
	return 0, false
}

func lookupTCP6Owner(host string, port int) (uint32, bool) {
	ip := net.ParseIP(host).To16()
	if ip == nil {
		return 0, false
	}
	buffer, err := readTCPTable(afInet6)
	if err != nil || len(buffer) < 4 {
		return 0, false
	}
	count := int(binary.LittleEndian.Uint32(buffer[0:4]))
	rowSize := int(unsafe.Sizeof(mibTCP6RowOwnerPID{}))
	if count < 0 || len(buffer) < 4+count*rowSize {
		return 0, false
	}
	for i := range count {
		row := buffer[4+i*rowSize : 4+(i+1)*rowSize]
		if networkPort(binary.LittleEndian.Uint32(row[20:24])) != port {
			continue
		}
		if string(row[0:16]) == string(ip) {
			return binary.LittleEndian.Uint32(row[52:56]), true
		}
	}
	return 0, false
}

func networkPort(value uint32) int {
	return int(binary.BigEndian.Uint16([]byte{byte(value), byte(value >> 8)}))
}

func readTCPTable(family uint32) ([]byte, error) {
	var size uint32
	err := callGetExtendedTCPTable(nil, &size, family)
	if err == windows.ERROR_NO_DATA {
		return nil, nil
	}
	if err != windows.ERROR_INSUFFICIENT_BUFFER {
		return nil, err
	}
	if size == 0 {
		return nil, nil
	}
	buffer := make([]byte, size)
	if err := callGetExtendedTCPTable(&buffer[0], &size, family); err != nil {
		return nil, err
	}
	if size > uint32(len(buffer)) {
		return nil, fmt.Errorf("TCP table grew during read")
	}
	return buffer[:size], nil
}

func callGetExtendedTCPTable(table *byte, size *uint32, family uint32) error {
	ordered := uintptr(1)
	result, _, _ := syscall.SyscallN(
		getExtendedTCPTable.Addr(),
		uintptr(unsafe.Pointer(table)),
		uintptr(unsafe.Pointer(size)),
		ordered,
		uintptr(family),
		uintptr(tcpTableOwnerPIDAll),
		0,
	)
	if result != 0 {
		return syscall.Errno(result)
	}
	return nil
}
