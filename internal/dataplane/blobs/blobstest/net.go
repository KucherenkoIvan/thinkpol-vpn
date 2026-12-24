// Package blobstest is an overlay in memory for tests of blob services.
package blobstest

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// Net is the overlay in memory, so that the services on it run in a
// synctest bubble. A server sees a dialer's overlay address as the
// connection's remote end, as it would through the tunnel.
type Net struct {
	mu        sync.Mutex
	listeners map[netip.AddrPort]*Listener
}

func New() *Net { return &Net{listeners: map[netip.AddrPort]*Listener{}} }

func (n *Net) Listen(addr netip.AddrPort) (net.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listeners[addr] != nil {
		return nil, syscall.EADDRINUSE
	}
	l := &Listener{addr: addr, conns: make(chan net.Conn), closed: make(chan struct{})}
	l.close = sync.OnceFunc(func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.listeners, addr)
		close(l.closed)
	})
	n.listeners[addr] = l
	return l, nil
}

// Listener is the listener open at addr, nil without one.
func (n *Net) Listener(addr netip.AddrPort) *Listener {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.listeners[addr]
}

// Listening is every address with a listener.
func (n *Net) Listening() []netip.AddrPort {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Collect(maps.Keys(n.listeners))
}

// Dial from no local address is a dial from outside the overlay.
func (n *Net) Dial(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	l := n.Listener(remote)
	if l == nil {
		return nil, syscall.ECONNREFUSED
	}
	if !local.IsValid() {
		local = netip.MustParseAddr("127.0.0.1")
	}
	client, server := net.Pipe()
	reset := new(atomic.Bool)
	select {
	case l.conns <- &servedConn{Conn: server, remote: netip.AddrPortFrom(local, 1), reset: reset}:
		c := &dialedConn{Conn: client, reset: reset, buffer: make(chan []byte, 64), closed: make(chan struct{})}
		c.close = sync.OnceFunc(func() { close(c.closed) })
		go c.send()
		return c, nil
	case <-l.closed:
		return nil, syscall.ECONNREFUSED
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Fake makes a raw server at addr that handles each connection with h.
func (n *Net) Fake(t *testing.T, addr netip.AddrPort, h func(c net.Conn)) {
	t.Helper()
	l, err := n.Listen(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = c.Close() }(); h(c) }()
		}
	}()
}

// Listener is a server's listener on the Net.
type Listener struct {
	addr   netip.AddrPort
	conns  chan net.Conn
	closed chan struct{}
	close  func()
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error   { l.close(); return nil }
func (l *Listener) Addr() net.Addr { return net.TCPAddrFromAddrPort(l.addr) }

type servedConn struct {
	net.Conn
	remote netip.AddrPort
	reset  *atomic.Bool
}

func (c *servedConn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(c.remote) }

func (c *servedConn) SetLinger(sec int) error { c.reset.Store(sec == 0); return nil }

type dialedConn struct {
	net.Conn
	reset  *atomic.Bool
	buffer chan []byte
	closed chan struct{}
	close  func()
}

// Write doesn't wait for a reader, as a socket's buffer doesn't: a busy server
// answers without reading the request.
func (c *dialedConn) Write(b []byte) (int, error) {
	select {
	case c.buffer <- slices.Clone(b):
		return len(b), nil
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *dialedConn) send() {
	for {
		select {
		case b := <-c.buffer:
			if _, err := c.Conn.Write(b); err != nil {
				c.close() // the server's end is gone
				return
			}
		case <-c.closed:
			return
		}
	}
}

func (c *dialedConn) Close() error { c.close(); return c.Conn.Close() }

func (c *dialedConn) Read(b []byte) (int, error) {
	k, err := c.Conn.Read(b)
	if errors.Is(err, io.EOF) && c.reset.Load() {
		err = syscall.ECONNRESET
	}
	return k, err
}
