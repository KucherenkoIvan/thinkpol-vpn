package blobs

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// testNet is the overlay in memory, so that the services on it run in a
// synctest bubble. A server sees a dialer's overlay address as the
// connection's remote end, as it would through the tunnel.
type testNet struct {
	mu        sync.Mutex
	listeners map[netip.AddrPort]*overlayListener
}

func newTestNet() *testNet { return &testNet{listeners: map[netip.AddrPort]*overlayListener{}} }

func (n *testNet) listen(addr netip.AddrPort) (net.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listeners[addr] != nil {
		return nil, syscall.EADDRINUSE
	}
	l := &overlayListener{addr: addr, conns: make(chan net.Conn), closed: make(chan struct{})}
	l.close = sync.OnceFunc(func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.listeners, addr)
		close(l.closed)
	})
	n.listeners[addr] = l
	return l, nil
}

func (n *testNet) listener(addr netip.AddrPort) *overlayListener {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.listeners[addr]
}

// dial from no local address is a dial from outside the overlay.
func (n *testNet) dial(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
	l := n.listener(remote)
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
		return &dialedConn{Conn: client, reset: reset}, nil
	case <-l.closed:
		return nil, syscall.ECONNREFUSED
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fake makes a raw server at addr that handles each connection with h.
func (n *testNet) fake(t *testing.T, addr netip.AddrPort, h func(c net.Conn)) {
	t.Helper()
	l, err := n.listen(addr)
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

type overlayListener struct {
	addr   netip.AddrPort
	conns  chan net.Conn
	closed chan struct{}
	close  func()
}

func (l *overlayListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *overlayListener) Close() error   { l.close(); return nil }
func (l *overlayListener) Addr() net.Addr { return net.TCPAddrFromAddrPort(l.addr) }

type servedConn struct {
	net.Conn
	remote netip.AddrPort
	reset  *atomic.Bool
}

func (c *servedConn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(c.remote) }

func (c *servedConn) SetLinger(sec int) error { c.reset.Store(sec == 0); return nil }

type dialedConn struct {
	net.Conn
	reset *atomic.Bool
}

func (c *dialedConn) Read(b []byte) (int, error) {
	k, err := c.Conn.Read(b)
	if errors.Is(err, io.EOF) && c.reset.Load() {
		err = syscall.ECONNRESET
	}
	return k, err
}
