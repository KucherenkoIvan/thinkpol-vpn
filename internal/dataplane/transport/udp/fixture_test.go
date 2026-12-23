package udp

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
)

const (
	wait  = 5 * time.Second
	quiet = 300 * time.Millisecond
)

// clock is a test clock: real time moved by an offset.
type clock struct {
	mu      sync.Mutex
	off     time.Duration
	stepped time.Duration // the part of off that step made
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.off)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.off += d
	c.mu.Unlock()
}

// step moves the wall clock alone, as an NTP sync does: advance moves the
// monotonic reading of now's times too, so elapsed takes the steps back
// out. Transport.elapsed set to it holds for receivers started before the
// first step.
func (c *clock) step(d time.Duration) {
	c.mu.Lock()
	c.off += d
	c.stepped += d
	c.mu.Unlock()
}

func (c *clock) elapsed(start, now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Sub(start) - c.stepped
}

// tap is a man in the middle on loopback for one dialer at a time: it
// forwards datagrams between the dialer and a listener, records them as a
// censor's capture would, and can hold datagrams back, inject them later,
// and change its address toward the listener (NAT rebinding, or an
// attacker's own address).
type tap struct {
	t        *testing.T
	listen   func() net.PacketConn
	front    net.PacketConn
	listener net.Addr

	mu       sync.Mutex
	client   net.Addr
	back     net.PacketConn
	holding  bool
	held     [][]byte
	up, down [][]byte // captured, dialer to listener and back
}

// newTap's sockets come from listen.
func newTap(t *testing.T, listener net.Addr, listen func() net.PacketConn) *tap {
	front := listen()
	tp := &tap{t: t, listen: listen, front: front, listener: listener}
	t.Cleanup(func() { _ = front.Close() })
	tp.rebind()
	go func() {
		buf := make([]byte, 65536)
		for {
			n, from, err := front.ReadFrom(buf)
			if err != nil {
				return
			}
			d := bytes.Clone(buf[:n])
			tp.mu.Lock()
			tp.client = from
			tp.up = append(tp.up, d)
			back, holding := tp.back, tp.holding
			if holding {
				tp.held = append(tp.held, d)
			}
			tp.mu.Unlock()
			if !holding {
				_, _ = back.WriteTo(d, listener)
			}
		}
	}()
	return tp
}

// loopbackLike is a loopback address of the same family as a.
func loopbackLike(a net.Addr) string {
	if ua, ok := a.(*net.UDPAddr); ok && ua.IP.To4() == nil {
		return "[::1]:0"
	}
	return "127.0.0.1:0"
}

// rebind moves the tap to a new source port toward the listener.
func (tp *tap) rebind() {
	back := tp.listen()
	tp.t.Cleanup(func() { _ = back.Close() })
	tp.mu.Lock()
	tp.back = back
	tp.mu.Unlock()
	go func() {
		buf := make([]byte, 65536)
		for {
			n, _, err := back.ReadFrom(buf)
			if err != nil {
				return
			}
			d := bytes.Clone(buf[:n])
			tp.mu.Lock()
			tp.down = append(tp.down, d)
			client := tp.client
			tp.mu.Unlock()
			_, _ = tp.front.WriteTo(d, client)
		}
	}()
}

func (tp *tap) addr() string { return tp.front.LocalAddr().String() }

// hold starts or stops holding back what dialers send; held returns it.
func (tp *tap) hold(on bool) {
	tp.mu.Lock()
	tp.holding = on
	tp.mu.Unlock()
}

// takeHeld returns the n datagrams held back.
func (tp *tap) takeHeld(n int) [][]byte {
	tp.t.Helper()
	synctest.Wait()
	tp.mu.Lock()
	defer tp.mu.Unlock()
	held := tp.held
	if len(held) != n {
		tp.t.Fatalf("%d datagrams held back, want %d", len(held), n)
	}
	tp.held = nil
	return held
}

// inject sends d to the listener from the tap's current address.
func (tp *tap) inject(d []byte) {
	tp.mu.Lock()
	back := tp.back
	tp.mu.Unlock()
	if _, err := back.WriteTo(d, tp.listener); err != nil {
		tp.t.Fatal(err)
	}
}

// injectDown sends d to the dialer from the tap's front address, the
// listener's, as a datagram the listener sent would arrive.
func (tp *tap) injectDown(d []byte) {
	tp.mu.Lock()
	client := tp.client
	tp.mu.Unlock()
	if client == nil {
		tp.t.Fatal("no dialer has sent through the tap yet")
	}
	if _, err := tp.front.WriteTo(d, client); err != nil {
		tp.t.Fatal(err)
	}
}

func (tp *tap) captured() (up, down [][]byte) {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return append([][]byte(nil), tp.up...), append([][]byte(nil), tp.down...)
}

// fixture is a listener, and a tap in front of it, on a loopback in memory.
type fixture struct {
	t        *testing.T
	net      loopback
	clock    *clock
	tr       *Transport
	peer     transporttest.Peer
	table    *transport.PeerTable
	camo     *transporttest.Recorder
	listener *Listener
	tap      *tap
}

func newFixture(t *testing.T) *fixture {
	c := &clock{}
	f := &fixture{
		t: t, clock: c, tr: New(Options{Now: c.now}),
		peer: transporttest.SymmetricPeer(), camo: &transporttest.Recorder{},
	}
	f.table = transport.NewPeerTable(f.peer.PeerLink)
	f.listen("")
	f.tap = newTap(t, f.listener.Addr(), func() net.PacketConn { return f.net.listen("") })
	return f
}

func (f *fixture) listen(address string) {
	f.t.Helper()
	l := newListener(f.tr, f.net.listen(address), f.table, f.camo, startedAt(f.tr))
	f.t.Cleanup(func() { _ = l.Close() })
	f.listener = l
}

// restart closes the listener and starts another on the same address.
func (f *fixture) restart() {
	f.t.Helper()
	addr := f.listener.Addr().String()
	_ = f.listener.Close()
	f.listen(addr)
}

func (f *fixture) dialWith(tr *Transport) transport.Link {
	c := f.net.dial(f.tap.addr())
	l := tr.dialOn(c, c, transport.DialConfig{Credential: f.peer.Credential, Shaping: f.peer.Shaping})
	f.t.Cleanup(func() { _ = l.Close() })
	return l
}

func (f *fixture) dial() transport.Link { return f.dialWith(f.tr) }

func (f *fixture) accept() transport.Link {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	l, _, err := f.listener.Accept(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = l.Close() })
	return l
}

func (f *fixture) expectNoAccept() {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), quiet)
	defer cancel()
	if _, id, err := f.listener.Accept(ctx); err == nil {
		f.t.Fatalf("accepted a link from %s that should not exist", id)
	} else if err != context.DeadlineExceeded {
		f.t.Fatalf("the listener died: %v", err)
	}
}

// reads collects what a link delivers until it is closed.
func reads(l transport.Link) <-chan []byte {
	ch := make(chan []byte, 4096)
	go func() {
		defer close(ch)
		buf := make([]byte, transport.MaxPacketSize)
		for {
			n, err := l.ReadPacket(buf)
			if err != nil {
				return
			}
			ch <- bytes.Clone(buf[:n])
		}
	}()
	return ch
}

func expectPacket(t *testing.T, ch <-chan []byte, want []byte) {
	t.Helper()
	select {
	case got := <-ch:
		if !bytes.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	case <-time.After(wait):
		t.Fatalf("%q never arrived", want)
	}
}

func expectNoPacket(t *testing.T, ch <-chan []byte) {
	t.Helper()
	select {
	case got, ok := <-ch:
		if ok {
			t.Fatalf("got %q, which should not arrive", got)
		}
	case <-time.After(quiet):
	}
}

// happened checks cond once everything in the bubble is idle.
func happened(t *testing.T, what string, cond func() bool) {
	t.Helper()
	synctest.Wait()
	if !cond() {
		t.Fatalf("%s: never happened", what)
	}
}

func write(t *testing.T, l transport.Link, p string) {
	t.Helper()
	if err := l.WritePacket([]byte(p)); err != nil {
		t.Fatal(err)
	}
}
