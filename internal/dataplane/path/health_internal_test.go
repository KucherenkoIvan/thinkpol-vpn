package path

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// windowsLink is a link whose transport judges its counters' reads by
// reality's loss windows, as reality's links do: every read of the
// counters goes into them.
type windowsLink struct {
	transport.Link
	s   transport.Resends
	now *time.Time
	w   reality.LossWindows
}

func (l *windowsLink) Resends() (transport.Resends, bool) {
	l.w.Add(l.s, *l.now)
	return l.s, true
}

func (l *windowsLink) Health() transport.Report { return l.w.Report() }

// The loss rule's numbers are reality's, until TP-323 drops path's meter.
func TestTheLossRulesDefaultsAreRealitys(t *testing.T) {
	d := lossTuning{}.withDefaults()
	if d.threshold != reality.DefaultLossThreshold || d.window != reality.DefaultLossWindow ||
		d.windowAge != reality.DefaultLossWindowAge || d.windows != reality.DefaultLossRun {
		t.Fatalf("path's loss rule %v, %d bytes, %v, %d in a row; reality's %v, %d, %v, %d", d.threshold, d.window, d.windowAge, d.windows,
			reality.DefaultLossThreshold, reality.DefaultLossWindow, reality.DefaultLossWindowAge, reality.DefaultLossRun)
	}
}

// reality's loss windows and the dial loop's meter and run, fed as hold
// and a judge feed them (lossWatch.sample on every tick, a fresh watch
// and run whenever hold takes the link on again: a judge's candidate
// kept, a hand-back), judge the same windows at the same share for the
// link's life, so hold never sees the meter's run call for a try the
// transport doesn't call degraded. After the run starts over, a try waits
// for the run at most lossTuning.windows windows while the transport
// already reads degraded. Reads come in random sizes and shares, at the
// sample period, after a pause past the window's age, or with no data
// sent (no read).
func TestTheTransportsLossWindowsAgreeWithTheMeter(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2))
	var degradedSeen, healthySeen, waitedSeen int
	for run := range 200 {
		clock := time.Unix(1_000_000, 0)
		n := &Node{start: clock}
		n.opts.Now = func() time.Time { return clock }
		n.opts.loss = lossTuning{perHour: 1 << 30}.withDefaults()
		tl := &windowsLink{now: &clock}
		l := &link{tl: tl}
		rd := &redials{t: n.opts.loss}
		w := n.watchLoss()
		sinceReset, judged := 0, 0
		percent := []uint64{0, 1, 3, 4, 5, 10}
		for step := range 400 {
			switch rng.IntN(40) {
			case 0:
				clock = clock.Add(61 * time.Second)
			case 1:
				w = n.rewatch(w, rd)
				sinceReset = 0
			}
			clock = clock.Add(2 * time.Second)
			if rng.IntN(10) > 0 {
				inc := uint64(rng.IntN(300)) * 1000
				tl.s.Sent, tl.s.Resent = tl.s.Sent+inc, tl.s.Resent+inc*percent[rng.IntN(len(percent))]/100
				l.dataOut.Add(1)
			}
			before := tl.w.Report()
			share, done := w.sample(n, l)
			try := done && rd.shouldTry(share, n.now())
			h := l.pullHealth()
			if !done {
				if h != before {
					t.Fatalf("run %d step %d: the transport's verdict changed from %v to %v on a read the meter judged no window on", run, step, before, h)
				}
				continue
			}
			judged++
			sinceReset++
			if got, ok := tl.w.Share(); !ok || got != share {
				t.Fatalf("run %d step %d: the transport's window share %v (%v), the meter's %v", run, step, got, ok, share)
			}
			degraded := h.Health == transport.Degraded
			switch {
			case try && !degraded:
				t.Fatalf("run %d step %d, share %v: the meter's run tries, the transport reads %v", run, step, share, h)
			case degraded && !try && sinceReset >= n.opts.loss.windows:
				t.Fatalf("run %d step %d, share %v: degraded, no try %d windows after the run started over", run, step, share, sinceReset)
			case degraded && !try:
				waitedSeen++
			case degraded:
				degradedSeen++
			default:
				healthySeen++
			}
		}
		w.stop()
		if judged < 10 {
			t.Fatalf("run %d judged %d windows: the reads don't exercise the rule", run, judged)
		}
	}
	if degradedSeen < 100 || healthySeen < 100 || waitedSeen < 10 {
		t.Fatalf("%d degraded verdicts with a try, %d healthy, %d waiting for the run: the reads don't exercise them all", degradedSeen, healthySeen, waitedSeen)
	}
}
