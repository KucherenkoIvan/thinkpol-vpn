package reality

import (
	"bytes"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// socketBound is a link's TCP_NOTSENT_LOWAT, read off its socket.
func socketBound(t *testing.T, l transport.Link) int {
	t.Helper()
	n, ok := transport.TCPNotSentLowat(l.(*link).tcp)
	if !ok {
		t.Fatal("no TCP_NOTSENT_LOWAT read off the link's socket")
	}
	return n
}

// Options.NotSentLowat bounds the unsent bytes of every link's socket: the
// dialled end's, its first connect stalled or not, a standalone
// listener's accepted end's, and the end a worker accepts on a
// descriptor its supervisor's router handed over.
func TestLinksBoundTheirUnsentBytes(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no TCP_NOTSENT_LOWAT on " + runtime.GOOS)
	}
	const dialled, accepted = 16384, 32768
	dialer := newTransport(Options{NotSentLowat: dialled})
	server := newTransport(Options{NotSentLowat: accepted})
	k := newKeys(t)

	id, _ := shortIDs()
	l := listenFor(t, server, k, 0, peerLink(id))
	client, err := dial(t, dialer, l.Addr().String(), k, id)
	if err != nil {
		t.Fatal(err)
	}
	standalone, _ := accept(t, l)

	// The first socket stalls past the connect bound, as an unanswered SYN
	// would: the link is the fresh socket's.
	var sockets atomic.Int64
	stall := func(string, string, syscall.RawConn) error {
		if sockets.Add(1) == 1 {
			time.Sleep(150 * time.Millisecond)
		}
		return nil
	}
	retrying := newTransport(Options{NotSentLowat: dialled, ConnectTimeout: 50 * time.Millisecond, Control: stall})
	rid, _ := shortIDs()
	rl := listenFor(t, server, k, 0, peerLink(rid))
	retried, err := dial(t, retrying, rl.Addr().String(), k, rid)
	if err != nil {
		t.Fatal(err)
	}
	if n := sockets.Load(); n != 2 {
		t.Fatalf("%d sockets, want 2: the stalled one, then a fresh one", n)
	}

	space := randomSpace()
	sid, _ := shortIDs()
	n := startShared(t, server, theTarget(t), k, map[transport.SpaceID][]transport.PeerLink{space: {peerLink(sid)}})
	sharedClient, err := dial(t, dialer, n.addr(), k, sid)
	if err != nil {
		t.Fatal(err)
	}
	handed, _ := accept(t, n.workers[space])

	for _, c := range []struct {
		name string
		link transport.Link
		want int
	}{
		{"dialled to a standalone listener", client, dialled},
		{"dialled after a stalled connect", retried, dialled},
		{"accepted by a standalone listener", standalone, accepted},
		{"dialled to a shared listener", sharedClient, dialled},
		{"accepted by a worker", handed, accepted},
	} {
		if got := socketBound(t, c.link); got != c.want {
			t.Errorf("%s: TCP_NOTSENT_LOWAT %d, want %d", c.name, got, c.want)
		}
	}
}

// Under Options.NotSentAuto a link, dialled or accepted, starts at
// NotSentAutoMin and takes its bound from the path layer's view
// (ObservePath): a quarter of the product, set on the socket and
// returned, kept within a step, back to the floor once the rate is gone.
// A fixed bound ignores the view and returns itself; a closed link sets
// nothing and reports no refusal.
func TestAutoBoundFollowsThePathView(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no TCP_NOTSENT_LOWAT on " + runtime.GOOS)
	}
	auto := newTransport(Options{NotSentAuto: true})
	fixed := newTransport(Options{NotSentLowat: 32768})
	k := newKeys(t)
	id, _ := shortIDs()
	l := listenFor(t, auto, k, 0, peerLink(id))
	dialled, err := dial(t, auto, l.Addr().String(), k, id)
	if err != nil {
		t.Fatal(err)
	}
	accepted, _ := accept(t, l)
	fid, _ := shortIDs()
	fl := listenFor(t, fixed, k, 0, peerLink(fid))
	fixedLink, err := dial(t, fixed, fl.Addr().String(), k, fid)
	if err != nil {
		t.Fatal(err)
	}

	fast := transport.PathView{SendRate: 12_500_000, MinRTT: 100 * time.Millisecond}
	observe := func(name string, l transport.Link, v transport.PathView, want int) {
		t.Helper()
		got, err := l.(transport.PathObserver).ObservePath(v)
		if err != nil || got != want {
			t.Errorf("%s: ObservePath(%+v) = %d, %v; want %d", name, v, got, err, want)
		}
		if n := socketBound(t, l); n != want {
			t.Errorf("%s: the socket's bound is %d, want %d", name, n, want)
		}
	}
	for _, c := range []struct {
		name string
		link transport.Link
	}{{"dialled", dialled}, {"accepted", accepted}} {
		if got := socketBound(t, c.link); got != NotSentAutoMin {
			t.Errorf("%s: starts at %d, want %d", c.name, got, NotSentAutoMin)
		}
		observe(c.name+" at 100 Mbit/s and 100 ms", c.link, fast, 312500)
		observe(c.name+" within a step", c.link, transport.PathView{SendRate: 12_500_000, MinRTT: 140 * time.Millisecond}, 312500)
		observe(c.name+" once the rate is gone", c.link, transport.PathView{MinRTT: 100 * time.Millisecond}, NotSentAutoMin)
	}
	observe("a fixed bound", fixedLink, fast, 32768)
	_ = dialled.Close()
	if got, err := dialled.(transport.PathObserver).ObservePath(fast); err != nil || got != NotSentAutoMin {
		t.Errorf("a closed link: ObservePath = %d, %v; want %d, no error", got, err, NotSentAutoMin)
	}
}

// TestNotSentForIsAQuarterOfTheProduct: the bound is a quarter of the
// bandwidth-delay product the path layer measured, within 16 KiB–4 MiB,
// the floor until rate and round trip are both measured; once set it
// moves only by a step (to 2/3 or 3/2 of itself, or past).
func TestNotSentForIsAQuarterOfTheProduct(t *testing.T) {
	const ms = time.Millisecond
	mbit := func(r float64) uint64 { return uint64(r * 1e6 / 8) }
	for _, c := range []struct {
		name string
		cur  int
		v    transport.PathView
		want int
	}{
		{"nothing measured", 0, transport.PathView{}, NotSentAutoMin},
		{"no round trip yet", 0, transport.PathView{SendRate: mbit(100)}, NotSentAutoMin},
		{"no rate yet", 0, transport.PathView{MinRTT: 100 * ms}, NotSentAutoMin},
		{"2 Mbit/s at 100 ms: the floor", 0, transport.PathView{SendRate: mbit(2), MinRTT: 100 * ms}, NotSentAutoMin},
		{"20 Mbit/s at 100 ms", 0, transport.PathView{SendRate: mbit(20), MinRTT: 100 * ms}, 62500},
		{"100 Mbit/s at 100 ms", 0, transport.PathView{SendRate: mbit(100), MinRTT: 100 * ms}, 312500},
		{"1 Gbit/s at 1 ms", 0, transport.PathView{SendRate: mbit(1000), MinRTT: ms}, 31250},
		{"100 Mbit/s at 1 ms: the floor", 0, transport.PathView{SendRate: mbit(100), MinRTT: ms}, NotSentAutoMin},
		{"1 Gbit/s at 300 ms: the ceiling", 0, transport.PathView{SendRate: mbit(1000), MinRTT: 300 * ms}, NotSentAutoMax},
		{"within a step up: kept", 100000, transport.PathView{SendRate: 1_000_000, MinRTT: 590 * ms}, 100000},
		{"a step up", 100000, transport.PathView{SendRate: 1_000_000, MinRTT: 600 * ms}, 150000},
		{"within a step down: kept", 150000, transport.PathView{SendRate: 1_000_000, MinRTT: 401 * ms}, 150000},
		{"a step down", 150000, transport.PathView{SendRate: 1_000_000, MinRTT: 400 * ms}, 100000},
		{"back to the floor once the rate is gone", 312500, transport.PathView{MinRTT: 100 * ms}, NotSentAutoMin},
		{"at the floor, a little more kept", NotSentAutoMin, transport.PathView{SendRate: mbit(3), MinRTT: 100 * ms}, NotSentAutoMin},
	} {
		if got := NotSentFor(c.cur, c.v); got != c.want {
			t.Errorf("%s: NotSentFor(%d, %+v) = %d, want %d", c.name, c.cur, c.v, got, c.want)
		}
	}
}

// logBuffer is a logger's output.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A socket that refuses the unsent bound: under auto the link is made
// anyway, dialled and accepted, with the kernel's own bound, and its first
// view reports the refusal, once; a later refusal ends its auto and keeps
// the bound it has. A fixed bound refused fails the dial, and an accepted
// connection is closed, and logged without its address.
func TestAnAutoLinkOutlivesARefusedBoundAndAFixedOneDoesnt(t *testing.T) {
	refused := &net.OpError{Op: "raw-control", Net: "tcp",
		Source: net.TCPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.10:50123")), Err: syscall.ENOPROTOOPT}
	refuseAll := func(net.Conn, int) (bool, error) { return false, refused }
	k := newKeys(t)
	fast := transport.PathView{SendRate: 12_500_000, MinRTT: 100 * time.Millisecond}

	auto := newTransport(Options{NotSentAuto: true})
	auto.setNotSent = refuseAll
	id, _ := shortIDs()
	l := listenFor(t, auto, k, 0, peerLink(id))
	dialled, err := dial(t, auto, l.Addr().String(), k, id)
	if err != nil {
		t.Fatalf("auto: the dial failed: %v", err)
	}
	accepted, _ := accept(t, l)
	for _, c := range []struct {
		name string
		link transport.Link
	}{{"dialled", dialled}, {"accepted", accepted}} {
		po := c.link.(transport.PathObserver)
		if n, err := po.ObservePath(fast); n != 0 || !errors.Is(err, refused) {
			t.Errorf("%s: first view = %d, %v; want 0 (the kernel's) and the refusal", c.name, n, err)
		}
		if n, err := po.ObservePath(fast); n != 0 || err != nil {
			t.Errorf("%s: second view = %d, %v; want 0 and nothing more", c.name, n, err)
		}
	}

	var calls atomic.Int64
	later := newTransport(Options{NotSentAuto: true})
	later.setNotSent = func(c net.Conn, n int) (bool, error) {
		if calls.Add(1) > 1 {
			return false, refused
		}
		return transport.SetTCPNotSentLowat(c, n)
	}
	lid, _ := shortIDs()
	ll := listenFor(t, newTransport(Options{}), k, 0, peerLink(lid))
	lk, err := dial(t, later, ll.Addr().String(), k, lid)
	if err != nil {
		t.Fatal(err)
	}
	po := lk.(transport.PathObserver)
	if n, err := po.ObservePath(fast); n != NotSentAutoMin || !errors.Is(err, refused) {
		t.Errorf("a later refusal: %d, %v; want %d kept and the refusal", n, err, NotSentAutoMin)
	}
	if n, err := po.ObservePath(fast); n != NotSentAutoMin || err != nil || calls.Load() != 2 {
		t.Errorf("after a later refusal: %d, %v, %d calls; want %d, nothing more, no new try", n, err, calls.Load(), NotSentAutoMin)
	}

	var logs logBuffer
	fixed := newTransport(Options{NotSentLowat: 65536, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	fixed.setNotSent = func(c net.Conn, n int) (bool, error) {
		if n == 0 {
			return false, nil
		}
		return false, refused
	}
	fid, _ := shortIDs()
	fl := listenFor(t, fixed, k, 0, peerLink(fid))
	if _, err := dial(t, fixed, fl.Addr().String(), k, fid); !errors.Is(err, refused) {
		t.Errorf("a fixed bound refused: dial error %v, want the refusal", err)
	}
	if _, err := dial(t, newTransport(Options{}), fl.Addr().String(), k, fid); err != nil {
		t.Fatal(err)
	}
	expectNoAccept(t, fl)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), "refused the unsent bound") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "refused the unsent bound") || !strings.Contains(logs.String(), syscall.ENOPROTOOPT.Error()) {
		t.Errorf("the accepted connection closed without a log saying why: %q", logs.String())
	}
	if strings.Contains(logs.String(), "127.0.0.1") || strings.Contains(logs.String(), "192.0.2.10") {
		t.Errorf("the log names the connection's address: %q", logs.String())
	}
}

// Where nothing sets a bound (Windows, or a connection that isn't a
// socket), a link reports 0, the kernel's own, for a fixed bound and
// under auto alike, dialled and accepted: never a bound that isn't in
// force.
func TestWhereNothingSetsTheBoundALinkReportsNone(t *testing.T) {
	k := newKeys(t)
	fast := transport.PathView{SendRate: 12_500_000, MinRTT: 100 * time.Millisecond}
	for _, o := range []Options{{NotSentLowat: 65536}, {NotSentAuto: true}} {
		tr := newTransport(o)
		tr.setNotSent = func(net.Conn, int) (bool, error) { return false, nil }
		id, _ := shortIDs()
		l := listenFor(t, tr, k, 0, peerLink(id))
		dialled, err := dial(t, tr, l.Addr().String(), k, id)
		if err != nil {
			t.Fatalf("%+v: the dial failed: %v", o, err)
		}
		accepted, _ := accept(t, l)
		for _, c := range []struct {
			name string
			link transport.Link
		}{{"dialled", dialled}, {"accepted", accepted}} {
			po := c.link.(transport.PathObserver)
			for range 2 {
				if n, err := po.ObservePath(fast); n != 0 || err != nil {
					t.Errorf("%+v, %s: view = %d, %v; want 0 and no error", o, c.name, n, err)
				}
			}
		}
	}
}
