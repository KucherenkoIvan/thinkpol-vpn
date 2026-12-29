//go:build !windows

package ipstack

import (
	"errors"
	"net/netip"
	"os"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

const timedOut = unix.ETIMEDOUT

type conn struct {
	*os.File
	raw syscall.RawConn
}

// openConn makes one for pings too, where the system lets everybody have them.
func openConn(protocol byte, to netip.Addr, control func(network, address string, c syscall.RawConn) error) (*conn, error) {
	family := unix.AF_INET6
	if to.Is4() {
		family = unix.AF_INET
	}
	fd, err := unix.Socket(family, unix.SOCK_DGRAM, int(protocol))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	c := &conn{File: os.NewFile(uintptr(fd), "")}
	if c.raw, err = c.SyscallConn(); err == nil && control != nil {
		err = control(udpOf(to), netip.AddrPortFrom(to, 0).String(), c.raw)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

func (c *conn) send(b []byte, to netip.AddrPort) {
	_ = c.raw.Write(func(fd uintptr) bool {
		_ = unix.Sendto(int(fd), b, 0, sockaddr(to))
		return true
	})
}

var buffers = sync.Pool{New: func() any { b := make([]byte, room+1<<16); return &b }}

// receive waits for one, and has it after room.
func (c *conn) receive(got func(b []byte, from netip.AddrPort)) error {
	var failed error
	err := c.raw.Read(func(fd uintptr) bool {
		b := buffers.Get().(*[]byte) // not while it waits
		defer buffers.Put(b)
		n, from, err := unix.Recvfrom(int(fd), (*b)[room:], 0)
		if errors.Is(err, unix.EAGAIN) {
			return false
		}
		if failed = err; err == nil {
			got((*b)[:room+n], fromSockaddr(from))
		}
		return true
	})
	return errors.Join(err, failed)
}

func sockaddr(a netip.AddrPort) unix.Sockaddr {
	if a.Addr().Is4() {
		return &unix.SockaddrInet4{Port: int(a.Port()), Addr: a.Addr().As4()}
	}
	return &unix.SockaddrInet6{Port: int(a.Port()), Addr: a.Addr().As16()}
}

func fromSockaddr(a unix.Sockaddr) netip.AddrPort {
	switch a := a.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4(a.Addr), uint16(a.Port))
	case *unix.SockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16(a.Addr), uint16(a.Port))
	}
	return netip.AddrPort{}
}
