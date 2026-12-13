package path_test

import (
	"math/rand/v2"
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

// reality's loss windows (transport.LossWindows) and the dial loop's
// meter and run reach the same verdict on the same reads: on every read
// that completes a window both judge it, at the same share, and the
// transport reads degraded exactly when the meter's run would start a
// try. Reads come in random sizes and shares, at the sample period or
// after a pause past the window's age, and from a connection whose
// counters went back.
func TestTheTransportsLossWindowsAgreeWithTheMeter(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2))
	var degradedSeen, healthySeen int
	for run := range 200 {
		var (
			m            path.LossMeter
			w            transport.LossWindows
			r            = path.NewRedials(time.Minute, time.Hour, 3, 1<<30, false)
			sent, resent uint64
			now          = int64(time.Hour)
			judged       int
		)
		percent := []uint64{0, 1, 3, 4, 5, 10}
		for step := range 400 {
			switch rng.IntN(40) {
			case 0:
				now += int64(61 * time.Second)
			case 1:
				sent, resent = 0, 0
			}
			now += int64(2 * time.Second)
			inc := uint64(rng.IntN(300)) * 1000
			sent, resent = sent+inc, resent+inc*percent[rng.IntN(len(percent))]/100
			before := w.Report()
			share, done := m.AddReading(sent, resent, now, transport.DefaultLossWindow, transport.DefaultLossWindowAge)
			w.Add(transport.Resends{Sent: sent, Resent: resent}, time.Unix(0, now))
			got, ok := w.Share()
			if !done {
				if w.Report() != before {
					t.Fatalf("run %d step %d: the transport's verdict changed from %v to %v on a read the meter judged no window on", run, step, before, w.Report())
				}
				continue
			}
			judged++
			if !ok || got != share {
				t.Fatalf("run %d step %d: the transport's window share %v (%v), the meter's %v", run, step, got, ok, share)
			}
			try := r.ShouldTry(share, now)
			if degraded := w.Report().Health == transport.Degraded; degraded != try {
				t.Fatalf("run %d step %d, share %v: the transport degraded %v, the meter's run tries %v", run, step, share, degraded, try)
			} else if degraded {
				degradedSeen++
			} else {
				healthySeen++
			}
		}
		if judged < 10 {
			t.Fatalf("run %d judged %d windows: the reads don't exercise the rule", run, judged)
		}
	}
	if degradedSeen < 100 || healthySeen < 100 {
		t.Fatalf("%d degraded verdicts and %d healthy: the reads don't exercise both", degradedSeen, healthySeen)
	}
}
