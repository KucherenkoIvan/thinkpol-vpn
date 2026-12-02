package transport

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// TCPResends reads c's send counters from TCP_CONNECTION_INFO: bytes
// sent and retransmitted. That tcpi_txbytes counts the retransmitted
// bytes too, as Linux's tcpi_bytes_sent does, is checked on loopback only,
// where nothing is resent: if it doesn't, a share reads up to its own size
// too high (4.2 % for 4 %). False if c is no TCP socket or the read
// fails.
func TCPResends(c net.Conn) (Resends, bool) {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return Resends{}, false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return Resends{}, false
	}
	var info *unix.TCPConnectionInfo
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		info, gerr = unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	}); err != nil || gerr != nil {
		return Resends{}, false
	}
	return Resends{Sent: info.Txbytes, Resent: info.Txretransmitbytes}, true
}
