package reality

import (
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// unsentBound is a link's TCP_NOTSENT_LOWAT, read off its socket.
func unsentBound(t *testing.T, l transport.Link) int {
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
		if got := unsentBound(t, c.link); got != c.want {
			t.Errorf("%s: TCP_NOTSENT_LOWAT %d, want %d", c.name, got, c.want)
		}
	}
}

// Under transport.NotSentAuto a link, dialled or accepted, starts at
// transport.NotSentAutoMin and takes its bound from the path layer's view
// (ObservePath): a quarter of the product, set on the socket, kept within
// a step, back to the floor once the rate is gone. A fixed bound ignores
// the view.
func TestAutoBoundFollowsThePathView(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no TCP_NOTSENT_LOWAT on " + runtime.GOOS)
	}
	auto := newTransport(Options{NotSentLowat: transport.NotSentAuto})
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
	for _, c := range []struct {
		name string
		link transport.Link
	}{{"dialled", dialled}, {"accepted", accepted}} {
		if got := unsentBound(t, c.link); got != transport.NotSentAutoMin {
			t.Errorf("%s: starts at %d, want %d", c.name, got, transport.NotSentAutoMin)
		}
		po := c.link.(transport.PathObserver)
		po.ObservePath(fast)
		if got := unsentBound(t, c.link); got != 312500 {
			t.Errorf("%s: %d at 100 Mbit/s and 100 ms, want 312500", c.name, got)
		}
		po.ObservePath(transport.PathView{SendRate: 12_500_000, MinRTT: 140 * time.Millisecond})
		if got := unsentBound(t, c.link); got != 312500 {
			t.Errorf("%s: %d after a view within a step, want 312500 kept", c.name, got)
		}
		po.ObservePath(transport.PathView{MinRTT: 100 * time.Millisecond})
		if got := unsentBound(t, c.link); got != transport.NotSentAutoMin {
			t.Errorf("%s: %d once the rate is gone, want %d", c.name, got, transport.NotSentAutoMin)
		}
	}
	fixedLink.(transport.PathObserver).ObservePath(fast)
	if got := unsentBound(t, fixedLink); got != 32768 {
		t.Errorf("a fixed bound: %d after a view, want 32768 kept", got)
	}
}
