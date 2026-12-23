package udp

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// loopback is a UDP network in memory, for a synctest bubble: a datagram is in
// its receiver's queue when the write returns, and none is lost. The
// conformance suite runs on real sockets.
type loopback struct {
	mu    sync.Mutex
	conns map[string]*memConn
	port  int
}

// memConn is a socket on a loopback, for the transport (transport.BatchConn)
// and for a test's man in the middle (net.PacketConn). A dialed one is
// connected to remote and stands for a net.Conn too.
type memConn struct {
	net.Conn // nil: no Read or Write
	lo       *loopback
	addr     *net.UDPAddr
	remote   net.Addr

	mu     sync.Mutex
	queue  []transport.Datagram
	closed bool
	wake   chan struct{}
}

// listen opens a socket on address, or on a new port for "".
func (lo *loopback) listen(address string) *memConn {
	lo.mu.Lock()
	defer lo.mu.Unlock()
	if address == "" {
		lo.port++
		address = (&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: lo.port}).String()
	}
	addr, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		panic(err)
	}
	if lo.conns[address] != nil {
		panic(address + " is taken")
	}
	c := &memConn{lo: lo, addr: addr, wake: make(chan struct{}, 1)}
	if lo.conns == nil {
		lo.conns = map[string]*memConn{}
	}
	lo.conns[address] = c
	return c
}

func (lo *loopback) dial(address string) *memConn {
	remote, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		panic(err)
	}
	c := lo.listen("")
	c.remote = remote
	return c
}

func (c *memConn) WriteBatch(ds [][]byte, to net.Addr) error {
	if to == nil {
		to = c.remote
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return net.ErrClosed
	}
	c.lo.mu.Lock()
	r := c.lo.conns[to.String()]
	c.lo.mu.Unlock()
	if r == nil {
		return nil // to a closed port
	}
	r.mu.Lock()
	for _, d := range ds {
		r.queue = append(r.queue, transport.Datagram{B: bytes.Clone(d), From: c.addr})
	}
	r.mu.Unlock()
	r.signal()
	return nil
}

func (c *memConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *memConn) take(atMost int) ([]transport.Datagram, error) {
	for {
		c.mu.Lock()
		n := min(len(c.queue), atMost)
		ds, closed := c.queue[:n:n], c.closed
		c.queue = c.queue[n:]
		c.mu.Unlock()
		if closed {
			c.signal() // for another reader
			return nil, net.ErrClosed
		}
		if n > 0 {
			return ds, nil
		}
		<-c.wake
	}
}

func (c *memConn) ReadBatch() ([]transport.Datagram, error) { return c.take(maxBatch) }

func (c *memConn) ReadFrom(p []byte) (int, net.Addr, error) {
	ds, err := c.take(1)
	if err != nil {
		return 0, nil, err
	}
	return copy(p, ds[0].B), ds[0].From, nil
}

func (c *memConn) WriteTo(p []byte, to net.Addr) (int, error) {
	return len(p), c.WriteBatch([][]byte{p}, to)
}

func (c *memConn) Close() error {
	c.lo.mu.Lock()
	if c.lo.conns[c.addr.String()] == c {
		delete(c.lo.conns, c.addr.String())
	}
	c.lo.mu.Unlock()
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.signal()
	return nil
}

func (c *memConn) LocalAddr() net.Addr              { return c.addr }
func (c *memConn) RemoteAddr() net.Addr             { return c.remote }
func (c *memConn) SetDeadline(time.Time) error      { return nil }
func (c *memConn) SetReadDeadline(time.Time) error  { return nil }
func (c *memConn) SetWriteDeadline(time.Time) error { return nil }

// listenUDP is a real socket on the loopback interface.
func listenUDP(t *testing.T, address string) net.PacketConn {
	pc, err := net.ListenPacket("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	return pc
}
