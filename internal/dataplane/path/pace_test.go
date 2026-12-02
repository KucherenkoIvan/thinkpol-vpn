package path

import (
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// An extremum keeps its best sample for half a window to a whole one: a
// better sample takes over at once, a worse one only once the halves have
// turned past the better, and after a silence of a window the next sample
// stands alone. Without samples the last ones stand.
func TestExtremumKeepsTheWindowsBest(t *testing.T) {
	const s = int64(time.Second)
	for _, c := range []struct {
		max   bool
		steps [][2]int64 // sample, at (s)
		want  []int64    // value after each
	}{
		{false, [][2]int64{{100, 1}, {50, 2}, {80, 6}, {90, 11}, {95, 12}, {120, 40}}, []int64{100, 50, 50, 80, 80, 120}},
		{true, [][2]int64{{100, 1}, {150, 2}, {80, 6}, {90, 11}, {70, 12}, {10, 40}}, []int64{100, 150, 150, 90, 90, 10}},
	} {
		e := extremum{max: c.max}
		if v := e.value(); v != 0 {
			t.Fatalf("max %v: %d before any sample, want 0", c.max, v)
		}
		for i, st := range c.steps {
			e.add(st[0], st[1]*s)
			if v := e.value(); v != c.want[i] {
				t.Errorf("max %v: after %d at %ds the value is %d, want %d", c.max, st[0], st[1], v, c.want[i])
			}
		}
	}
}

// TestPaceDoesNotRunAway closes the loop the bound sits in: every round
// trip the link measures includes the unsent bytes the bound let the
// kernel hold (bound ÷ rate), and most include a standing queue that
// grows for the whole run, as the smoothed round trip under load does; one
// sample in eight comes when the standing queue drained. The bound
// settles at the fixed point of a quarter of the product, a third of the
// rate times the base round trip, and stays there however far the
// smoothed round trip grows.
func TestPaceDoesNotRunAway(t *testing.T) {
	const (
		rate = 12_500_000 // bytes/s: 100 Mbit/s
		base = 100 * time.Millisecond
		tick = 500 * time.Millisecond
	)
	var p pace
	p.rate.max = true
	bound, srtt := transport.NotSentAutoMin, base
	var out uint64
	settled := 0
	for i := 1; i <= 1200; i++ {
		now := int64(i) * int64(tick)
		standing := time.Duration(i) * 2 * time.Millisecond // up to 2.4 s
		for s := range 8 {
			rtt := base + time.Duration(float64(bound)/rate*float64(time.Second))
			if s != 0 || i%8 != 0 {
				rtt += standing
			}
			p.rtt.add(int64(rtt), now)
			srtt = (7*srtt + rtt) / 8
		}
		out += uint64(rate * tick.Seconds())
		p.sampleRate(out, now)
		bound = transport.NotSentFor(bound, transport.PathView{SendRate: uint64(p.rate.value()), MinRTT: time.Duration(p.rtt.value())})
		if i > 200 {
			settled = max(settled, bound)
		}
	}
	fixed := rate * base.Seconds() / 3
	t.Logf("bound settled at most %d, ended %d; fixed point %.0f; smoothed round trip %v", settled, bound, fixed, srtt)
	if float64(settled) > 1.5*fixed || float64(bound) < fixed/1.5 {
		t.Errorf("the bound reached %d and ended at %d, want within a step of %.0f (a third of rate × base round trip)", settled, bound, fixed)
	}
	if srtt < 2*time.Second {
		t.Fatalf("the smoothed round trip ended at %v: the run didn't load the link", srtt)
	}
	if bySRTT := float64(rate) * srtt.Seconds() / 4; bySRTT < 10*fixed {
		t.Fatalf("a quarter of rate × the smoothed round trip is %.0f, too close to %.0f to tell them apart", bySRTT, fixed)
	}
}

// viewing is a pipe end that takes the path layer's views of its link.
type viewing struct {
	*pend
	mu    sync.Mutex
	views []transport.PathView
}

func (v *viewing) ObservePath(p transport.PathView) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.views = append(v.views, p)
}

func (v *viewing) last() transport.PathView {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.views) == 0 {
		return transport.PathView{}
	}
	return v.views[len(v.views)-1]
}

// TestPaceMeasuresTheLink: a link 50 ms each way carrying data both ways
// gives its transport a view of the rate the node writes at and a
// minimum round trip of the path's 100 ms (plus the far end's wait to
// write its ack), from the frames' own acks. When the way back slows to
// 300 ms the smoothed round trip follows at once, the minimum only once
// the window has turned.
func TestPaceMeasuresTheLink(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		x, y, ab, ba := h.pipe()
		ab.delay, ba.delay = 50*time.Millisecond, 50*time.Millisecond
		vx := &viewing{pend: x}
		la := h.a.addLink(h.b.id, vx, true, "reality", 0, transport.Shaping{})
		lb := h.b.addLink(h.a.id, y, false, "reality", -1, transport.Shaping{})
		h.until("the link up", 5*time.Second, func() bool { return la.up() && lb.up() && la.acking() && lb.acking() }, nil)
		var observed time.Duration
		both := func() {
			data(la)
			data(lb)
			if e := h.elapsed(); e-observed >= 500*time.Millisecond {
				observed = e
				la.observe(la.node.now())
			}
		}
		h.run(4*time.Second, both)
		v := vx.last()
		t.Logf("view %+v, smoothed round trip %v", v, time.Duration(la.rtt.Load()))
		if v.MinRTT < 100*time.Millisecond || v.MinRTT > 100*time.Millisecond+2*h.step {
			t.Errorf("minimum round trip %v, want the path's 100 ms and at most two steps' wait for the ack", v.MinRTT)
		}
		// A frame of HeaderSize+100 bytes a step, probes aside.
		perStep := float64(HeaderSize+100) / h.step.Seconds()
		if r := float64(v.SendRate); r < perStep || r > 1.5*perStep {
			t.Errorf("send rate %.0f B/s, want about %.0f", r, perStep)
		}

		ba.mu.Lock()
		ba.delay = 300 * time.Millisecond
		ba.mu.Unlock()
		h.run(4*time.Second, both)
		if v := vx.last(); v.MinRTT > 100*time.Millisecond+2*h.step {
			t.Errorf("minimum round trip %v within the window of the 100 ms ones, want it kept", v.MinRTT)
		}
		h.run(paceWindow, both)
		if v := vx.last(); v.MinRTT < 350*time.Millisecond || v.MinRTT > 350*time.Millisecond+2*h.step {
			t.Errorf("minimum round trip %v a window after the way back slowed, want the path's 350 ms", v.MinRTT)
		}
	})
}

// The node's watcher hands every link's transport its view on its own
// tick, the dialled end's and the accepted end's alike.
func TestTheWatcherHandsEveryLinkItsView(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHarness(t, func(o *Options) { o.watchEvery = 100 * time.Millisecond })
		x, y, _, _ := h.pipe()
		vx, vy := &viewing{pend: x}, &viewing{pend: y}
		la := h.a.addLink(h.b.id, vx, true, "reality", 0, transport.Shaping{})
		lb := h.b.addLink(h.a.id, vy, false, "reality", -1, transport.Shaping{})
		h.until("the link up", 5*time.Second, func() bool { return la.up() && lb.up() }, nil)
		time.Sleep(time.Second)
		for _, c := range []struct {
			name string
			v    *viewing
		}{{"dialled", vx}, {"accepted", vy}} {
			c.v.mu.Lock()
			n := len(c.v.views)
			c.v.mu.Unlock()
			if n < 5 {
				t.Errorf("%s end: %d views in a second of 100 ms ticks, want about 10", c.name, n)
			}
		}
	})
}

// The rate handed over is the highest of the watcher's samples in the
// window, not the latest: a lull between bursts doesn't shrink it, a
// window of silence does.
func TestPaceRateIsTheWindowsHighest(t *testing.T) {
	const tick = int64(500 * time.Millisecond)
	var p pace
	p.rate.max = true
	var out uint64
	for i, sent := range []uint64{0, 500_000, 50_000, 0, 50_000} {
		out += sent
		p.sampleRate(out, int64(i+1)*tick)
	}
	if r := p.rate.value(); r != 1_000_000 {
		t.Fatalf("rate %d B/s after a burst of 1 MB/s and a lull, want 1000000", r)
	}
	for i := 6; i <= 6+int(paceWindow/time.Duration(tick)); i++ {
		p.sampleRate(out, int64(i)*tick)
	}
	if r := p.rate.value(); r != 0 {
		t.Fatalf("rate %d B/s after a window of silence, want 0", r)
	}
}
