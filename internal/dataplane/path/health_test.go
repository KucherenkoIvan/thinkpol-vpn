package path_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// A try starts on the transport's verdict: a link that keeps resending
// as much as a lossy one, but whose transport reports it healthy, is
// measured and never redialed.
func TestALossyLinkItsTransportCallsHealthyIsNotRedialed(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.add("A", "B")
	var first atomic.Pointer[lossyLink]
	dials := f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
		l.verdict = &transport.Report{}
		if n == 0 {
			first.Store(l)
		}
	}, 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	defer ab.stop()
	defer ba.stop()
	eventually(t, "the link measured lossy", func() bool {
		_, share := f.redialsOf("A", "B")
		return share > 0.049
	})
	// Four windows more read: the meter's run has been full for two
	// windows at least, and the pull after the read that would have
	// started a try is done.
	l, window := first.Load(), path.LossWindowOf(f.opts)
	from := l.readSent.Load()
	eventually(t, "four more windows read", func() bool { return l.readSent.Load() >= from+4*window })
	pulled := l.pulls.Load()
	eventually(t, "two more pulls", func() bool { return l.pulls.Load() >= pulled+2 })
	if c, _ := f.redialsOf("A", "B"); c != (path.RedialCounts{}) || dials.Load() != 1 {
		t.Fatalf("redials %+v, %d dials; want none, 1", c, dials.Load())
	}
}

// askedLink counts the pulls of its transport's verdict, and shows a
// diagnostic of its own.
type askedLink struct {
	transport.Link
	asked *atomic.Int64
}

func (l askedLink) Health() transport.Report {
	l.asked.Add(1)
	return l.Link.Health()
}

func (l askedLink) Diag() map[string]string { return map[string]string{"end": "accepted"} }

// The dialing end pulls its link's health from the transport and shows
// it in the status, with the transport's diagnostics; the accepting end
// never asks its link's transport for a verdict, not even for the
// status, and shows its diagnostics alone.
func TestHealthIsPulledOnDialedLinksAlone(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.opts.LossRedial.Off = true
	var asked atomic.Int64
	f.accepted = func(_ string, l transport.Link) transport.Link { return askedLink{Link: l, asked: &asked} }
	f.add("A", "B")
	var dialed atomic.Pointer[lossyLink]
	f.dialLossyWith("A", "B", func(_ int, l *lossyLink) { dialed.Store(l) }, 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	defer ab.stop()
	defer ba.stop()
	degraded := transport.Report{Health: transport.Degraded, Reason: reality.ReasonLoss}
	eventually(t, "the dialed link shows its transport's verdict and diagnostics", func() bool {
		s, _ := f.neighbor("A", "B")
		return len(s.Links) == 1 && s.Links[0].HealthPulled && s.Links[0].Health == degraded && s.Links[0].Diag["resent_share"] != ""
	})
	l := dialed.Load()
	pulled := l.pulls.Load()
	eventually(t, "the dialed link pulled twice more", func() bool { return l.pulls.Load() >= pulled+2 })
	s, _ := f.neighbor("B", "A")
	if len(s.Links) != 1 || s.Links[0].HealthPulled || s.Links[0].Health != (transport.Report{}) || s.Links[0].Diag["end"] != "accepted" {
		t.Fatalf("the accepted link's status %+v, want no health and its transport's diagnostics", s.Links)
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the accepted link's transport asked for its verdict %d times, want never", n)
	}
}

// A dialed link its transport reports down is closed, and the node dials
// again.
func TestALinkItsTransportReportsDownIsClosed(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.add("A", "B")
	var first atomic.Pointer[lossyLink]
	dials := f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
		if n == 0 {
			l.verdict = &transport.Report{Health: transport.Down, Reason: "stalled"}
			first.Store(l)
		}
	}, 0)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	keepSending(t, a, b, toB, "hello")
	eventually(t, "a fresh link up, the one reported down closed", func() bool {
		s, _ := f.neighbor("A", "B")
		return dials.Load() == 2 && len(s.Links) == 1 && s.Links[0].Up && s.Links[0].HealthPulled && s.Links[0].Health == (transport.Report{})
	})
	if err := first.Load().WritePacket([]byte("x")); err == nil {
		t.Fatal("the link reported down still writes")
	}
}

// A transport that reports every link down has it redialed as after a
// failed dial: each attempt waits twice as long as the one before, up to
// RedialMax, never at once.
func TestALinkItsTransportReportsDownIsRedialedAfterABackoff(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.opts.RedialMin, f.opts.RedialMax = 50*time.Millisecond, 2*time.Second
	f.add("A", "B")
	var (
		mu    sync.Mutex
		dials []time.Time
	)
	f.dialLossyWith("A", "B", func(_ int, l *lossyLink) {
		l.verdict = &transport.Report{Health: transport.Down, Reason: "stalled"}
		mu.Lock()
		dials = append(dials, time.Now())
		mu.Unlock()
	}, 0)
	f.bind("A", peer("B", "B"))
	f.bind("B", peer("A", "A"))
	eventually(t, "five dials", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(dials) >= 5
	})
	mu.Lock()
	defer mu.Unlock()
	// RedialMin doubled three times before the fifth: 400 ms at least
	// (a reset backoff waits 50 ms, plus the time to come up and a pull).
	if gap := dials[4].Sub(dials[3]); gap < 400*time.Millisecond*3/4 {
		t.Fatalf("the fifth dial %v after the fourth, want about 400 ms: no backoff (dials at %v)", gap, dials)
	}
}

// A link the traffic left shows no health: once traffic moved off a
// fallback to its preferred endpoint, the fallback, still open, has its
// last verdict cleared, and the link that took over shows its own.
func TestALinkTheTrafficLeftShowsNoHealth(t *testing.T) {
	t.Parallel()
	f := preferFabric(newFabric(t, memory.Stream))
	f.opts = lossRule(3, 4).Apply(f.opts)
	f.add("A", "B")
	f.dialEndpoints("A", "B", "first", "second")
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	keepSending(t, b, a, got.ep, "back")
	f.fallBack("A", "B")
	pulled := func(endpoint int) (open, health bool) {
		s, _ := f.neighbor("A", "B")
		for _, l := range s.Links {
			if l.Endpoint == endpoint {
				return true, l.HealthPulled
			}
		}
		return false, false
	}
	eventually(t, "the fallback's health pulled", func() bool { _, h := pulled(1); return h })
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	defer ab.stop()
	defer ba.stop()
	f.silence("A", "B/0", false)
	eventually(t, "the traffic on the preferred endpoint, the fallback open with its health cleared", func() bool {
		active, _ := f.links("A", "B")
		open, fallback := pulled(1)
		return active == 0 && open && !fallback
	})
	eventually(t, "the moved link's health pulled", func() bool { _, h := pulled(0); return h })

}
