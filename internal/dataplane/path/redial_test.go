package path_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

const sec = int64(time.Second)

// A meter judges a window once it sent the window's bytes, at the share
// resent within it, and starts the next from there; a window that took
// longer than its age, or counters that went back (another connection),
// start over unjudged.
func TestLossMeterJudgesWindowsOfBytesSent(t *testing.T) {
	const window, age = 1000, time.Minute
	var m path.LossMeter
	if _, ok := m.AddReading(500, 0, 1, window, age); ok {
		t.Fatal("judged on its first reading")
	}
	if _, ok := m.AddReading(1400, 30, 2*sec, window, age); ok {
		t.Fatal("judged a window of 900 bytes")
	}
	if share, ok := m.AddReading(1500, 50, 3*sec, window, age); !ok || share != 0.05 {
		t.Fatalf("window of 1000 bytes, 50 resent: %v, %t; want 0.05", share, ok)
	}
	// The next window starts at 1500 sent, 50 resent.
	if share, ok := m.AddReading(3500, 50, 4*sec, window, age); !ok || share != 0 {
		t.Fatalf("window of 2000 bytes, none resent: %v, %t; want 0", share, ok)
	}
	if _, ok := m.AddReading(4400, 60, 4*sec+int64(age)+1, window, age); ok {
		t.Fatal("judged a window older than its age")
	}
	if share, ok := m.AddReading(5400, 70, 5*sec+int64(age), window, age); !ok || share != 0.01 {
		t.Fatalf("window started over at 4400 sent: %v, %t; want 0.01", share, ok)
	}
	if _, ok := m.AddReading(100, 0, 6*sec+int64(age), window, age); ok {
		t.Fatal("judged counters that went back")
	}
	if share, ok := m.AddReading(1100, 100, 7*sec+int64(age), window, age); !ok || share != 0.1 {
		t.Fatalf("window after counters went back: %v, %t; want 0.1", share, ok)
	}
}

// A link is redialed only after two lossy windows in a row (2 % or more
// resent); a clean window in between starts the count over.
func TestARedialNeedsTwoLossyWindowsInARow(t *testing.T) {
	r := path.NewRedials(time.Minute, time.Hour, 3, 4)
	for i, c := range []struct {
		share float64
		want  bool
	}{{0.05, false}, {0.01, false}, {0.05, false}, {0.0199, false}, {0.02, false}, {0.03, true}} {
		if got := r.Judged(c.share, int64(i+1)*sec); got != c.want {
			t.Fatalf("window %d at %v: redial %t, want %t", i, c.share, got, c.want)
		}
	}
}

// After a try, the next waits: the gap after a move, doubled for each try
// in a row whose candidate was no better, and an hour once three in a
// row were (fresh connections are as lossy as the old: the path's loss,
// not the connection's), each wait spread ±25 %; a move starts the
// doubling over.
func TestRedialsBackOffAndStopOnUniformLoss(t *testing.T) {
	gap := time.Minute
	r := path.NewRedials(gap, time.Hour, 3, 100)
	now := int64(1)
	lossy := func() bool { r.Judged(0.05, now); return r.Judged(0.05, now) }
	within := func(what string, want time.Duration) {
		t.Helper()
		got := time.Duration(r.NotBefore() - now)
		if got < want*3/4 || got > want*5/4 {
			t.Fatalf("%s: next try in %v, want %v ±25 %%", what, got, want)
		}
		if lossy() {
			t.Fatalf("%s: a redial before the wait ended", what)
		}
		now = r.NotBefore()
		if !lossy() {
			t.Fatalf("%s: no redial once the wait ended", what)
		}
	}
	if !lossy() {
		t.Fatal("no first redial")
	}
	r.Done(now, true)
	within("after a move", gap)
	r.Done(now, false)
	within("after one failed try", 2*gap)
	r.Done(now, false)
	within("after two in a row", 4*gap)
	r.Done(now, false)
	within("after three in a row", time.Hour)
	r.Done(now, true)
	within("after a move again", gap)
	if c := r.Counts(); c != (path.RedialCounts{Tried: 5, Moved: 2, Kept: 3}) {
		t.Fatalf("counts %+v, want 5 tried, 2 moved, 3 kept", c)
	}
}

// At most perHour tries start in any hour, however short the waits.
func TestRedialsPerHourAreCapped(t *testing.T) {
	r := path.NewRedials(time.Millisecond, time.Millisecond, 100, 4)
	now := int64(1)
	var tries []int64
	for now < 2*int64(time.Hour) {
		if r.Judged(0.05, now) && r.Judged(0.05, now) {
			tries = append(tries, now)
			r.Done(now, false)
		}
		now += int64(time.Minute)
	}
	for i := range tries {
		j := i
		for j < len(tries) && tries[j] < tries[i]+int64(time.Hour) {
			j++
		}
		if j-i > 4 {
			t.Fatalf("%d tries within an hour of the try at %v", j-i, time.Duration(tries[i]))
		}
	}
	if len(tries) < 8 {
		t.Fatalf("%d tries in two hours, want the cap's 8", len(tries))
	}
}

// lossyDialer dials over the fabric's network; each link it opens counts
// what it wrote as sent and resends, as its outer TCP's counters would,
// the share the test gives its connection (by dial order, the last share
// for every later one).
type lossyDialer struct {
	tr     *memory.Network
	shares []float64
	dials  *atomic.Int64
}

func (d lossyDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.tr.Dial(ctx, endpoint, cfg)
	if err != nil {
		return nil, err
	}
	n := int(d.dials.Add(1)) - 1
	return &lossyLink{Link: l, share: d.shares[min(n, len(d.shares)-1)]}, nil
}

type lossyLink struct {
	transport.Link
	share float64
	sent  atomic.Uint64
}

func (l *lossyLink) WritePacket(p []byte) error {
	err := l.Link.WritePacket(p)
	if err == nil {
		l.sent.Add(uint64(len(p)))
	}
	return err
}

func (l *lossyLink) Resends() (transport.Resends, bool) {
	s := l.sent.Load()
	return transport.Resends{Sent: s, Resent: uint64(float64(s) * l.share)}, true
}

// lossFabric is a stream fabric (a credential keeps two links, as
// reality's listener does) with the loss rule judging 2 KiB windows every
// 10 ms, candidates within 1 s, and waits of 200 ms after a try.
func lossFabric(t *testing.T, uniform, perHour int) *fabric {
	f := newFabric(t, memory.Stream)
	f.opts.PreferProof = 50 * time.Millisecond
	f.opts = path.LossRule(f.opts, 2<<10, 10*time.Millisecond, time.Second, 200*time.Millisecond, uniform, perHour)
	return f
}

// dialLossy makes dialer keep a link to other over one endpoint whose
// connections resend shares, by dial order, and returns the count of its
// dials.
func (f *fabric) dialLossy(dialer, other string, shares ...float64) *atomic.Int64 {
	f.t.Helper()
	dials := new(atomic.Int64)
	f.dialEndpointsWith(dialer, other, map[int]transport.Dialer{0: lossyDialer{tr: f.tr, shares: shares, dials: dials}}, "reality")
	return dials
}

// redialsOf are at's redials of its link to of, and the resent share of
// its active link (-1 if not measured).
func (f *fabric) redialsOf(at, of string) (path.RedialCounts, float64) {
	s, _ := f.neighbor(at, of)
	share := -1.0
	for _, l := range s.Links {
		if l.Active && l.Resent {
			share = l.ResentShare
		}
	}
	return s.Redials, share
}

// activeIsOldest reports whether s's active link is up and its oldest.
func activeIsOldest(s path.NeighborStatus) bool {
	var active *path.LinkStatus
	for i := range s.Links {
		if s.Links[i].Active {
			active = &s.Links[i]
		}
	}
	if active == nil || !active.Up {
		return false
	}
	for _, l := range s.Links {
		if l.Up && l.UpFor > active.UpFor {
			return false
		}
	}
	return true
}

// A link whose outer connection keeps resending 5 % moves to a fresh
// connection to the same endpoint that resends none, make before break:
// both ends send on the new connection while the old one is still open,
// traffic both ways goes on throughout, and the old one then closes at
// both ends. Whichever end dials.
func TestALossyLinkMovesToACleanerConnection(t *testing.T) {
	for _, dialer := range []string{"A", "B"} { // A has the lower id: A leads
		t.Run(dialer+" dials", func(t *testing.T) {
			t.Parallel()
			f := lossFabric(t, 3, 4)
			f.add("A", "B")
			other := map[string]string{"A": "B", "B": "A"}[dialer]
			dials := f.dialLossy(dialer, other, 0.05, 0)
			a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
			toB := a.endpoint(t, "B")
			got := keepSending(t, a, b, toB, "hello")
			ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
			ab.mark()
			ba.mark()
			eventually(t, "both flows arrive", func() bool { return ab.flowing() && ba.flowing() })
			eventually(t, "both ends send on a second connection while the first is open at both", func() bool {
				_, here := f.links(dialer, other)
				_, there := f.links(other, dialer)
				return dials.Load() == 2 && here == 2 && there == 2 && f.activeIsNewest(dialer, other) && f.activeIsNewest(other, dialer)
			})
			eventually(t, "the lossy connection closes at both ends, and the redial counts as moved", func() bool {
				_, here := f.links(dialer, other)
				_, there := f.links(other, dialer)
				c, _ := f.redialsOf(dialer, other)
				return here == 1 && there == 1 && c == path.RedialCounts{Tried: 1, Moved: 1}
			})
			eventually(t, "the new connection is judged clean", func() bool {
				_, share := f.redialsOf(dialer, other)
				return share == 0
			})
			ab.stop()
			ba.stop()
			if g, h := ab.longestGap(), ba.longestGap(); g > 150*time.Millisecond || h > 150*time.Millisecond {
				t.Fatalf("traffic stopped for %v (A to B) and %v (B to A) during the move, want under 150 ms", g, h)
			}
			if n := dials.Load(); n != 2 {
				t.Fatalf("%d dials, want 2: a clean connection is never redialed", n)
			}
		})
	}
}

// A fresh connection that resends more than half as much as the lossy one
// doesn't take over for good: the old one takes the traffic back and the
// fresh one closes, at both ends, with no gap in the traffic.
func TestALossyLinkKeepsItsConnectionWhenTheFreshOneIsNoBetter(t *testing.T) {
	for _, dialer := range []string{"A", "B"} {
		t.Run(dialer+" dials", func(t *testing.T) {
			t.Parallel()
			f := lossFabric(t, 3, 1)
			f.add("A", "B")
			other := map[string]string{"A": "B", "B": "A"}[dialer]
			dials := f.dialLossy(dialer, other, 0.05, 0.04)
			a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
			toB := a.endpoint(t, "B")
			got := keepSending(t, a, b, toB, "hello")
			first, _ := f.neighbor(dialer, other)
			ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
			ab.mark()
			ba.mark()
			eventually(t, "the redial counts as kept", func() bool {
				c, _ := f.redialsOf(dialer, other)
				return c.Kept == 1
			})
			// The old connection takes the traffic back before the fresh
			// one closes, not once it has.
			if s, _ := f.neighbor(dialer, other); !activeIsOldest(s) {
				t.Fatalf("links %+v when the try was kept, want the first connection active", s.Links)
			}
			eventually(t, "the fresh connection closed at both ends", func() bool {
				_, here := f.links(dialer, other)
				_, there := f.links(other, dialer)
				c, _ := f.redialsOf(dialer, other)
				return c == path.RedialCounts{Tried: 1, Kept: 1} && here == 1 && there == 1
			})
			ab.stop()
			ba.stop()
			keepSending(t, a, b, toB, "after the try")
			keepSending(t, b, a, got.ep, "back after the try")
			s, _ := f.neighbor(dialer, other)
			if len(s.Links) != 1 || s.Links[0].UpFor < first.Links[0].UpFor {
				t.Fatalf("links %+v, want the first connection still up", s.Links)
			}
			if g, h := ab.longestGap(), ba.longestGap(); g > 150*time.Millisecond || h > 150*time.Millisecond {
				t.Fatalf("traffic stopped for %v (A to B) and %v (B to A) across the try, want under 150 ms", g, h)
			}
			if n := dials.Load(); n != 2 {
				t.Fatalf("%d dials, want 2 (one try, the hour's cap)", n)
			}
		})
	}
}

// When every connection resends the same 5 % (the path's loss, not one
// connection's), the link tries three fresh connections, each no better,
// and then stops for an hour: no churn.
func TestUniformLossStopsTheRedialsAfterThreeTries(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 3, 100)
	f.add("A", "B")
	dials := f.dialLossy("A", "B", 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	eventually(t, "three tries, each kept", func() bool {
		c, _ := f.redialsOf("A", "B")
		return c == path.RedialCounts{Tried: 3, Kept: 3}
	})
	// The waits after the three were 200, 400 and 800 ms: a fourth would
	// come within 1.6 s; the hour's wait holds it off.
	time.Sleep(2 * time.Second)
	if c, share := f.redialsOf("A", "B"); c != (path.RedialCounts{Tried: 3, Kept: 3}) || share < 0.049 {
		t.Fatalf("redials %+v, resent %v; want 3 tried and kept, and the link judged at 5 %%", c, share)
	}
	if n := dials.Load(); n != 4 {
		t.Fatalf("%d dials, want 4: the first and three tries", n)
	}
	ab.stop()
	ba.stop()
	keepSending(t, a, b, toB, "still on the first connection")
}

// A link with no counters to read (a datagram transport) is never judged
// and never redialed; nor is a lossy link that carries no traffic.
func TestOnlyALinkThatSendsIsJudged(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 3, 4)
	f.add("A", "B", "C")
	f.dialEndpoints("A", "B", "udp")
	dials := f.dialLossy("A", "C", 0.5)
	a := f.bind("A", peer("B", "B"), peer("C", "C"))
	b, c := f.bind("B", peer("A", "A")), f.bind("C", peer("A", "A"))
	keepSending(t, a, b, a.endpoint(t, "B"), "to B")
	keepSending(t, a, c, a.endpoint(t, "C"), "to C")
	time.Sleep(500 * time.Millisecond)
	for _, of := range []string{"B", "C"} {
		if cnt, share := f.redialsOf("A", of); cnt != (path.RedialCounts{}) || share != -1 {
			t.Fatalf("link to %s: redials %+v, resent %v; want none, unmeasured", of, cnt, share)
		}
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("%d dials of the idle lossy link, want 1", n)
	}
}
