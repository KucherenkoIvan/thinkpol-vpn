package ipstack

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
)

const timedOut = windows.WSAETIMEDOUT

// longest is an answer's: a longer one fits no TUN there is here.
const longest = 9216

type conn struct {
	*net.UDPConn
	b []byte
}

// openConn has none for pings.
func openConn(protocol byte, to netip.Addr, control func(network, address string, c syscall.RawConn) error) (*conn, error) {
	if protocol != packet.UDP {
		return nil, errors.ErrUnsupported
	}
	var l net.ListenConfig
	if control != nil {
		l.Control = func(network, _ string, c syscall.RawConn) error {
			return control(network, netip.AddrPortFrom(to, 0).String(), c)
		}
	}
	p, err := l.ListenPacket(context.Background(), udpOf(to), ":0")
	if err != nil {
		return nil, err
	}
	return &conn{UDPConn: p.(*net.UDPConn), b: make([]byte, room+longest)}, nil
}

func (c *conn) send(b []byte, to netip.AddrPort) { _, _ = c.WriteToUDPAddrPort(b, to) }

// receive waits for one, and has it after room.
func (c *conn) receive(got func(b []byte, from netip.AddrPort)) error {
	n, from, err := c.ReadFromUDPAddrPort(c.b[room:])
	switch {
	case errors.Is(err, windows.WSAECONNRESET), errors.Is(err, windows.WSAENETRESET), errors.Is(err, windows.WSAEMSGSIZE):
		return nil // of one datagram: nobody at a port, or too long
	case err != nil:
		return err
	}
	got(c.b[:room+n], netip.AddrPortFrom(from.Addr().Unmap(), from.Port()))
	return nil
}
