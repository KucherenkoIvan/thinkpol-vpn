//go:build !windows

// Package ipstacktest has both ends of what a [ipstack.Forwarder] opens, for tests.
package ipstacktest

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
)

const patience = 10 * time.Second

// Own4 and Own6 are the addresses that a [Host] sends from.
var Own4, Own6 = netip.MustParseAddr("100.64.0.7"), netip.MustParseAddr("fd00::7")

// Host is who sends the packets.
type Host struct{ *ipstack.Stack }

func NewHost(t *testing.T, mtu uint32, out func(packet []byte)) Host {
	t.Helper()
	s, err := ipstack.New(mtu, out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Destroy)
	return Host{s}
}

func (h Host) Connect(t *testing.T, to netip.AddrPort) (net.Conn, error) {
	t.Helper()
	from := Own4
	if to.Addr().Is6() {
		from = Own6
	}
	return h.ConnectFrom(t, from, to)
}

func (h Host) ConnectFrom(t *testing.T, from netip.Addr, to netip.AddrPort) (net.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	c, err := h.Dial(ctx, "tcp", from, to)
	if err == nil {
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(patience))
	}
	return c, err
}

// Ends are both of a connection to a listener at.
func (h Host) Ends(t *testing.T, at string) (net.Conn, *net.TCPConn) {
	t.Helper()
	to, got := FarEnd(t, at)
	near, err := h.Connect(t, to)
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	t.Cleanup(func() { _ = far.Close() })
	return near, far
}

func (h Host) Port(t *testing.T, at netip.AddrPort) net.PacketConn {
	t.Helper()
	c, err := h.ListenPacket(at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(patience))
	return c
}

// FarEnd listens, and has what connected.
func FarEnd(t *testing.T, at string) (netip.AddrPort, <-chan *net.TCPConn) {
	t.Helper()
	l, err := net.Listen("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan *net.TCPConn, 10)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(patience))
			got <- c.(*net.TCPConn)
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().(*net.TCPAddr).AddrPort(), got
}

// Echo answers each datagram with itself and more, and has who sent it.
func Echo(t *testing.T, at string, more []byte) (netip.AddrPort, <-chan netip.AddrPort) {
	t.Helper()
	c, err := net.ListenPacket("udp", at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	from := make(chan netip.AddrPort, 1000)
	go func() {
		b := make([]byte, 2000)
		for {
			n, a, err := c.ReadFrom(b)
			if err != nil {
				return
			}
			from <- a.(*net.UDPAddr).AddrPort()
			_, _ = c.WriteTo(append(b[:n:n], more...), a)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr).AddrPort(), from
}

func Ask(t *testing.T, c net.PacketConn, to netip.AddrPort) []byte {
	t.Helper()
	if _, err := c.WriteTo([]byte("who"), net.UDPAddrFromAddrPort(to)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5000)
	n, from, err := c.ReadFrom(b)
	if err != nil {
		t.Fatalf("%v: %v", to, err)
	}
	if from.(*net.UDPAddr).AddrPort() != to {
		t.Errorf("%v has answered for %v", from, to)
	}
	return b[:n]
}
