package transport

import (
	"net"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const sioTCPInfo = 0xd8000027 // SIO_TCP_INFO

// TCPResends reads Windows' TCP_INFO_v0. Microsoft doesn't say whether its bytes
// sent count retransmitted ones: if not, a share reads a little too high, as on
// macOS.
func TCPResends(c net.Conn) (Resends, bool) {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return Resends{}, false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return Resends{}, false
	}
	var version, got uint32
	var words [tcpInfoV0Size / 8]uint64 // aligned as the struct is
	info := unsafe.Slice((*byte)(unsafe.Pointer(&words)), tcpInfoV0Size)
	var ierr error
	if err := rc.Control(func(fd uintptr) {
		ierr = windows.WSAIoctl(windows.Handle(fd), sioTCPInfo, (*byte)(unsafe.Pointer(&version)), uint32(unsafe.Sizeof(version)),
			&info[0], uint32(len(info)), &got, nil, 0)
	}); err != nil || ierr != nil {
		return Resends{}, false
	}
	return parseTCPInfoV0(info[:got])
}
