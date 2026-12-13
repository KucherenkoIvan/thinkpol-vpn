package path_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// A try starts on the transport's verdict: a link that keeps resending
// as much as a lossy one, but whose transport reports it healthy, is
// measured and never redialed.
func TestALossyLinkItsTransportCallsHealthyIsNotRedialed(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.add("A", "B")
	dials := f.dialLossyWith("A", "B", func(_ int, l *lossyLink) {
		l.verdict = &transport.Report{}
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
	time.Sleep(time.Second)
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
	f.dialLossy("A", "B", 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	defer ab.stop()
	defer ba.stop()
	degraded := transport.Report{Health: transport.Degraded, Reason: transport.ReasonLoss}
	eventually(t, "the dialed link shows its transport's verdict and diagnostics", func() bool {
		s, _ := f.neighbor("A", "B")
		return len(s.Links) == 1 && s.Links[0].HealthPulled && s.Links[0].Health == degraded && s.Links[0].Diag["resent_share"] != ""
	})
	time.Sleep(200 * time.Millisecond)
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
