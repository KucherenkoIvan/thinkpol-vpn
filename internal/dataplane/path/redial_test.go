package path_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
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

// A link is redialed only after two lossy windows in a row (4 % or more
// resent); a clean window in between starts the count over. With
// redials off, a lossy link is still judged but never redialed.
func TestARedialNeedsTwoLossyWindowsInARow(t *testing.T) {
	r := path.NewRedials(time.Minute, time.Hour, 3, 4, false)
	for i, c := range []struct {
		share float64
		want  bool
	}{{0.05, false}, {0.01, false}, {0.05, false}, {0.0399, false}, {0.04, false}, {0.06, true}} {
		if got := r.ShouldTry(c.share, int64(i+1)*sec); got != c.want {
			t.Fatalf("window %d at %v: redial %t, want %t", i, c.share, got, c.want)
		}
	}
	off := path.NewRedials(time.Minute, time.Hour, 3, 4, true)
	for i := range 10 {
		if off.ShouldTry(0.5, int64(i+1)*sec) {
			t.Fatalf("window %d: a redial with redials off", i)
		}
	}
}

// A candidate is judged against the mean of the lossy windows that
// started the try, not the last one alone: a run picks its last window
// from the high draws.
func TestTheBaselineIsTheMeanOfTheLossyRun(t *testing.T) {
	r := path.NewRedials(time.Minute, time.Hour, 3, 4, false)
	r.ShouldTry(0.20, sec)
	r.ShouldTry(0.01, 2*sec)
	r.ShouldTry(0.10, 3*sec)
	if !r.ShouldTry(0.05, 4*sec) {
		t.Fatal("no redial after two lossy windows")
	}
	if b := r.Baseline(); b < 0.0749 || b > 0.0751 {
		t.Fatalf("baseline %v, want 0.075: the mean of the run's 10 %% and 5 %%", b)
	}
}

// A judge skips the candidate's first window (its slow start) and decides
// on the mean of the next two: it keeps a candidate under 4 % and at most
// half the baseline, and nothing else.
func TestAJudgeSkipsTheFirstWindowAndKeepsOnlyAClearlyCleanerCandidate(t *testing.T) {
	for _, c := range []struct {
		name    string
		base    float64
		windows []float64
		keep    bool
	}{
		{"a lossy slow start, then clean", 0.06, []float64{0.20, 0.01, 0.02}, true},
		{"clean on the mean of two", 0.06, []float64{0, 0, 0.05}, true},
		{"over half the baseline", 0.06, []float64{0, 0.035, 0.035}, false},
		{"over the threshold", 0.5, []float64{0, 0.045, 0.045}, false},
	} {
		j := path.NewJudge(c.base)
		for i, share := range c.windows {
			done, keep := j.Take(share)
			if last := i == len(c.windows)-1; done != last {
				t.Fatalf("%s: window %d decided %t, want %t", c.name, i, done, last)
			}
			if done && keep != c.keep {
				t.Fatalf("%s: kept %t, want %t", c.name, keep, c.keep)
			}
		}
		if want := map[bool]any{true: path.Better, false: path.NoBetter}[c.keep]; j.Verdict() != want {
			t.Fatalf("%s: verdict %v, want %v", c.name, j.Verdict(), want)
		}
	}
}

// After a try, the next waits: the gap after a better candidate, doubled
// for each try in a row whose candidate was no better, and an hour once
// three in a row were (fresh connections are as lossy as the old: the
// path's loss, not the connection's), each wait spread ±25 %; a better
// one starts the doubling over. A candidate that carried the traffic
// unjudged counts no better; a try whose old link closed first waits as
// the last did, and counts in none of the counters.
func TestRedialsBackOffAndStopOnUniformLoss(t *testing.T) {
	gap := time.Minute
	r := path.NewRedials(gap, time.Hour, 3, 100, false)
	now := int64(1)
	lossy := func() bool { r.ShouldTry(0.05, now); return r.ShouldTry(0.05, now) }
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
	r.Done(now, path.Better, true)
	within("after a better one", gap)
	r.Done(now, path.NoBetter, false)
	within("after one no better", 2*gap)
	r.Done(now, path.NotATry, true)
	within("after one whose old link closed first, the doubling as it was", 2*gap)
	r.Done(now, path.NoBetter, true) // carried the traffic, unjudged
	within("after two in a row, one unjudged", 4*gap)
	r.Done(now, path.NoBetter, false)
	within("after three in a row", time.Hour)
	r.Done(now, path.Better, true)
	within("after a better one again", gap)
	if c := r.Counts(); c != (path.RedialCounts{Tried: 5, Moved: 3, Kept: 2}) {
		t.Fatalf("counts %+v, want 5 tried, 3 moved, 2 kept", c)
	}
}

// Three tries in a row whose candidates carried the traffic unjudged (too
// little of it within the trial) are three no-better tries: the hour's
// wait follows.
func TestUnjudgedTriesStopAfterThree(t *testing.T) {
	r := path.NewRedials(time.Minute, time.Hour, 3, 100, false)
	now := int64(1)
	for i := range 3 {
		r.ShouldTry(0.05, now)
		if !r.ShouldTry(0.05, now) {
			t.Fatalf("no try %d", i+1)
		}
		r.Done(now, path.NoBetter, true)
		if i < 2 {
			now = r.NotBefore()
		}
	}
	if got := time.Duration(r.NotBefore() - now); got < 45*time.Minute {
		t.Fatalf("next try in %v after three unjudged ones, want the hour's wait", got)
	}
	if c := r.Counts(); c != (path.RedialCounts{Tried: 3, Moved: 3}) {
		t.Fatalf("counts %+v, want 3 tried, 3 moved", c)
	}
}

// At most perHour tries start in any hour, however short the waits.
func TestRedialsPerHourAreCapped(t *testing.T) {
	r := path.NewRedials(time.Millisecond, time.Millisecond, 100, 4, false)
	now := int64(1)
	var tries []int64
	for now < 2*int64(time.Hour) {
		r.ShouldTry(0.05, now)
		if r.ShouldTry(0.05, now) {
			tries = append(tries, now)
			r.Done(now, path.NoBetter, false)
		}
		now += int64(time.Minute)
	}
	checkPerHour(t, tries, 4)
	if len(tries) < 8 {
		t.Fatalf("%d tries in two hours, want the cap's 8", len(tries))
	}
}

// checkPerHour fails t if more than perHour of tries start in any hour.
func checkPerHour(t *testing.T, tries []int64, perHour int) {
	t.Helper()
	for i := range tries {
		j := i
		for j < len(tries) && tries[j] < tries[i]+int64(time.Hour) {
			j++
		}
		if j-i > perHour {
			t.Fatalf("%d tries within an hour of the try at %v, want at most %d", j-i, time.Duration(tries[i]), perHour)
		}
	}
}

// A try whose old link closed before its candidate was judged learned
// nothing about the connections, but it dialed: it counts toward the
// hour's cap and waits its gap like any other, and leaves the doubling as
// it was. A link whose old connection keeps closing mid-trial can't
// redial at will.
func TestATryWhoseOldLinkClosedStillCountsTowardTheCapAndTheWait(t *testing.T) {
	gap := 10 * time.Second
	r := path.NewRedials(gap, time.Hour, 3, 4, false)
	var tries []int64
	for now := int64(1); now < 3*int64(time.Hour); now += sec {
		r.ShouldTry(0.05, now)
		if !r.ShouldTry(0.05, now) {
			continue
		}
		if n := len(tries); n > 0 && now-tries[n-1] < int64(gap*3/4) {
			t.Fatalf("a try %v after the last, want the gap of %v ±25 %%", time.Duration(now-tries[n-1]), gap)
		}
		tries = append(tries, now)
		r.Done(now, path.NotATry, true)
	}
	checkPerHour(t, tries, 4)
	if len(tries) != 12 {
		t.Fatalf("%d tries in three hours, want the cap's 12", len(tries))
	}
	if c := r.Counts(); c != (path.RedialCounts{}) {
		t.Fatalf("counts %+v, want none: no try was judged", c)
	}
	now := 4 * int64(time.Hour)
	r.ShouldTry(0.05, now)
	if !r.ShouldTry(0.05, now) {
		t.Fatal("no try once the hour's cap had room")
	}
	r.Done(now, path.NoBetter, false)
	if got := time.Duration(r.NotBefore() - now); got < 2*gap*3/4 || got > 2*gap*5/4 {
		t.Fatalf("next try in %v after the first no-better one, want %v ±25 %%", got, 2*gap)
	}
}

// However long the operator's least wait, the doubled waits never pass
// the hour's pause, and never wrap around to none or to a short one.
func TestTheWaitsNeverPassTheHoursPause(t *testing.T) {
	for _, gap := range []time.Duration{time.Hour, 300000 * time.Hour, 1<<62 + 1} {
		r := path.NewRedials(gap, time.Hour, 3, 100, false)
		now := int64(1)
		for i := range 3 {
			r.ShouldTry(0.05, now)
			r.ShouldTry(0.05, now)
			r.Done(now, path.NoBetter, false)
			if got := time.Duration(r.NotBefore() - now); got < time.Hour*3/4 || got > time.Hour*5/4 {
				t.Fatalf("gap %v, no-better try %d: next in %v, want the hour's %v ±25 %%", gap, i+1, got, time.Hour)
			}
			now = r.NotBefore()
		}
	}
}

// lossyDialer dials over the fabric's network; each link it opens counts
// what it wrote as sent and resends, as its outer TCP's counters would,
// the share the test gives its connection (by dial order, the last share
// for every later one), and judges its reads of them in windows of
// window bytes (0: lossRule's), as reality's links do
// (reality.LossWindows). tweak, if set, then sets up the nth link it
// opens (from 0).
type lossyDialer struct {
	tr     *memory.Network
	shares []float64
	window uint64
	dials  *atomic.Int64
	tweak  func(n int, l *lossyLink)
}

func (d lossyDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.tr.Dial(ctx, endpoint, cfg)
	if err != nil {
		return nil, err
	}
	n := int(d.dials.Add(1)) - 1
	window := d.window
	if window == 0 {
		window = lossRule(0, 0).Window
	}
	ll := &lossyLink{Link: l, share: d.shares[min(n, len(d.shares)-1)], loss: reality.LossWindows{Window: window}}
	if d.tweak != nil {
		d.tweak(n, ll)
	}
	return ll, nil
}

// decisionRead is the read of a candidate's counters that its judge
// decides on: its first window's start, the first window (skipped), then
// two more. Nothing reads a candidate before its judge's first sample.
const decisionRead = 4

type lossyLink struct {
	transport.Link
	share float64
	sent  atomic.Uint64
	// fake, if set, makes each read of the counters count fake bytes more
	// sent, whatever was written: a window a read, so a judge decides on
	// decisionRead. onRead, if set, is called with each read's number
	// (from 1).
	fake   uint64
	reads  atomic.Int64
	onRead func(n int64)
	// From stallFrom on (UnixNano), the next write first waits stall;
	// tagged counts the writes of frames holding tag written once that
	// write started.
	stallFrom atomic.Int64
	stall     time.Duration
	stalled   atomic.Bool
	tag       string
	tagged    atomic.Int64
	loss      reality.LossWindows
	// verdict, if set, is what its transport reports of it, whatever
	// its loss windows say. pulls counts the asks for it, and readSent is
	// the bytes sent as of the latest read of the counters.
	verdict  *transport.Report
	pulls    atomic.Int64
	readSent atomic.Uint64
}

func (l *lossyLink) WritePacket(p []byte) error {
	if at := l.stallFrom.Load(); at != 0 && time.Now().UnixNano() >= at && l.stallFrom.CompareAndSwap(at, 0) {
		l.stalled.Store(true)
		time.Sleep(l.stall)
	}
	err := l.Link.WritePacket(p)
	if err == nil {
		l.sent.Add(uint64(len(p)))
		if l.stalled.Load() && l.tag != "" && bytes.Contains(p, []byte(l.tag)) {
			l.tagged.Add(1)
		}
	}
	return err
}

func (l *lossyLink) Resends() (transport.Resends, bool) {
	n := l.reads.Add(1)
	s := l.sent.Load()
	if l.fake > 0 {
		s = uint64(n) * l.fake
	}
	if l.onRead != nil {
		l.onRead(n)
	}
	r := transport.Resends{Sent: s, Resent: uint64(float64(s) * l.share)}
	l.loss.Add(r, time.Now())
	l.readSent.Store(s)
	return r, true
}

func (l *lossyLink) Health() transport.Report {
	l.pulls.Add(1)
	if l.verdict != nil {
		return *l.verdict
	}
	return l.loss.Report()
}

func (l *lossyLink) Diag() map[string]string {
	if share, ok := l.loss.Share(); ok {
		return map[string]string{"resent_share": reality.FormatShare(share)}
	}
	return nil
}

// lossFabric is a stream fabric (a credential keeps two links, as
// reality's listener does), its links carrying each packet latency on its
// way, with the loss rule judging 2 KiB windows every 10 ms, candidates
// within 1 s, waits of 200 ms after a try, and accepted links left behind
// retired after 2 s.
func lossFabric(t *testing.T, latency time.Duration, uniform, perHour int) *fabric {
	t.Helper()
	f := newFabric(t, memory.Stream)
	if latency > 0 {
		f.tr = memory.NewNetwork(memory.Stream, memory.Latency(latency))
	}
	f.opts.PreferProof = 50 * time.Millisecond
	f.opts = lossRule(uniform, perHour).Apply(f.opts)
	return f
}

func lossRule(uniform, perHour int) path.LossRule {
	return path.LossRule{Window: 2 << 10, Sample: 10 * time.Millisecond, Trial: time.Second, Gap: 200 * time.Millisecond,
		Uniform: uniform, PerHour: perHour, Shadow: 2 * time.Second}
}

// dialLossy makes dialer keep a link to other over one endpoint whose
// connections resend shares, by dial order, and returns the count of its
// dials.
func (f *fabric) dialLossy(dialer, other string, shares ...float64) *atomic.Int64 {
	f.t.Helper()
	return f.dialLossyWith(dialer, other, nil, shares...)
}

// dialLossyWith is dialLossy with tweak setting up each link dialed.
func (f *fabric) dialLossyWith(dialer, other string, tweak func(n int, l *lossyLink), shares ...float64) *atomic.Int64 {
	f.t.Helper()
	dials := new(atomic.Int64)
	f.dialEndpointsWith(dialer, other, map[int]transport.Dialer{0: lossyDialer{tr: f.tr, shares: shares, window: path.LossWindowOf(f.opts), dials: dials, tweak: tweak}}, "reality")
	return dials
}

// redialsOf are at's redials of its link to of, and the resent share of
// its active link (-1 if not measured).
func (f *fabric) redialsOf(at, of string) (path.RedialCounts, float64) {
	s, _ := f.neighbor(at, of)
	share := -1.0
	for _, l := range s.Links {
		if v, ok := l.Diag["resent_share"]; l.Active && ok {
			share, _ = strconv.ParseFloat(v, 64)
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
			f := lossFabric(t, 0, 3, 4)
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
			f := lossFabric(t, 0, 3, 1)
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
	f := lossFabric(t, 0, 3, 100)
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
// and never redialed; nor is a lossy link that sends no data: its probes
// and replies, which would fill windows of 128 bytes, don't count.
func TestOnlyALinkThatSendsIsJudged(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	rule := lossRule(3, 4)
	rule.Window = 128
	f.opts = rule.Apply(f.opts)
	f.add("A", "B", "C")
	f.dialEndpoints("A", "B", "udp")
	dials := f.dialLossy("A", "C", 0.5)
	a := f.bind("A", peer("B", "B"), peer("C", "C"))
	b, c := f.bind("B", peer("A", "A")), f.bind("C", peer("A", "A"))
	keepSending(t, a, b, a.endpoint(t, "B"), "to B")
	keepSending(t, a, c, a.endpoint(t, "C"), "to C")
	// Enough probes and replies to fill four windows go out.
	idle, _ := f.neighbor("A", "C")
	eventually(t, "the idle lossy link sends 30 more frames", func() bool {
		s, _ := f.neighbor("A", "C")
		return len(s.Links) == 1 && len(idle.Links) == 1 && s.Links[0].PacketsOut >= idle.Links[0].PacketsOut+30
	})
	for _, of := range []string{"B", "C"} {
		if cnt, _ := f.redialsOf("A", of); cnt != (path.RedialCounts{}) {
			t.Fatalf("link to %s: redials %+v, want none", of, cnt)
		}
	}
	if _, share := f.redialsOf("A", "B"); share != -1 {
		t.Fatalf("the datagram link judged at %v", share)
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("%d dials of the idle lossy link, want 1", n)
	}
}

// seqFlow sends numbered messages from from to ep every 2 ms (or every)
// until stopped; missing lists the numbers that never reached to.
type seqFlow struct {
	tag    string
	hush   chan struct{} // stops the sender
	quit   chan struct{}
	wg     sync.WaitGroup
	sender sync.WaitGroup
	mu     sync.Mutex
	sent   int
	got    map[int]bool
}

func startSeqFlow(t *testing.T, tag string, from, to *rawBind, ep conn.Endpoint) *seqFlow {
	return startSeqFlowEvery(t, tag, from, to, ep, 2*time.Millisecond)
}

func startSeqFlowEvery(t *testing.T, tag string, from, to *rawBind, ep conn.Endpoint, every time.Duration) *seqFlow {
	fl := &seqFlow{tag: tag, hush: make(chan struct{}), quit: make(chan struct{}), got: map[int]bool{}}
	fl.wg.Add(2)
	fl.sender.Add(1)
	go func() {
		defer fl.wg.Done()
		defer fl.sender.Done()
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-fl.hush:
				return
			case <-tick.C:
				fl.mu.Lock()
				n := fl.sent
				fl.sent++
				fl.mu.Unlock()
				_ = from.Send([][]byte{wgMsg(fmt.Sprintf("%s%d", tag, n))}, ep)
			}
		}
	}()
	go func() {
		defer fl.wg.Done()
		for {
			select {
			case <-fl.quit:
				return
			case r := <-to.got:
				var n int
				if _, err := fmt.Sscanf(tagOf(r.msg), tag+"%d", &n); err != nil {
					continue
				}
				fl.mu.Lock()
				fl.got[n] = true
				fl.mu.Unlock()
			}
		}
	}()
	t.Cleanup(fl.stop)
	return fl
}

// stopSending stops the sender and gives what it sent time to arrive.
func (fl *seqFlow) stopSending(after time.Duration) {
	fl.hushOnce()
	fl.sender.Wait()
	fl.mu.Lock()
	sent := fl.sent
	fl.mu.Unlock()
	deadline := time.Now().Add(after)
	for time.Now().Before(deadline) {
		fl.mu.Lock()
		all := len(fl.got) >= sent
		fl.mu.Unlock()
		if all {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	fl.stop()
}

func (fl *seqFlow) hushOnce() {
	select {
	case <-fl.hush:
	default:
		close(fl.hush)
	}
}

func (fl *seqFlow) stop() {
	fl.hushOnce()
	select {
	case <-fl.quit:
	default:
		close(fl.quit)
	}
	fl.wg.Wait()
}

func (fl *seqFlow) missing() (missing []int, sent int) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	for n := range fl.sent {
		if !fl.got[n] {
			missing = append(missing, n)
		}
	}
	return missing, fl.sent
}

// Across a try, a move and a hand-back alike, on links whose packets take
// 5 ms on their way, no packet of either end is lost: the link that loses
// stays open, reading, until the far end's packets come on the one that
// won. Whichever end dials.
func TestNoPacketIsLostAcrossATry(t *testing.T) {
	for _, c := range []struct {
		name   string
		shares []float64
		want   path.RedialCounts
	}{
		{"moved", []float64{0.05, 0}, path.RedialCounts{Tried: 1, Moved: 1}},
		{"handed back", []float64{0.05, 0.05}, path.RedialCounts{Tried: 1, Kept: 1}},
	} {
		for _, dialer := range []string{"A", "B"} {
			t.Run(c.name+", "+dialer+" dials", func(t *testing.T) {
				t.Parallel()
				f := lossFabric(t, 5*time.Millisecond, 3, 1)
				f.add("A", "B")
				other := map[string]string{"A": "B", "B": "A"}[dialer]
				f.dialLossy(dialer, other, c.shares...)
				a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
				toB := a.endpoint(t, "B")
				got := keepSending(t, a, b, toB, "hello")
				ab, ba := startSeqFlow(t, "ab", a, b, toB), startSeqFlow(t, "ba", b, a, got.ep)
				eventually(t, "the try ended and its loser closed at both ends", func() bool {
					rc, _ := f.redialsOf(dialer, other)
					_, here := f.links(dialer, other)
					_, there := f.links(other, dialer)
					return rc == c.want && here == 1 && there == 1
				})
				ab.stopSending(time.Second)
				ba.stopSending(time.Second)
				for _, fl := range []*seqFlow{ab, ba} {
					if m, sent := fl.missing(); len(m) > 0 {
						t.Fatalf("%s: %d of %d packets lost across the try: %v; A %+v; B %+v", fl.tag, len(m), sent, m, f.node("A").Counters(), f.node("B").Counters())
					}
				}
			})
		}
	}
}

// A try started on a link older than the shadow bound is judged like any
// other, a move and a hand-back alike: the accepting end doesn't take the
// old link for a shadow while the try's candidate is young, and the old
// link a hand-back keeps carries on at both ends. Whichever end dials.
func TestATryOnALinkOlderThanTheShadowBoundIsJudged(t *testing.T) {
	for _, c := range []struct {
		name   string
		shares []float64
		want   path.RedialCounts
	}{
		{"moved", []float64{0.05, 0}, path.RedialCounts{Tried: 1, Moved: 1}},
		{"handed back", []float64{0.05, 0.05}, path.RedialCounts{Tried: 1, Kept: 1}},
	} {
		for _, dialer := range []string{"A", "B"} {
			t.Run(c.name+", "+dialer+" dials", func(t *testing.T) {
				t.Parallel()
				var log lockedBuffer
				f := lossFabric(t, 0, 3, 1)
				f.opts.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
				// The accepting end looks for shadows well within a trial.
				f.opts = path.WatchEvery(f.opts, 20*time.Millisecond)
				shadow := lossRule(3, 1).Shadow
				f.add("A", "B")
				other := map[string]string{"A": "B", "B": "A"}[dialer]
				dials := f.dialLossy(dialer, other, c.shares...)
				a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
				toB := a.endpoint(t, "B")
				got := keepSending(t, a, b, toB, "hello")
				// No window fills before the flows start: the try starts
				// on a link past the bound at both ends.
				old := func(at, of string) bool {
					s, _ := f.neighbor(at, of)
					return len(s.Links) == 1 && s.Links[0].UpFor > shadow+100*time.Millisecond
				}
				eventually(t, "the link past the shadow bound at both ends", func() bool { return old("A", "B") && old("B", "A") })
				ab, ba := startSeqFlow(t, "ab", a, b, toB), startSeqFlow(t, "ba", b, a, got.ep)
				eventually(t, "the try judged, and its loser closed at both ends", func() bool {
					rc, _ := f.redialsOf(dialer, other)
					_, here := f.links(dialer, other)
					_, there := f.links(other, dialer)
					return rc == c.want && here == 1 && there == 1
				})
				ab.stopSending(time.Second)
				ba.stopSending(time.Second)
				for _, fl := range []*seqFlow{ab, ba} {
					if m, sent := fl.missing(); len(m) > 0 {
						t.Fatalf("%s: %d of %d packets lost across the try: %v", fl.tag, len(m), sent, m)
					}
				}
				if n := dials.Load(); n != 2 {
					t.Fatalf("%d dials, want 2: the first and one try", n)
				}
				judged := 0
				for _, l := range append(log.lines("link moved to a fresh connection: its outer connection kept losing packets"),
					log.lines("link kept: a fresh connection to its endpoint resent as much")...) {
					if strings.Contains(l, "candidate_resent=") {
						judged++
					}
				}
				if judged != 1 {
					t.Fatalf("%d tries logged as judged, want 1: the candidate judged on its windows", judged)
				}
				if c.want.Kept == 1 && (!old("A", "B") || !old("B", "A")) {
					a, _ := f.neighbor("A", "B")
					b, _ := f.neighbor("B", "A")
					t.Fatalf("links %+v at A, %+v at B; want the first connection carrying on at both", a.Links, b.Links)
				}
			})
		}
	}
}

// A link whose old connection keeps closing mid-trial (liveness closing it
// under a saturating upload) makes every try one whose old link closed
// first, which judges nothing: those tries still wait their gaps and
// count toward the hour's cap, so the link doesn't churn.
func TestALinkWhoseOldConnectionKeepsClosingMidTrialDoesntChurn(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 3)
	f.add("A", "B")
	var mu sync.Mutex
	var opened []*lossyLink
	dials := f.dialLossyWith("A", "B", func(_ int, l *lossyLink) {
		mu.Lock()
		opened = append(opened, l)
		mu.Unlock()
	}, 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	defer ab.stop()
	defer ba.stop()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		// Once the traffic is on a candidate, the connections before it
		// close; one dialed since the count isn't touched.
		mu.Lock()
		before := opened[:max(len(opened)-1, 0)]
		mu.Unlock()
		if f.activeIsNewest("A", "B") {
			for _, l := range before {
				_ = l.Close()
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	if n := dials.Load(); n > 4 {
		t.Fatalf("%d dials in 3 s, want at most 4: the first and the hour's 3 tries", n)
	}
	if n := dials.Load(); n < 2 {
		t.Fatalf("%d dials, want a try at least", n)
	}
	if c, _ := f.redialsOf("A", "B"); c != (path.RedialCounts{}) {
		t.Fatalf("redials %+v, want none counted: no try was judged", c)
	}
}

// A fresh connection judged cleaner that closes before the traffic settles
// on it leaves the traffic on the lossy one: the try counts no better,
// and logs so. With the hour's wait after one no-better try, no second
// try follows.
func TestACleanerCandidateThatClosesInSettleCountsNoBetter(t *testing.T) {
	t.Parallel()
	var log lockedBuffer
	f := lossFabric(t, 0, 1, 100)
	f.opts.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	f.add("A", "B")
	dials := f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
		if n == 0 {
			return
		}
		l.fake = lossRule(1, 100).Window
		l.onRead = func(read int64) {
			if read == decisionRead {
				go func() { _ = l.Close() }()
			}
		}
	}, 0.05, 0)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	defer ab.stop()
	defer ba.stop()
	eventually(t, "the try counted kept", func() bool {
		c, _ := f.redialsOf("A", "B")
		return c == path.RedialCounts{Tried: 1, Kept: 1}
	})
	// A better verdict would allow the next try after 200 ms and two
	// lossy windows.
	time.Sleep(time.Second)
	if c, _ := f.redialsOf("A", "B"); c != (path.RedialCounts{Tried: 1, Kept: 1}) {
		t.Fatalf("redials %+v, want 1 tried and kept", c)
	}
	if n := dials.Load(); n != 2 {
		t.Fatalf("%d dials, want 2: the first and one try", n)
	}
	if l := log.lines("link kept: a fresh connection judged cleaner closed before the traffic settled on it"); len(l) != 1 {
		t.Fatalf("%d log lines for the try, want 1; kept: %q", len(l), log.lines("link kept: a fresh connection to its endpoint resent as much"))
	}
}

// A hand-back waits for the losing candidate's backlog: packets queued on
// it behind a slow write still go out before it is retired, so none is
// lost.
func TestAHandBackWaitsForTheLosersBacklog(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 1)
	// The candidate's writer stalls 200 ms; its probe replies wait behind
	// it, and the far end must not take it for dead meanwhile.
	f.opts.Response = path.Range{Min: 400 * time.Millisecond, Max: 500 * time.Millisecond}
	f.add("A", "B")
	cand := make(chan *lossyLink, 1)
	f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
		if n != 1 {
			return
		}
		l.fake, l.tag, l.stall = lossRule(3, 1).Window, "late", 200*time.Millisecond
		l.onRead = func(read int64) {
			// The judge decides on the next sample, 10 ms on: by then
			// the writer has stalled for 5 ms, packets queuing behind
			// it at one a millisecond.
			if read == decisionRead-1 {
				l.stallFrom.Store(time.Now().Add(5 * time.Millisecond).UnixNano())
			}
		}
		cand <- l
	}, 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	late := startSeqFlowEvery(t, "late", a, b, toB, time.Millisecond)
	back := startSeqFlow(t, "ba", b, a, got.ep)
	eventually(t, "the try handed back, and the candidate closed at both ends", func() bool {
		rc, _ := f.redialsOf("A", "B")
		_, here := f.links("A", "B")
		_, there := f.links("B", "A")
		return rc == path.RedialCounts{Tried: 1, Kept: 1} && here == 1 && there == 1
	})
	for _, fl := range []*seqFlow{late, back} {
		fl.stopSending(time.Second)
	}
	for _, fl := range []*seqFlow{late, back} {
		if m, sent := fl.missing(); len(m) > 0 {
			t.Fatalf("%s: %d of %d packets lost across the hand-back: %v", fl.tag, len(m), sent, m)
		}
	}
	if n := (<-cand).tagged.Load(); n < 2 {
		t.Fatalf("%d packets written on the candidate from its stall on, want the stalled one and a backlog", n)
	}
}

// When every candidate carries the traffic to its trial's end unjudged
// (the trial too short for its windows), each try counts no better: three
// tries, each moving the traffic, then the hour's wait.
func TestUnjudgedCandidatesStillStopTheTriesAfterThree(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 100)
	rule := lossRule(3, 100)
	rule.Trial = 60 * time.Millisecond
	f.opts = rule.Apply(f.opts)
	f.add("A", "B")
	dials := f.dialLossy("A", "B", 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	startFlow(t, a, b, toB)
	startFlow(t, b, a, got.ep)
	eventually(t, "three tries, each moving the traffic", func() bool {
		c, _ := f.redialsOf("A", "B")
		return c == path.RedialCounts{Tried: 3, Moved: 3}
	})
	// The waits after the three were 200, 400 and 800 ms: a fourth would
	// come within 1.6 s; the hour's wait holds it off.
	time.Sleep(2 * time.Second)
	if c, _ := f.redialsOf("A", "B"); c != (path.RedialCounts{Tried: 3, Moved: 3}) {
		t.Fatalf("redials %+v; want 3 tried and moved", c)
	}
	if n := dials.Load(); n != 4 {
		t.Fatalf("%d dials, want 4: the first and three tries", n)
	}
}

// A second link of the same credential that a node keeps beside the far
// end's own (a stream listener keeps two per credential, for redials) is
// retired once the newer has been up past a try's length, the far end's
// own link kept: the one this node sends on.
func TestAShadowLinkIsRetired(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.add("A", "B")
	dials := f.dialLossy("A", "B", 0)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)

	// The shadow holds A's credential and answers probes, but sends no
	// data.
	shadow, err := path.NewNode(id("A"), f.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shadow.Close() }()
	shadow.Update(path.Table{Links: []path.Link{{Node: id("B"), Endpoints: []path.Endpoint{{
		Transport: "reality", Dialer: f.tr, Address: "B/0", Config: transport.DialConfig{Credential: []byte("secret A>B/0")},
	}}}}})
	eventually(t, "B holds two links of A's credential", func() bool {
		_, n := f.links("B", "A")
		return n == 2
	})
	start := time.Now()
	var own time.Duration // A's own link's age at start: the older
	if s, _ := f.neighbor("B", "A"); len(s.Links) == 2 {
		own = max(s.Links[0].UpFor, s.Links[1].UpFor)
	}
	eventually(t, "B retires the shadow", func() bool {
		s, _ := f.neighbor("B", "A")
		return len(s.Links) == 1 && s.Links[0].UpFor > own+time.Since(start)-100*time.Millisecond
	})
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the shadow retired after %v, want within the 2 s rule and a watch", d)
	}
	ab.stop()
	ba.stop()
	keepSending(t, a, b, toB, "A's own link carries on")
	if n := dials.Load(); n != 1 {
		t.Fatalf("A dialed %d times, want once: its own link was never closed", n)
	}
}

// A try stops a return to a preferred endpoint that is still dialing:
// no third link opens beside the lossy one and its candidate, and the
// return follows once the try is over.
func TestATryAndAReturnTakeTurns(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.opts.PreferRetry = path.Range{Min: 20 * time.Millisecond, Max: 50 * time.Millisecond}
	f.add("A", "B")
	f.silence("A", "B/0", true)
	dials := new(atomic.Int64)
	f.dialEndpointsWith("A", "B", map[int]transport.Dialer{1: lossyDialer{tr: f.tr, shares: []float64{0.05, 0}, dials: dials}}, "udp", "reality")
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	startFlow(t, a, b, toB)
	startFlow(t, b, a, got.ep)
	eventually(t, "a try on the fallback", func() bool { return dials.Load() == 2 })
	f.silence("A", "B/0", false)
	most := 0
	eventually(t, "the link back on its preferred endpoint, alone", func() bool {
		active, n := f.links("A", "B")
		most = max(most, n)
		return active == 0 && n == 1
	})
	if most > 2 {
		t.Fatalf("%d links open at once, want at most the lossy one and one candidate", most)
	}
	if c, _ := f.redialsOf("A", "B"); c.Tried != 1 {
		t.Fatalf("redials %+v, want the one try", c)
	}
}

// The operator's settings replace the loss rule's defaults; zero ones
// leave them.
func TestTheOperatorsLossSettingsApply(t *testing.T) {
	off, threshold, gap, perHour := path.EffectiveLoss(path.Options{})
	if off || threshold != path.DefaultLossThreshold || gap != path.DefaultLossRedialMinWait || perHour != path.DefaultLossRedialsPerHour {
		t.Fatalf("defaults: off %t, threshold %v, gap %v, %d an hour", off, threshold, gap, perHour)
	}
	off, threshold, gap, perHour = path.EffectiveLoss(path.Options{LossRedial: path.LossRedial{Off: true, Threshold: 0.025, MinWait: 5 * time.Minute, MaxPerHour: 2}})
	if !off || threshold != 0.025 || gap != 5*time.Minute || perHour != 2 {
		t.Fatalf("set: off %t, threshold %v, gap %v, %d an hour", off, threshold, gap, perHour)
	}
}

// With redials off, a lossy link is judged and shows its share, but is
// never redialed.
func TestRedialsOffStillMeasure(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 4)
	f.opts.LossRedial.Off = true
	f.add("A", "B")
	dials := f.dialLossy("A", "B", 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	startFlow(t, a, b, toB)
	startFlow(t, b, a, got.ep)
	eventually(t, "the link judged lossy", func() bool {
		_, share := f.redialsOf("A", "B")
		return share > 0.049
	})
	time.Sleep(time.Second)
	if c, _ := f.redialsOf("A", "B"); c != (path.RedialCounts{}) || dials.Load() != 1 {
		t.Fatalf("redials %+v, %d dials; want none, 1", c, dials.Load())
	}
}

// inSettle reports whether the calling goroutine is in a hand-over's
// settle.
func inSettle() bool {
	buf := make([]byte, 64<<10)
	return bytes.Contains(buf[:runtime.Stack(buf, false)], []byte("path.(*Node).settle("))
}

// A fresh connection judged cleaner that closes at the moment settle's
// time is up leaves the traffic on the old link, which stays open: settle
// doesn't retire the only live link for a dead winner. The node's clock
// is stepped past settle's deadline in the same read of it, from settle,
// that finds the candidate closed.
func TestACleanerCandidateThatClosesAsSettleEndsLeavesTheOldLinkUp(t *testing.T) {
	t.Parallel()
	var log lockedBuffer
	f := lossFabric(t, 0, 3, 1)
	f.opts.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
	// settle's deadline (keepFallback) is 10 ms after the move.
	f.opts.PreferProof = time.Millisecond
	var armed atomic.Bool
	var offset atomic.Int64
	var cand atomic.Pointer[lossyLink]
	f.opts.Now = func() time.Time {
		if armed.Load() && inSettle() && armed.CompareAndSwap(true, false) {
			_ = cand.Load().Close()
			for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if _, n := f.links("A", "B"); n == 1 {
					break
				}
			}
			offset.Add(int64(10 * time.Millisecond))
		}
		return time.Now().Add(time.Duration(offset.Load()))
	}
	f.add("A", "B")
	dials := f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
		if n != 1 {
			return
		}
		l.fake = lossRule(3, 1).Window
		cand.Store(l)
		l.onRead = func(read int64) {
			if read == decisionRead {
				armed.Store(true)
			}
		}
	}, 0.05, 0)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
	eventually(t, "the try counted kept, the old link alone at both ends", func() bool {
		c, _ := f.redialsOf("A", "B")
		_, here := f.links("A", "B")
		_, there := f.links("B", "A")
		return c == path.RedialCounts{Tried: 1, Kept: 1} && here == 1 && there == 1
	})
	if armed.Load() {
		t.Fatal("the candidate was never closed in settle")
	}
	time.Sleep(500 * time.Millisecond)
	ab.stop()
	ba.stop()
	keepSending(t, a, b, toB, "on the old link")
	keepSending(t, b, a, got.ep, "back on the old link")
	if n := dials.Load(); n != 2 {
		t.Fatalf("%d dials, want 2: the old link was never closed", n)
	}
	if c, _ := f.redialsOf("A", "B"); c != (path.RedialCounts{Tried: 1, Kept: 1}) {
		t.Fatalf("redials %+v, want 1 tried and kept", c)
	}
	if l := log.lines("link kept: a fresh connection judged cleaner closed before the traffic settled on it"); len(l) != 1 {
		t.Fatalf("%d log lines for the try, want 1", len(l))
	}
}

// slowClose is an accepted link whose Close blocks for wait once it has
// closed, as reality's does waiting for the far end's close notify: the
// node's link is closing but not yet removed meanwhile.
type slowClose struct {
	transport.Link
	wait time.Duration
}

func (l *slowClose) Close() error {
	err := l.Link.Close()
	time.Sleep(l.wait)
	return err
}

// After a hand-back on a link older than the shadow bound, the accepting
// end's active link is the closing candidate until the far end's traffic
// draws it back: the shadow check run meanwhile keeps the old link, the
// only one left, rather than the closing one.
func TestAClosingActiveLinkDoesntMakeTheOldOneAShadow(t *testing.T) {
	t.Parallel()
	f := lossFabric(t, 0, 3, 1)
	f.opts = path.WatchEvery(f.opts, 20*time.Millisecond)
	shadow := lossRule(3, 1).Shadow
	var accepted atomic.Int64
	f.accepted = func(at string, l transport.Link) transport.Link {
		if at != "B" || accepted.Add(1) != 2 {
			return l
		}
		return &slowClose{Link: l, wait: 500 * time.Millisecond}
	}
	f.add("A", "B")
	// B is idle but for its status: reading it picks B's link to send on,
	// the candidate while A sends there. The reads stop before the
	// candidate is judged.
	var idle atomic.Bool
	dials := f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
		if n != 1 {
			return
		}
		l.fake = lossRule(3, 1).Window
		l.onRead = func(read int64) {
			if read == decisionRead-1 {
				idle.Store(true)
			}
		}
	}, 0.05, 0.05)
	a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
	toB := a.endpoint(t, "B")
	got := keepSending(t, a, b, toB, "hello")
	old := func(at, of string) bool {
		s, _ := f.neighbor(at, of)
		return len(s.Links) == 1 && s.Links[0].UpFor > shadow+100*time.Millisecond
	}
	eventually(t, "the link past the shadow bound at both ends", func() bool { return old("A", "B") && old("B", "A") })
	var onCandidate atomic.Bool
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		for !idle.Load() {
			if f.activeIsNewest("B", "A") {
				onCandidate.Store(true)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	ab := startSeqFlow(t, "ab", a, b, toB)
	eventually(t, "the try handed back at A", func() bool {
		rc, _ := f.redialsOf("A", "B")
		_, here := f.links("A", "B")
		return rc == path.RedialCounts{Tried: 1, Kept: 1} && here == 1
	})
	<-polled
	if !onCandidate.Load() {
		t.Fatal("B never sent on the candidate")
	}
	// B's candidate closes for its 500 ms; B's status isn't read, which
	// would pick the old link to send on.
	time.Sleep(time.Second)
	ab.stopSending(time.Second)
	if m, sent := ab.missing(); len(m) > 0 {
		t.Fatalf("%d of %d packets lost across the try: %v", len(m), sent, m)
	}
	if !old("A", "B") || !old("B", "A") {
		a, _ := f.neighbor("A", "B")
		b, _ := f.neighbor("B", "A")
		t.Fatalf("links %+v at A, %+v at B; want the first connection carrying on at both", a.Links, b.Links)
	}
	keepSending(t, b, a, got.ep, "back on the old link")
	if n := dials.Load(); n != 2 {
		t.Fatalf("%d dials, want 2: the first and one try", n)
	}
}

// A try whose old link closes before its candidate is up judges nothing,
// but it dialed: it counts toward the hour's cap and sets the wait, so
// the link that replaces the old one doesn't try again at once.
func TestATryWhoseOldLinkClosesBeforeTheCandidateIsUpCounts(t *testing.T) {
	for _, c := range []struct {
		name    string
		gap     time.Duration
		perHour int
	}{
		{"the hour's cap", 200 * time.Millisecond, 1},
		{"the wait", 5 * time.Second, 100},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := lossFabric(t, 0, 3, c.perHour)
			rule := lossRule(3, c.perHour)
			rule.Gap = c.gap
			f.opts = rule.Apply(f.opts)
			f.add("A", "B")
			var first atomic.Pointer[lossyLink]
			dials := f.dialLossyWith("A", "B", func(n int, l *lossyLink) {
				switch n {
				case 0:
					first.Store(l)
				case 1:
					// The old link closes, and is gone, before the
					// candidate is handed to the node.
					_ = first.Load().Close()
					for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
						if _, n := f.links("A", "B"); n == 0 {
							break
						}
					}
				}
			}, 0.05)
			a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
			toB := a.endpoint(t, "B")
			got := keepSending(t, a, b, toB, "hello")
			ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
			defer ab.stop()
			defer ba.stop()
			eventually(t, "the old link replaced after the try", func() bool { return dials.Load() == 3 && f.isUp("A", "B") })
			// The new link is as lossy: two windows of it come within
			// 1.5 s, and so would a try if the first didn't count.
			time.Sleep(1500 * time.Millisecond)
			if n := dials.Load(); n != 3 {
				t.Fatalf("%d dials, want 3: the first, the try, and the old link's replacement", n)
			}
			if rc, _ := f.redialsOf("A", "B"); rc != (path.RedialCounts{}) {
				t.Fatalf("redials %+v, want none counted: nothing was judged", rc)
			}
		})
	}
}
