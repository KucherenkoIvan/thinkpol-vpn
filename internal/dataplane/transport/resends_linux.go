package transport

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// TCPResends falls back to segments times the MSS on kernels before 4.19, which
// don't count bytes. Before 4.6 tcpi_data_segs_out reads 0, so nothing is ever
// sent by this count.
func TCPResends(c net.Conn) (Resends, bool) {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return Resends{}, false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return Resends{}, false
	}
	var info *unix.TCPInfo
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		info, gerr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	}); err != nil || gerr != nil {
		return Resends{}, false
	}
	if info.Bytes_sent > 0 {
		return Resends{Sent: info.Bytes_sent, Resent: info.Bytes_retrans}, true
	}
	mss := uint64(max(info.Snd_mss, 1))
	return Resends{Sent: uint64(info.Data_segs_out) * mss, Resent: uint64(info.Total_retrans) * mss}, true
}
