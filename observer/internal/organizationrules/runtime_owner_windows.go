package organizationrules

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

var getExtendedTCPTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func ownsRuntimeConnection(ctx context.Context, pid int, server, client netip.AddrPort) (bool, error) {
	// A server listening on all interfaces may accept IPv4 through an IPv6 socket.
	for _, family := range []uintptr{windows.AF_INET, windows.AF_INET6} {
		owns, err := ownsWindowsRuntimeConnection(ctx, family, pid, server, client)
		if family == windows.AF_INET6 && errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
			return false, nil
		}
		if owns || err != nil {
			return owns, err
		}
	}
	return false, nil
}

func ownsWindowsRuntimeConnection(ctx context.Context, family uintptr, pid int, server, client netip.AddrPort) (bool, error) {
	// TCP_TABLE_OWNER_PID_CONNECTIONS includes the addresses of both ends
	// and the owning PID. Ports are stored in network byte order.
	const ownerPIDConnections = 4
	size := uint32(4096)
	for range 3 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if size < 4 || size > 16<<20 {
			break
		}
		data := make([]byte, size)
		status, _, _ := getExtendedTCPTable.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&size)), 0, family, ownerPIDConnections, 0)
		switch windows.Errno(status) {
		case windows.ERROR_INSUFFICIENT_BUFFER:
			continue
		case 0:
		default:
			return false, windows.Errno(status)
		}
		var rowSize, ownerOffset, stateOffset uint32 = 24, 20, 0
		if family == windows.AF_INET6 {
			rowSize, ownerOffset, stateOffset = 56, 52, 48
		}
		count := binary.LittleEndian.Uint32(data[:4])
		if uint64(count)*uint64(rowSize) > uint64(len(data)-4) {
			return false, errors.New("invalid Windows TCP connection table")
		}
		for index := uint32(0); index < count; index++ {
			start := 4 + index*rowSize
			row := data[start : start+rowSize]
			if binary.LittleEndian.Uint32(row[stateOffset:]) != 5 || binary.LittleEndian.Uint32(row[ownerOffset:]) != uint32(pid) {
				continue
			}
			if matchesWindowsRuntimeEndpoints(row, family, server, client) {
				return true, nil
			}
		}
		return false, nil
	}
	return false, errors.New("Windows TCP connection table is unavailable")
}

func matchesWindowsRuntimeEndpoints(row []byte, family uintptr, server, client netip.AddrPort) bool {
	var local, remote netip.AddrPort
	if family == windows.AF_INET6 {
		local = netip.AddrPortFrom(netip.AddrFrom16([16]byte(row[0:16])), binary.BigEndian.Uint16(row[20:22]))
		remote = netip.AddrPortFrom(netip.AddrFrom16([16]byte(row[24:40])), binary.BigEndian.Uint16(row[44:46]))
	} else {
		local = netip.AddrPortFrom(netip.AddrFrom4([4]byte(row[4:8])), binary.BigEndian.Uint16(row[8:10]))
		remote = netip.AddrPortFrom(netip.AddrFrom4([4]byte(row[12:16])), binary.BigEndian.Uint16(row[16:18]))
	}
	return sameRuntimeEndpoint(local, server) && sameRuntimeEndpoint(remote, client)
}
