//go:build linux || darwin

package transport

import (
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// SetTCPNotSentLowat bounds what c's socket holds not yet sent. On Linux the
// socket takes a write only below n such bytes, so what waits behind a burst
// waits in the caller's queue rather than in the kernel. On macOS the option only
// delays the socket polling writable, and a Go write goes on until the socket
// refuses, so it holds little back (measured on loopback). Zero n leaves the
// kernel's default; set is whether the bound is in force.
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

// TCPNotSentLowat is for tests.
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
