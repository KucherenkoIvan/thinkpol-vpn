//go:build linux || darwin

package transport

import (
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// SetTCPNotSentLowat sets TCP_NOTSENT_LOWAT on c to n bytes. On Linux
// the socket takes a write only while it holds fewer than n bytes not yet
// sent, so what waits behind a burst waits in the caller's queue rather
// than in the kernel. On macOS the option only delays the socket polling
// writable: a Go write, which goes on until the socket refuses, still
// fills the send buffer (measured on loopback, TP-305), so it holds
// little back there. set is whether the bound is now in force: zero, or a
// c that isn't a socket, sets nothing (the kernel's default, which on
// Linux is the net.ipv4.tcp_notsent_lowat sysctl, unbounded unless
// changed).
func SetTCPNotSentLowat(c net.Conn, n int) (set bool, err error) {
	if n == 0 {
		return false, nil
	}
	sc, ok := c.(syscall.Conn)
	if !ok {
		return false, nil
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return false, fmt.Errorf("TCP_NOTSENT_LOWAT: %w", err)
	}
	var serr error
	if err := rc.Control(func(fd uintptr) {
		serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, n)
	}); err != nil {
		return false, fmt.Errorf("TCP_NOTSENT_LOWAT: %w", err)
	}
	if serr != nil {
		return false, fmt.Errorf("TCP_NOTSENT_LOWAT %d: %w", n, serr)
	}
	return true, nil
}

// TCPNotSentLowat reads TCP_NOTSENT_LOWAT from c; false if c is no
// socket or the read fails. Only tests read it back.
func TCPNotSentLowat(c net.Conn) (int, bool) {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return 0, false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return 0, false
	}
	var n int
	var gerr error
	if err := rc.Control(func(fd uintptr) {
		n, gerr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT)
	}); err != nil || gerr != nil {
		return 0, false
	}
	return n, true
}
