// Package transporttest is the conformance suite every transport passes. An
// adapter's test calls Run with a Harness, once without shaping and once per
// kind of shaping it implements; adapter-specific behaviour (wire format, what
// shaping looks like on it, probes, clocks) is tested next to the adapter.
package transporttest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// wait bounds anything that must happen; quiet is how long something
	// that must not happen is given to happen anyway.
	wait  = 5 * time.Second
	quiet = 300 * time.Millisecond
)

type Harness struct {
	// Listen returns the listener with the endpoint dialers use. address is ""
	// for a fresh endpoint, or the Address of one whose listener the suite
	// closed (a restart). The suite closes the listener.
	Listen func(t *testing.T, address string, peers transport.Peers, camouflage transport.Camouflage) (transport.Listener, Endpoint)
	Dialer transport.Dialer
	// Credentials, if set, makes a dialer's credential and the listener's
	// verifier for it; otherwise both are the same random 32-byte secret.
	Credentials func() (credential, verifier []byte)
	// Interpose, if set, puts a man in the middle in front of address. It
	// returns the address to dial instead, and replay, which sends the listener
	// again everything dialers sent through it so far. Transports with a wire
	// set it.
	Interpose func(t *testing.T, address string) (front string, replay func())
	Shaping   transport.Shaping
	// Refused are shapings the adapter can't honour. Invalid shapings are
	// always tried.
	Refused []transport.Shaping
	// Transport, if set, is the adapter: the suite checks its CheckEndpoint,
	// CheckInbound and Overhead too.
	Transport transport.Transport
	// KeepsTwo says the listener keeps a credential's two newest links. A
	// transport that reports links degraded must: a fresh one is dialed beside
	// the old.
	KeepsTwo bool
	// HidesStrangers says the transport deals with strangers itself: they never
	// reach core's camouflage.
	HidesStrangers bool
	// Refuse, if set, has the transport refuse to have the Dialer's links suspended
	// (transport.Suspender), or agree. What a link carries later comes behind that word.
	Refuse func(refuse bool)
	// InMemory: nothing the transport waits for is outside the process, so each
	// test runs in a synctest bubble, on a fake clock.
	InMemory bool
}

type Endpoint struct {
	Address  string
	Settings []byte // the transport's dial settings
}

func Run(t *testing.T, h Harness) {
	tests := []struct {
		name string
		run  func(*testing.T, Harness)
	}{
		{"Delivery", testDelivery},
		{"PacketSizes", testPacketSizes},
		{"PacketSizeLimits", testPacketSizeLimits},
		{"ShortReadBuffer", testShortReadBuffer},
		{"BadCredential", testBadCredential},
		{"DialDeadline", testDialDeadline},
		{"ConcurrentWrites", testConcurrentWrites},
		{"Redial", testRedial},
		{"Replay", testReplay},
		{"TableChangeKeepsLinks", testTableChangeKeepsLinks},
		{"Revoked", testRevoked},
		{"RevocationRacingDial", testRevocationRacingDial},
		{"CloseLink", testCloseLink},
		{"Suspension", testSuspension},
		{"WriteUnblocksOnClose", testWriteUnblocksOnClose},
		{"CloseListener", testCloseListener},
		{"ListenerRestart", testListenerRestart},
		{"AcceptContext", testAcceptContext},
		{"ControlPackets", testControlPackets},
		{"Batches", testBatches},
		{"ShapingOnlyTheDialers", testShapingOnlyTheDialers},
		{"ShapingOnlyTheListeners", testShapingOnlyTheListeners},
		{"ShapingChange", testShapingChange},
		{"ShapingRefused", testShapingRefused},
		{"Overhead", testOverhead},
	}
	run := func(name string, parallel bool, test func(*testing.T, Harness)) {
		t.Run(name, func(t *testing.T) {
			if h.InMemory {
				synctest.Test(t, func(t *testing.T) { test(t, h) })
				return
			}
			if parallel {
				t.Parallel()
			}
			test(t, h)
		})
	}
	// One counts the process's goroutines, the other the packets lost, which a
	// socket's buffer may under load.
	run("CloseRacesLeakNothing", false, testCloseRacesLeakNothing)
	run("ManyConcurrentLinks", false, testManyConcurrentLinks)
	for _, tc := range tests {
		run(tc.name, true, tc.run)
	}
}

type Peer struct {
	transport.PeerLink
	Credential []byte
}

func RandomIdentity() transport.Identity {
	var id transport.Identity
	_, _ = rand.Read(id.Space[:])
	_, _ = rand.Read(id.Node[:])
	return id
}

// SymmetricPeer's credential and verifier are the same random 32-byte secret.
func SymmetricPeer() Peer {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	return Peer{PeerLink: transport.PeerLink{Peer: RandomIdentity(), Verifier: secret}, Credential: secret}
}

func (h Harness) peer() Peer {
	p := SymmetricPeer()
	if h.Credentials != nil {
		cred, verifier := h.Credentials()
		p = Peer{PeerLink: transport.PeerLink{Peer: RandomIdentity(), Verifier: verifier}, Credential: cred}
	}
	p.Shaping = h.Shaping
	return p
}

func links(peers ...Peer) []transport.PeerLink {
	out := make([]transport.PeerLink, len(peers))
	for i, p := range peers {
		out[i] = p.PeerLink
	}
	return out
}

// Recorder is a camouflage that counts what reaches it.
type Recorder struct {
	mu    sync.Mutex
	calls int64
	more  chan struct{} // closed by the next call; nil if nobody waits
}

func (r *Recorder) called() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.more != nil {
		close(r.more)
		r.more = nil
	}
}

func (r *Recorder) Datagram([]byte, net.Addr) { r.called() }

func (r *Recorder) Stream(conn net.Conn, _ []byte) {
	r.called()
	_ = conn.Close()
}

func (r *Recorder) Calls() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// Await waits for the n-th call.
func (r *Recorder) Await(t testing.TB, n int64) {
	t.Helper()
	deadline := time.After(wait)
	for {
		r.mu.Lock()
		if r.calls >= n {
			r.mu.Unlock()
			return
		}
		if r.more == nil {
			r.more = make(chan struct{})
		}
		calls, more := r.calls, r.more
		r.mu.Unlock()
		select {
		case <-more:
		case <-deadline:
			t.Fatalf("%d calls reached the camouflage, want %d", calls, n)
		}
	}
}

type env struct {
	t        *testing.T
	h        Harness
	table    *transport.PeerTable
	camo     *Recorder
	listener transport.Listener
	endpoint Endpoint // where the listener is
	dialTo   string   // where dialers go: the endpoint, or a man in the middle
}

func newEnv(t *testing.T, h Harness, peers ...Peer) *env {
	e := &env{t: t, h: h, table: transport.NewPeerTable(links(peers...)...), camo: &Recorder{}}
	e.listen("")
	e.dialTo = e.endpoint.Address
	return e
}

func (e *env) dialConfig(p Peer) transport.DialConfig {
	return transport.DialConfig{Credential: p.Credential, Settings: e.endpoint.Settings, Shaping: e.h.Shaping}
}

func (e *env) listen(address string) {
	e.listener, e.endpoint = e.h.Listen(e.t, address, e.table, e.camo)
	l := e.listener
	e.t.Cleanup(func() { _ = l.Close() })
}

func (e *env) restart() {
	e.t.Helper()
	if err := e.listener.Close(); err != nil {
		e.t.Fatalf("close: %v", err)
	}
	e.listen(e.endpoint.Address)
}

func (e *env) dial(pl Peer) *link {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	l, err := e.h.Dialer.Dial(ctx, e.dialTo, e.dialConfig(pl))
	if err != nil {
		e.t.Fatalf("dial %s: %v", pl.Peer, err)
	}
	return watch(e.t, l)
}

func (e *env) accept() (*link, transport.Identity) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	l, id, err := e.listener.Accept(ctx)
	if err != nil {
		e.t.Fatalf("accept: %v", err)
	}
	return watch(e.t, l), id
}

func (e *env) expectNoAccept() {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), quiet)
	defer cancel()
	l, id, err := e.listener.Accept(ctx)
	switch {
	case err == nil:
		_ = l.Close()
		e.t.Fatalf("accepted a link from %s that should not exist", id)
	case !errors.Is(err, context.DeadlineExceeded):
		e.t.Fatalf("the listener died: %v", err)
	}
}

func (e *env) connect(pl Peer) (client, server *link) {
	e.t.Helper()
	client = e.dial(pl)
	client.write([]byte("hello"))
	server, id := e.accept()
	if id != pl.Peer {
		e.t.Fatalf("accepted identity %s, want %s", id, pl.Peer)
	}
	server.expect([]byte("hello"))
	return client, server
}

// connectNew is connect for a peer that a change has just added. A transport's
// program gets the new table a moment after the witness's link closed, and hangs up
// on the peer until then: dial again.
func (e *env) connectNew(pl Peer) (client, server *link) {
	e.t.Helper()
	deadline := time.Now().Add(wait)
	for {
		client = e.dial(pl)
		_ = client.WritePacket([]byte("hello"))
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		go func() {
			select {
			case <-client.err:
				cancel()
			case <-ctx.Done():
			}
		}()
		l, id, err := e.listener.Accept(ctx)
		cancel()
		if errors.Is(err, context.Canceled) {
			continue
		}
		if err != nil || id != pl.Peer {
			e.t.Fatalf("accept: %s, %v, want %s", id, err, pl.Peer)
		}
		server = watch(e.t, l)
		server.expect([]byte("hello"))
		return client, server
	}
}

// change replaces the table and waits until the listener has taken it. Listeners
// may do that in the background, but they close a removed peer's link:
// witness's, connected until then.
func (e *env) change(witness Peer, peers ...Peer) {
	e.t.Helper()
	_, server := e.connect(witness)
	e.table.Set(links(peers...))
	server.expectClosed(transport.ErrRevoked)
}

// link reads its packets in the background, so tests can wait on them with
// timeouts.
type link struct {
	t testing.TB
	transport.Link
	packets chan []byte
	err     chan error
}

func watch(t testing.TB, l transport.Link) *link {
	w := &link{t: t, Link: l, packets: make(chan []byte, 1024), err: make(chan error, 1)}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		buf := make([]byte, transport.MaxPacketSize)
		for {
			n, err := l.ReadPacket(buf)
			if err != nil {
				w.err <- err
				return
			}
			w.packets <- bytes.Clone(buf[:n])
		}
	}()
	return w
}

func (l *link) write(p []byte) {
	l.t.Helper()
	if err := l.WritePacket(p); err != nil {
		l.t.Fatalf("write %d bytes: %v", len(p), err)
	}
}

// receive, unlike the methods that fail the test, is safe to call from any
// goroutine.
func (l *link) receive() ([]byte, error) {
	select {
	case p := <-l.packets:
		return p, nil
	case err := <-l.err:
		return nil, fmt.Errorf("read: %w", err)
	case <-time.After(wait):
		return nil, fmt.Errorf("no packet within %v", wait)
	}
}

func (l *link) receiveEqual(want []byte) error {
	got, err := l.receive()
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("got a %d-byte packet, want %d bytes starting %q", len(got), len(want), want[:min(len(want), 16)])
	}
	return nil
}

func (l *link) next() []byte {
	l.t.Helper()
	p, err := l.receive()
	if err != nil {
		l.t.Fatal(err)
	}
	return p
}

func (l *link) expect(want []byte) {
	l.t.Helper()
	if err := l.receiveEqual(want); err != nil {
		l.t.Fatal(err)
	}
}

func (l *link) expectNothing() {
	l.t.Helper()
	select {
	case p := <-l.packets:
		l.t.Fatalf("got a %d-byte packet that should not arrive", len(p))
	case <-time.After(quiet):
	}
}

func (l *link) expectClosed(reason error) {
	l.t.Helper()
	select {
	case err := <-l.err:
		if !errors.Is(err, net.ErrClosed) {
			l.t.Fatalf("read error %v, want net.ErrClosed", err)
		}
		if reason != nil && !errors.Is(err, reason) {
			l.t.Fatalf("read error %v, want %v", err, reason)
		}
	case <-time.After(wait):
		l.t.Fatalf("link still open after %v", wait)
	}
}

// closedWithin leaves the link's error for expectClosed.
func (l *link) closedWithin(d time.Duration) bool {
	select {
	case err := <-l.err:
		l.err <- err
		return true
	case <-time.After(d):
		return false
	}
}

func randomPacket(size int) []byte {
	p := make([]byte, size)
	_, _ = rand.Read(p)
	return p
}

func testDelivery(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	server.write([]byte("hello back"))
	client.expect([]byte("hello back"))
	for i := range 10 {
		p := []byte(fmt.Sprintf("ping %d", i))
		client.write(p)
		server.expect(p)
		server.write(p)
		client.expect(p)
	}
	for name, a := range map[string]net.Addr{
		"listener": e.listener.Addr(), "client local": client.LocalAddr(), "client remote": client.RemoteAddr(),
		"server local": server.LocalAddr(), "server remote": server.RemoteAddr(),
	} {
		if a == nil || a.String() == "" {
			t.Errorf("%s address is empty", name)
		}
	}
}

func testPacketSizes(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	max := transport.MaxPacketSize
	for _, size := range []int{1, 2, 3, 15, 16, 17, 64, 255, 256, 1280, 1420, 1500, 4096, max - 1, max} {
		up, down := randomPacket(size), randomPacket(size)
		client.write(up)
		server.expect(up)
		server.write(down)
		client.expect(down)
	}
}

func testPacketSizeLimits(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	for name, l := range map[string]*link{"client": client, "server": server} {
		for _, size := range []int{0, transport.MaxPacketSize + 1} {
			if err := l.WritePacket(make([]byte, size)); !errors.Is(err, transport.ErrPacketSize) {
				t.Errorf("%s: writing %d bytes: %v, want ErrPacketSize", name, size, err)
			}
		}
	}
	client.write([]byte("still fine"))
	server.expect([]byte("still fine"))
}

func testShortReadBuffer(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client := e.dial(pl)
	client.write(randomPacket(100))
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	server, _, err := e.listener.Accept(ctx)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	read := func(buf []byte) (int, error) {
		type result struct {
			n   int
			err error
		}
		done := make(chan result, 1)
		go func() { n, err := server.ReadPacket(buf); done <- result{n, err} }()
		select {
		case r := <-done:
			return r.n, r.err
		case <-time.After(wait):
			t.Fatalf("no packet within %v", wait)
			return 0, nil
		}
	}
	if _, err := read(make([]byte, 10)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("reading 100 bytes into 10: %v, want io.ErrShortBuffer", err)
	}
	want := randomPacket(100)
	client.write(want)
	buf := make([]byte, transport.MaxPacketSize)
	n, err := read(buf)
	if err != nil || !bytes.Equal(buf[:n], want) {
		t.Fatalf("after a short read: %d bytes, %v", n, err)
	}
}

func testBadCredential(t *testing.T, h Harness) {
	good := h.peer()
	e := newEnv(t, h, good)

	// Right identity, wrong secret: what a prober who knows everything but the
	// secret would send.
	bad := h.peer()
	bad.Peer = good.Peer
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	turnedAway := func() {
		if !h.HidesStrangers {
			e.camo.Await(t, 1)
		}
	}
	if l, err := h.Dialer.Dial(ctx, e.dialTo, e.dialConfig(bad)); err == nil {
		probe := watch(t, l)
		_ = probe.WritePacket([]byte("let me in"))
		turnedAway()
		probe.expectNothing()
	}
	turnedAway()
	e.expectNoAccept()

	client, server := e.connect(good)
	server.write([]byte("still serving"))
	client.expect([]byte("still serving"))
}

// A datagram transport may lose a packet as any network may (a socket buffer
// overflowing while a loaded machine holds its reader up), so a client whose echo is
// late sends the round again; one that loses packets itself still fails (maxLost).
func testManyConcurrentLinks(t *testing.T, h Harness) {
	const links, rounds = 32, 16
	peers := make([]Peer, links)
	for i := range peers {
		peers[i] = h.peer()
	}
	e := newEnv(t, h, peers...)

	// Echo, once the link's identity matches the hello it starts with.
	go func() {
		for range links {
			l, id, err := e.listener.Accept(context.Background())
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = l.Close() }()
				buf := make([]byte, transport.MaxPacketSize)
				n, err := l.ReadPacket(buf)
				if err != nil {
					return
				}
				var i int
				if _, err := fmt.Sscanf(string(buf[:n]), "hello %d", &i); err != nil || i < 0 || i >= links || peers[i].Peer != id {
					t.Errorf("link accepted as %s said %q", id, buf[:n])
					return
				}
				_ = l.WritePacket(buf[:n])
				for {
					n, err := l.ReadPacket(buf)
					if err != nil {
						return
					}
					_ = l.WritePacket(buf[:n])
				}
			}()
		}
	}()

	var wg sync.WaitGroup
	var sent, lost atomic.Int64
	for i, pl := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, l, err := pingPong(e, pl, i, rounds)
			sent.Add(int64(s))
			lost.Add(int64(l))
			if err != nil {
				t.Errorf("link %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if n, of := lost.Load(), sent.Load(); n > maxLost {
		t.Errorf("%d of %d packets never came back", n, of)
	} else if n > 0 || of > links*(rounds+1) {
		t.Logf("%d packets sent for %d rounds, %d never came back", of, links*(rounds+1), n)
	}
}

const resendAfter = time.Second

// maxLost allows, of testManyConcurrentLinks' 544 or more round trips, the odd datagram
// a loaded machine's socket buffer drops. An absolute bound, not a share, so a transport
// losing even 1% per direction (about 11 round trips) fails.
const maxLost = 3

// pingPong is one client of testManyConcurrentLinks. A round's resend is a new packet of
// the same size, so each echo says which one came back.
func pingPong(e *env, pl Peer, i, rounds int) (sent, lost int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	l, err := e.h.Dialer.Dial(ctx, e.dialTo, e.dialConfig(pl))
	if err != nil {
		return 0, 0, err
	}
	client := watch(e.t, l)
	outstanding := map[string]int{} // sent, not yet echoed
	exchange := func(packet func() []byte) error {
		deadline := time.After(wait)
		round := map[string]bool{}
		for {
			p := packet()
			if err := client.WritePacket(p); err != nil {
				return err
			}
			sent++
			outstanding[string(p)]++
			round[string(p)] = true
			resend := time.After(resendAfter)
		echoes:
			for {
				select {
				case got := <-client.packets:
					if outstanding[string(got)] == 0 {
						return fmt.Errorf("got a %d-byte packet nobody sent", len(got))
					}
					outstanding[string(got)]--
					if round[string(got)] {
						return nil
					}
				case err := <-client.err:
					return fmt.Errorf("read: %w", err)
				case <-resend:
					break echoes
				case <-deadline:
					return fmt.Errorf("no echo within %v", wait)
				}
			}
		}
	}
	defer func() {
		// Late echoes of resent rounds still count as delivered.
		drain := time.After(quiet)
		for err == nil {
			n := 0
			for _, c := range outstanding {
				n += c
			}
			if n == 0 {
				break
			}
			select {
			case got := <-client.packets:
				if outstanding[string(got)] == 0 {
					err = fmt.Errorf("got a %d-byte packet nobody sent", len(got))
				}
				outstanding[string(got)]--
			case <-drain:
				lost = n
				return
			}
		}
	}()
	hello := []byte(fmt.Sprintf("hello %d", i))
	if err := exchange(func() []byte { return hello }); err != nil {
		return sent, 0, err
	}
	for r := range rounds {
		size := 1 + (i*rounds+r)*37%1500
		err := exchange(func() []byte {
			p := randomPacket(size)
			copy(p, fmt.Sprintf("%d/%d", i, r))
			return p
		})
		if err != nil {
			return sent, 0, fmt.Errorf("round %d: %w", r, err)
		}
	}
	return sent, 0, nil
}

func testConcurrentWrites(t *testing.T, h Harness) {
	const writers, each = 4, 16
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	for _, dir := range []struct {
		name     string
		from, to *link
	}{{"dialer to listener", client, server}, {"listener to dialer", server, client}} {
		var wg sync.WaitGroup
		for w := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range each {
					if err := dir.from.WritePacket([]byte(fmt.Sprintf("%d-%d", w, i))); err != nil {
						t.Errorf("%s: write: %v", dir.name, err)
					}
				}
			}()
		}
		wg.Wait()
		seen := make(map[string]bool)
		for range writers * each {
			p := string(dir.to.next())
			if seen[p] {
				t.Fatalf("%s: %q delivered twice", dir.name, p)
			}
			seen[p] = true
		}
	}
}

func testRedial(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	_, oldServer := e.connect(pl)
	client := e.dial(pl)
	client.write([]byte("redialed"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type acceptResult struct {
		l   transport.Link
		id  transport.Identity
		err error
	}
	accepted := make(chan acceptResult, 1)
	go func() {
		l, id, err := e.listener.Accept(ctx)
		accepted <- acceptResult{l, id, err}
	}()
	// Either the old link carries on, following the dialer, or a new one is
	// accepted: the old one then closes superseded, or stays open beside it (so
	// a dialer can move make before break) until a third dial supersedes it.
	var server *link
	select {
	case p := <-oldServer.packets:
		if !bytes.Equal(p, []byte("redialed")) {
			t.Fatalf("old link got %q", p)
		}
		server = oldServer
		cancel()
		if r := <-accepted; r.err == nil {
			t.Fatalf("a second link from %s while the first carries on", r.id)
		}
	case r := <-accepted:
		if r.err != nil || r.id != pl.Peer {
			t.Fatalf("accept after redial: %s, %v", r.id, r.err)
		}
		server = watch(t, r.l)
		server.expect([]byte("redialed"))
		if oldServer.closedWithin(quiet) {
			if h.KeepsTwo {
				t.Fatal("the redial superseded the link before it; the listener keeps a credential's two newest")
			}
			oldServer.expectClosed(transport.ErrSuperseded)
			break
		}
		third := e.dial(pl)
		third.write([]byte("third"))
		thirdServer, id := e.accept()
		if id != pl.Peer {
			t.Fatalf("accepted identity %s, want %s", id, pl.Peer)
		}
		thirdServer.expect([]byte("third"))
		oldServer.expectClosed(transport.ErrSuperseded)
		client.write([]byte("still open"))
		server.expect([]byte("still open"))
	case <-time.After(wait):
		t.Fatal("the redialed link delivered nothing")
	}
	server.write([]byte("reply"))
	client.expect([]byte("reply"))
	e.expectNoAccept()
}

func testReplay(t *testing.T, h Harness) {
	if h.Interpose == nil {
		t.Skip("the transport has no wire to replay")
	}
	pl := h.peer()
	e := newEnv(t, h, pl)
	var replay func()
	e.dialTo, replay = h.Interpose(t, e.endpoint.Address)
	client, server := e.connect(pl)
	for i := range 5 {
		p := []byte(fmt.Sprintf("packet %d", i))
		client.write(p)
		server.expect(p)
	}
	replay()
	server.expectNothing()
	e.expectNoAccept()
	client.write([]byte("after the replay"))
	server.expect([]byte("after the replay"))
}

func testRevoked(t *testing.T, h Harness) {
	revoked, kept := h.peer(), h.peer()
	e := newEnv(t, h, revoked, kept)
	revokedClient, revokedServer := e.connect(revoked)
	keptClient, keptServer := e.connect(kept)

	e.table.Set(links(kept))
	revokedServer.expectClosed(transport.ErrRevoked)
	_ = revokedClient.WritePacket([]byte("still here?"))
	e.expectNoAccept()
	keptClient.write([]byte("kept"))
	keptServer.expect([]byte("kept"))

	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if l, err := h.Dialer.Dial(ctx, e.dialTo, e.dialConfig(revoked)); err == nil {
		_ = watch(t, l).WritePacket([]byte("again"))
	}
	e.expectNoAccept()
}

func testCloseLink(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	for name, l := range map[string]*link{"client": client, "server": server} {
		if err := l.Close(); err != nil {
			t.Errorf("%s: close: %v", name, err)
		}
		l.expectClosed(nil)
		if err := l.WritePacket([]byte("x")); !errors.Is(err, net.ErrClosed) {
			t.Errorf("%s: write after close: %v, want net.ErrClosed", name, err)
		}
		if _, err := l.ReadPacket(make([]byte, transport.MaxPacketSize)); !errors.Is(err, net.ErrClosed) {
			t.Errorf("%s: read after close: %v, want net.ErrClosed", name, err)
		}
		if err := l.Close(); err != nil {
			t.Errorf("%s: second close: %v", name, err)
		}
	}
}

// testSuspension: a link that can't be suspended goes on as it is; one that is suspended
// closes at both ends behind what it carried, and the same credential dials the next.
func testSuspension(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	near, ok := client.Link.(transport.Suspender)
	if !ok {
		t.Skip("the transport always agrees, and knows of no suspension")
	}
	if h.Refuse != nil {
		for _, refuse := range []bool{true, false} {
			h.Refuse(refuse)
			for range 2 {
				server.write([]byte("behind the word"))
				client.expect([]byte("behind the word"))
				client.write([]byte("on"))
				server.expect([]byte("on"))
				if near.MaySuspend() == refuse {
					t.Fatalf("it refuses: %v; asked, it says the contrary", refuse)
				}
			}
		}
	}
	if !near.MaySuspend() {
		t.Skip("the transport refuses")
	}
	client.write([]byte("goodbye"))
	near.Suspend()
	server.expect([]byte("goodbye"))
	server.Link.(transport.Suspender).Suspend()
	for name, l := range map[string]*link{"client": client, "server": server} {
		l.expectClosed(nil)
		if err := l.WritePacket([]byte("x")); !errors.Is(err, net.ErrClosed) {
			t.Errorf("%s: write after the suspension: %v, want net.ErrClosed", name, err)
		}
		l.Link.(transport.Suspender).Suspend()
		if err := l.Close(); err != nil {
			t.Errorf("%s: close after the suspension: %v", name, err)
		}
	}
	client, server = e.connect(pl)
	server.write([]byte("back"))
	client.expect([]byte("back"))
}

func testCloseListener(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	_, server := e.connect(pl)
	accepted := make(chan error, 1)
	accepting := make(chan struct{})
	go func() {
		close(accepting)
		_, _, err := e.listener.Accept(context.Background())
		accepted <- err
	}()
	<-accepting
	if h.InMemory {
		synctest.Wait() // for the accept to be pending
	}
	if err := e.listener.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case err := <-accepted:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("pending accept: %v, want net.ErrClosed", err)
		}
	case <-time.After(wait):
		t.Fatalf("pending accept still blocked after close")
	}
	if _, _, err := e.listener.Accept(context.Background()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("accept after close: %v, want net.ErrClosed", err)
	}
	server.expectClosed(nil)
}

func testListenerRestart(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, _ := e.connect(pl)
	e.restart()
	type acceptResult struct {
		l   transport.Link
		id  transport.Identity
		err error
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*wait)
	defer cancel()
	accepted := make(chan acceptResult, 1)
	go func() {
		l, id, err := e.listener.Accept(ctx)
		accepted <- acceptResult{l, id, err}
	}()
	// The dialer's link carries on with the new listener, or reports closed so
	// the layer above redials. A stream link learns that its peer closed only when
	// it reads the close, so a write just before may succeed and be lost: a link
	// that closes instead of delivering is redialed too.
	redial := func(err error) {
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("the dialer's link after the listener restarted: %v", err)
		}
		client = e.dial(pl)
		client.write([]byte("after restart"))
	}
	if err := client.WritePacket([]byte("after restart")); err != nil {
		redial(err)
	}
	var r acceptResult
	select {
	case r = <-accepted:
	case err := <-client.err:
		redial(err)
		r = <-accepted
	}
	if r.err != nil {
		t.Fatalf("accept: %v", r.err)
	}
	if r.id != pl.Peer {
		t.Fatalf("accepted %s, want %s", r.id, pl.Peer)
	}
	server := watch(t, r.l)
	server.expect([]byte("after restart"))
	for i := range 5 {
		p := []byte(fmt.Sprintf("from the new listener %d", i))
		server.write(p)
		client.expect(p)
	}
}

// Each round revokes a peer at another point of its dial. Whatever was accepted
// before the listener took the change (a witness's link closes) is revoked too;
// after it nothing is, though the dialers keep sending to the end.
func testRevocationRacingDial(t *testing.T, h Harness) {
	const rounds = 10
	kept := h.peer()
	witnesses, markers := make([]Peer, rounds), make([]Peer, rounds)
	for i := range rounds {
		witnesses[i], markers[i] = h.peer(), h.peer()
	}
	e := newEnv(t, h, slices.Concat([]Peer{kept}, markers, witnesses)...)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range rounds {
		_, witness := e.connect(witnesses[i])
		pl := h.peer()
		e.table.Set(links(slices.Concat([]Peer{kept, pl}, markers, witnesses[i:])...))
		steps := make(chan struct{}, 4) // the dial begun, a link, two packets
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(steps)
			steps <- struct{}{}
			l, err := h.Dialer.Dial(context.Background(), e.dialTo, e.dialConfig(pl))
			if err != nil {
				return
			}
			defer func() { _ = l.Close() }()
			for {
				select {
				case steps <- struct{}{}:
				default:
				}
				_ = l.WritePacket([]byte("racing"))
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
				}
			}
		}()
		for range i % 5 {
			<-steps
		}
		e.table.Set(links(slices.Concat([]Peer{kept}, markers, witnesses[i+1:])...))
		witness.expectClosed(transport.ErrRevoked)
		e.dial(markers[i]).write([]byte("marker"))
		for {
			l, id := e.accept()
			if id == markers[i].Peer {
				break
			}
			if id != pl.Peer {
				t.Fatalf("accepted %s", id)
			}
			l.expectClosed(transport.ErrRevoked)
		}
	}
	e.expectNoAccept()
	close(stop)
	wg.Wait()
	client, server := e.connect(kept)
	server.write([]byte("kept"))
	client.expect([]byte("kept"))
}

func testCloseRacesLeakNothing(t *testing.T, h Harness) {
	base := settledGoroutines()
	for i := range 10 {
		pl := h.peer()
		e := newEnv(t, h, pl)
		client, server := e.connect(pl)
		var wg sync.WaitGroup
		flooding := make(chan struct{}, 2)
		flood := func(l *link) {
			defer wg.Done()
			for i := range 200 {
				if i == 10 {
					flooding <- struct{}{}
				}
				if l.WritePacket([]byte("flood")) != nil {
					return
				}
			}
		}
		wg.Add(2)
		go flood(client)
		go flood(server)
		closers := []func(){
			func() { _ = server.Close() },
			func() { _ = e.listener.Close() },
			func() { _ = client.Close() },
		}
		<-flooding
		for j := range closers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				closers[(i+j)%3]()
			}()
		}
		wg.Wait()
		server.expectClosed(nil)
		client.expectClosed(nil)
	}
	if h.InMemory {
		return // a goroutine left in the bubble fails the test
	}
	for deadline := time.Now().Add(wait); runtime.NumGoroutine() > base && time.Now().Before(deadline); {
		letGoroutinesEnd()
	}
	if n := runtime.NumGoroutine(); n > base {
		buf := make([]byte, 1<<20)
		t.Fatalf("%d goroutines left over, %d before:\n%s", n, base, buf[:runtime.Stack(buf, true)])
	}
}

// settledGoroutines lets earlier tests' goroutines that are on their way out go.
func settledGoroutines() int {
	n := runtime.NumGoroutine()
	for range 50 {
		letGoroutinesEnd()
		m := runtime.NumGoroutine()
		if m == n {
			return n
		}
		n = m
	}
	return n
}

// letGoroutinesEnd sleeps: nothing says when a goroutine of a real socket's has
// ended.
func letGoroutinesEnd() { time.Sleep(20 * time.Millisecond) } //nolint:forbidigo // see above

func testAcceptContext(t *testing.T, h Harness) {
	e := newEnv(t, h, h.peer())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := e.listener.Accept(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("accept with an expiring context: %v, want context.DeadlineExceeded", err)
	}
}

func testDialDeadline(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	start := time.Now()
	l, err := h.Dialer.Dial(ctx, e.dialTo, e.dialConfig(pl))
	if err == nil {
		_ = l.Close()
		t.Fatal("dialing with an expired context succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("dial with an expired context: %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > wait {
		t.Errorf("dial with an expired context took %v", time.Since(start))
	}
}

func testTableChangeKeepsLinks(t *testing.T, h Harness) {
	pl := h.peer()
	witness := h.peer()
	e := newEnv(t, h, pl, witness)
	client, server := e.connect(pl)
	e.change(witness, h.peer(), pl, h.peer())
	client.write([]byte("still here"))
	server.expect([]byte("still here"))
	server.write([]byte("me too"))
	client.expect([]byte("me too"))
	select {
	case err := <-server.err:
		t.Fatalf("the link closed on a table change that kept it: %v", err)
	default:
	}
}

// manyWrites is more than any transport's buffers take from a writer whose
// packets nobody reads: one still going never blocks.
const manyWrites = 20000

// Transports whose writes never block pass trivially.
func testWriteUnblocksOnClose(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client := e.dial(pl)
	client.write([]byte("hello"))
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	server, _, err := e.listener.Accept(ctx) // accepted, never read
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	stopped, wrote := make(chan error, 1), make(chan struct{}, 1)
	var written atomic.Int64
	go func() {
		p := make([]byte, 1024)
		for {
			if err := client.WritePacket(p); err != nil {
				stopped <- err
				return
			}
			written.Add(1)
			select {
			case wrote <- struct{}{}:
			default:
			}
		}
	}()
	for blocked := false; !blocked && written.Load() < manyWrites; {
		select {
		case <-wrote:
		case <-time.After(quiet):
			blocked = true
		}
	}
	_ = client.Close()
	select {
	case err := <-stopped:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("writer stopped with %v, want net.ErrClosed", err)
		}
	case <-time.After(wait):
		t.Fatal("a write still blocked after Close")
	}
}

func testControlPackets(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	for i := range 3 {
		p := []byte(fmt.Sprintf("probe %d", i))
		if err := transport.WriteControl(client, p); err != nil {
			t.Fatalf("client: %v", err)
		}
		server.expect(p)
		if err := transport.WriteControl(server, p); err != nil {
			t.Fatalf("server: %v", err)
		}
		client.expect(p)
	}
}

// testBatches: frames arrive whole and in order, WritePacket's among them, and after a
// frame with none behind it, or the end mark, nothing is held.
func testBatches(t *testing.T, h Harness) {
	pl := h.peer()
	e := newEnv(t, h, pl)
	client, server := e.connect(pl)
	if w, ok := client.Link.(transport.BatchWriter); !ok || !w.Batching() {
		t.Skip("the transport doesn't batch")
	}
	for _, rate := range []uint64{0, 250_000, 625_000, 1 << 20, 100 << 20} {
		t.Logf("at %d B/s", rate)
		writeBatches(t, client, server, rate)
		writeBatches(t, server, client, rate)
	}
}

func writeBatches(t *testing.T, from, to *link, rate uint64) {
	w := from.Link.(transport.BatchWriter)
	if o, ok := from.Link.(transport.PathObserver); ok {
		if _, err := o.ObservePath(transport.PathView{SendRate: rate, CurrentRate: rate, MinRTT: 50 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
	}
	sizes := []int{1, 64, 1400, 1428, 1280, 1428, 2, 1428, 1428, transport.MaxPacketSize, 300, 1428, 1428, 1428}
	for round, n := range []int{1, 2, 3, 14, 60} {
		var sent [][]byte
		was := 0
		hand := func(p []byte, more bool) {
			t.Helper()
			held, _, err := w.WriteFrame(p, more)
			if err != nil {
				t.Fatal(err)
			}
			if held < 0 || held > was+1 || !more && held != 0 {
				t.Fatalf("%d frames reported held after one more than %d, more %v", held, was, more)
			}
			was = held
		}
		for i := range n {
			p := randomPacket(sizes[(round+i)%len(sizes)])
			sent = append(sent, p)
			// Every seventh is WritePacket's, every eleventh followed by the end
			// mark; the last round ends in one.
			if i%7 == 5 {
				from.write(p)
				continue
			}
			mark := i%11 == 8 || round == 4 && i == n-1
			hand(p, mark || i < n-1)
			if mark {
				hand(nil, false)
			}
		}
		for _, p := range sent {
			to.expect(p)
		}
	}
	// A packet no frame carries is refused alone.
	if _, _, err := w.WriteFrame([]byte("held"), true); err != nil {
		t.Fatal(err)
	}
	held, _, err := w.WriteFrame(make([]byte, transport.MaxPacketSize+1), false)
	if !errors.Is(err, transport.ErrPacketSize) || held != 0 {
		t.Fatalf("a packet over the maximum: %d held, %v; want the one before it written and ErrPacketSize", held, err)
	}
	to.expect([]byte("held"))
}

func exchangeSizes(client, server *link) {
	for _, size := range []int{1, 31, 32, 33, 148, 255, 1280, 1420, transport.MaxPacketSize} {
		up, down := randomPacket(size), randomPacket(size)
		client.write(up)
		server.expect(up)
		server.write(down)
		client.expect(down)
	}
}

// Receivers undo shaping from the wire alone, so the ends need not agree.
func testShapingOnlyTheDialers(t *testing.T, h Harness) {
	if h.Shaping.IsZero() {
		t.Skip("no shaping to apply")
	}
	pl := h.peer()
	pl.Shaping = transport.Shaping{}
	exchangeSizes(newEnv(t, h, pl).connect(pl))
}

func testShapingOnlyTheListeners(t *testing.T, h Harness) {
	if h.Shaping.IsZero() {
		t.Skip("no shaping to apply")
	}
	pl := h.peer()
	h.Shaping = transport.Shaping{}
	exchangeSizes(newEnv(t, h, pl).connect(pl))
}

func testShapingChange(t *testing.T, h Harness) {
	if h.Shaping.IsZero() {
		t.Skip("no shaping to apply")
	}
	pl, first, second := h.peer(), h.peer(), h.peer()
	e := newEnv(t, h, pl, first, second)
	client, server := e.connect(pl)
	unshaped := pl
	unshaped.Shaping = transport.Shaping{}
	e.change(first, unshaped, second)
	exchangeSizes(client, server)
	e.change(second, pl)
	exchangeSizes(client, server)
	select {
	case err := <-server.err:
		t.Fatalf("the link closed on a shaping change: %v", err)
	default:
	}
	e.expectNoAccept()
}

func invalidShapings() []transport.Shaping {
	return []transport.Shaping{
		{Padding: Buckets(512, 256)},
		{Padding: transport.Padding{Mode: transport.PadRandom, Min: 9, Max: 3}},
		{Padding: transport.Padding{Mode: 99}},
		{Jitter: -time.Millisecond},
		{BatchWindow: 2 * transport.MaxShapingDelay},
		{CoverInterval: time.Microsecond},
	}
}

func testShapingRefused(t *testing.T, h Harness) {
	for _, s := range append(invalidShapings(), h.Refused...) {
		t.Logf("shaping %+v", s)
		refuses(t, h, s)
	}
}

func refuses(t *testing.T, h Harness, s transport.Shaping) {
	refused := func(err error) bool {
		return errors.Is(err, transport.ErrInvalidShaping) || errors.Is(err, transport.ErrUnsupportedShaping)
	}
	good, first, second := h.peer(), h.peer(), h.peer()
	e := newEnv(t, h, good, first, second)
	cfg := e.dialConfig(good)
	cfg.Shaping = s
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if l, err := h.Dialer.Dial(ctx, e.dialTo, cfg); !refused(err) {
		if l != nil {
			_ = l.Close()
		}
		t.Fatalf("dial with shaping %+v: %v, want it refused", s, err)
	}
	if h.Transport != nil {
		if err := h.Transport.CheckEndpoint(e.dialTo, cfg); !refused(err) {
			t.Errorf("CheckEndpoint with shaping %+v: %v, want it refused", s, err)
		}
		bad := good.PeerLink
		bad.Shaping = s
		if err := h.Transport.CheckInbound(bad); !refused(err) {
			t.Errorf("CheckInbound with shaping %+v: %v, want it refused", s, err)
		}
	}

	bad := h.peer()
	bad.Shaping = s
	e.change(first, good, bad, second)
	if l, err := h.Dialer.Dial(ctx, e.dialTo, e.dialConfig(bad)); err == nil {
		_ = watch(t, l).WritePacket([]byte("shape me"))
	}
	// A link accepted from it would come before these, or instead of fixed's.
	client, server := e.connect(good)
	server.write([]byte("still serving"))
	client.expect([]byte("still serving"))

	// Positive control: the same peer link with shaping the adapter takes
	// is accepted, so the shaping was the reason.
	fixed := bad
	fixed.Shaping = h.Shaping
	e.change(second, good, fixed)
	fixedClient, fixedServer := e.connectNew(fixed)
	fixedServer.write([]byte("accepted"))
	fixedClient.expect([]byte("accepted"))

	refusedNow := fixed
	refusedNow.Shaping = s
	e.table.Set(links(good, refusedNow))
	fixedServer.expectClosed(transport.ErrSettingsRefused)
	client.write([]byte("unaffected"))
	server.expect([]byte("unaffected"))
}

func testOverhead(t *testing.T, h Harness) {
	if h.Transport == nil {
		t.Skip("no Transport in the harness")
	}
	base, shaped := h.Transport.Overhead(transport.Shaping{}), h.Transport.Overhead(h.Shaping)
	if base < 0 || shaped < base {
		t.Fatalf("Overhead %d unshaped, %d shaped", base, shaped)
	}
	for _, unit := range []int{576, 1232, 1452, 1472} {
		got := transport.MaxPacket(h.Transport, h.Shaping, unit)
		if got < 0 || got > max(unit-shaped, 0) {
			t.Errorf("MaxPacket for %d-byte units: %d, Overhead %d", unit, got, shaped)
		}
		if p := h.Shaping.Padding; got > 0 && p.Mode == transport.PadToBuckets && p.Size(got+shaped) > unit {
			t.Errorf("MaxPacket for %d-byte units: %d, which pads to %d", unit, got, p.Size(got+shaped))
		}
	}
}
