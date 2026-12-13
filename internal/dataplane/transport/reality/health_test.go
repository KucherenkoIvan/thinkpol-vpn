package reality

import (
	"net"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// fakeResends are the send counters of a link's connection, as a test
// sets them.
type fakeResends struct {
	mu sync.Mutex
	s  transport.Resends
}

func (f *fakeResends) read(net.Conn) (transport.Resends, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.s, true
}

func (f *fakeResends) send(sent uint64, share float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.s.Sent += sent
	f.s.Resent += uint64(float64(sent) * share)
}

// A link judges its own outer connection's loss, in windows cut from the
// counters each read of its Resends takes (the path layer's, while the
// link sends data): two windows in a row at or over the node's threshold
// (Options.LossThreshold) and it reports degraded for loss, a window
// under it and it is healthy again; never down. Its Diag shows the
// latest window's share and its unsent bound. An accepted link whose
// counters nobody reads stays healthy and shows no share.
func TestALinkReportsLossPastItsThreshold(t *testing.T) {
	counters := &fakeResends{}
	dialer := newTransport(Options{LossThreshold: 0.05})
	dialer.lossWindow, dialer.readResends = 1000, counters.read
	server := newTransport(Options{})
	server.readResends = counters.read
	k := newKeys(t)
	id, _ := shortIDs()
	l := listenFor(t, server, k, 0, peerLink(id))
	client, err := dial(t, dialer, l.Addr().String(), k, id)
	if err != nil {
		t.Fatal(err)
	}
	accepted, _ := accept(t, l)

	degraded := transport.Report{Health: transport.Degraded, Reason: transport.ReasonLoss}
	rr := client.(transport.ResendReader)
	rr.Resends() // the first window's start
	var prev transport.Report
	for i, c := range []struct {
		share float64
		want  transport.Report
	}{
		{0.06, transport.Report{}},
		{0.05, degraded},
		{0.07, degraded},
		{0.049, transport.Report{}}, // under the node's threshold, though over the default's
		{0.05, transport.Report{}},
		{0.05, degraded},
	} {
		counters.send(1000, c.share)
		if got := client.Health(); got != prev {
			t.Fatalf("window %d: %v before its read, want %v: a verdict moves on reads alone", i, got, prev)
		}
		rr.Resends()
		if got := client.Health(); got != c.want {
			t.Fatalf("window %d at %v resent: %v, want %v", i, c.share, got, c.want)
		}
		prev = c.want
		d := client.Diag()
		if got, err := strconv.ParseFloat(d["resent_share"], 64); err != nil || got != c.share {
			t.Fatalf("window %d: diag %v, want resent_share %v", i, d, c.share)
		}
		if d["unsent_bound"] != "0" {
			t.Fatalf("window %d: diag %v, want unsent_bound 0: the kernel's own", i, d)
		}
	}
	if got := accepted.Health(); got != (transport.Report{}) {
		t.Fatalf("the accepted link: %v, want healthy", got)
	}
	if d := accepted.Diag(); d["unsent_bound"] != "0" || d["resent_share"] != "" {
		t.Fatalf("the accepted link's diag %v: want its bound and no share", d)
	}
	_ = client.Close()
	if _, ok := rr.Resends(); ok {
		t.Fatal("a closed link read its counters")
	}
	if got := client.Health(); got != degraded {
		t.Fatalf("the closed link: %v, want its last verdict", got)
	}
}

// Under Options.NotSentAuto a link's Diag shows the unsent bound in
// force: the floor until the path layer's view moves it, then the one
// ObservePath set.
func TestALinksDiagShowsItsUnsentBound(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no TCP_NOTSENT_LOWAT on " + runtime.GOOS)
	}
	auto := newTransport(Options{NotSentAuto: true})
	k := newKeys(t)
	id, _ := shortIDs()
	l := listenFor(t, auto, k, 0, peerLink(id))
	client, err := dial(t, auto, l.Addr().String(), k, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := client.Diag()["unsent_bound"]; got != strconv.Itoa(NotSentAutoMin) {
		t.Fatalf("unsent_bound %q before a view, want the floor %d", got, NotSentAutoMin)
	}
	n, err := client.(transport.PathObserver).ObservePath(transport.PathView{SendRate: 12_500_000, MinRTT: 100 * time.Millisecond})
	if err != nil || n == NotSentAutoMin {
		t.Fatalf("ObservePath: %d, %v; want a bound off the floor", n, err)
	}
	if got := client.Diag()["unsent_bound"]; got != strconv.Itoa(n) {
		t.Fatalf("unsent_bound %q, want the bound set, %d", got, n)
	}
}
