package path

import (
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// An extremum keeps its best sample for two half windows: a better sample
// takes over at once, a worse one only once the halves have turned past
// the better. After a silence the next sample opens a half of its own and
// the half before stands beside it: one late sample doesn't discard a
// better one, a second late half does. Without samples the last ones
// stand.
func TestExtremumKeepsTheWindowsBest(t *testing.T) {
	const s = int64(time.Second)
	for _, c := range []struct {
		max   bool
		steps [][2]int64 // sample, at (s)
		want  []int64    // value after each
	}{
		{false, [][2]int64{{100, 1}, {50, 2}, {80, 6}, {90, 11}, {95, 12}, {120, 40}, {130, 46}}, []int64{100, 50, 50, 80, 80, 90, 120}},
		{true, [][2]int64{{100, 1}, {150, 2}, {80, 6}, {90, 11}, {70, 12}, {10, 40}, {5, 46}}, []int64{100, 150, 150, 90, 90, 90, 10}},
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

// Only a frame that expects an answer is timed, and only an ack within the
// answer window makes it a round trip: a reply or keepalive is acked
// whenever the far end next writes, and a late ack is the far end having
// had nothing to say. A timed frame left waiting past the window gives way
// to the next frame that expects an answer. A probe is answered at once,
// so its round trip always counts.
func TestPaceTimesOnlyPromptAnswers(t *testing.T) {
	const (
		ms = int64(time.Millisecond)
		r  = 1000 * ms
		at = 5000 * ms // node time 0 is no time
	)
	for _, c := range []struct {
		name string
		run  func(p *pace)
		want int64
	}{
		{"a frame that expects no answer", func(p *pace) {
			p.timeLocked(1, at, false, r)
			p.ackedLocked(1, 1, at+50*ms, r)
		}, 0},
		{"answered within the window", func(p *pace) {
			p.timeLocked(1, at, true, r)
			p.ackedLocked(1, 1, at+120*ms, r)
		}, 120 * ms},
		{"answered past the window", func(p *pace) {
			p.timeLocked(1, at, true, r)
			p.ackedLocked(1, 1, at+r+ms, r)
		}, 0},
		{"after a late answer the next frame is timed", func(p *pace) {
			p.timeLocked(1, at, true, r)
			p.ackedLocked(1, 1, at+8000*ms, r)
			p.timeLocked(2, at+8000*ms, true, r)
			p.ackedLocked(2, 2, at+8100*ms, r)
		}, 100 * ms},
		{"a timed frame waiting past the window gives way", func(p *pace) {
			p.timeLocked(1, at, true, r)
			p.timeLocked(2, at+500*ms, true, r)
			p.timeLocked(3, at+r+ms, true, r)
			p.ackedLocked(3, 3, at+r+91*ms, r)
		}, 90 * ms},
		{"a probe's reply, however late", func(p *pace) {
			p.probedLocked(1500*ms, at)
		}, 1500 * ms},
	} {
		var p pace
		c.run(&p)
		if got := p.rtt.value(); got != c.want {
			t.Errorf("%s: minimum round trip %v, want %v", c.name, time.Duration(got), time.Duration(c.want))
		}
	}
}

// The interval in which the transport changed its unsent bound isn't a
// rate sample: the socket took up the raise at once, which isn't the
// rate the link carries. The interval after it is.
func TestPaceRateSkipsTheBoundsUptake(t *testing.T) {
	const tick = int64(500 * time.Millisecond)
	var p pace
	p.rate.max = true
	p.bound(16384)
	var out uint64
	at := int64(0)
	step := func(sent uint64) {
		at += tick
		out += sent
		p.sampleRate(out, at)
	}
	step(0)
	step(500_000)
	p.bound(300_000)
	step(500_000 + 300_000 - 16384)
	if r := p.rate.value(); r != 1_000_000 {
		t.Fatalf("rate %d B/s over the interval the bound rose in, want 1000000 (the interval skipped)", r)
	}
	step(600_000)
	if r := p.rate.value(); r != 1_200_000 {
		t.Fatalf("rate %d B/s the interval after, want 1200000", r)
	}
}

// A watcher tick that comes sooner than paceMinInterval after the last
// sample (a ticker catching up) leaves its bytes to the next: a burst
// over a few milliseconds doesn't read as a rate.
func TestPaceRateIntervalsAreAtLeastAQuarterSecond(t *testing.T) {
	const ms = int64(time.Millisecond)
	var p pace
	p.rate.max = true
	p.sampleRate(0, 1000*ms)
	p.sampleRate(500_000, 1500*ms)
	p.sampleRate(800_000, 1510*ms)
	p.sampleRate(1_000_000, 2000*ms)
	if r := p.rate.value(); r != 1_000_000 {
		t.Fatalf("rate %d B/s, want 1000000: the 10 ms interval left to the next", r)
	}
}

// viewing is a pipe end that takes the path layer's views of its link.
type viewing struct {
	*pend
	mu    sync.Mutex
	views []transport.PathView
}

func (v *viewing) ObservePath(p transport.PathView) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.views = append(v.views, p)
	return 0, nil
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
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		x, y, ab, ba := h.pipe()
		ab.delay, ba.delay = 50*time.Millisecond, 50*time.Millisecond
		vx := &viewing{pend: x}
		la := h.a.addLink(transport.Identity{Node: h.b.id}, vx, true, "reality", 0, transport.Shaping{})
		lb := h.b.addLink(transport.Identity{Node: h.a.id}, y, false, "reality", -1, transport.Shaping{})
		h.until("the link up", 5*time.Second, func() bool { return la.up() && lb.up() }, nil)
		both := func() {
			data(la)
			data(lb)
		}
		h.run(4*time.Second, both)
		v := vx.last()
		t.Logf("view %+v, smoothed round trip %v", v, time.Duration(la.rtt.Load()))
		if v.MinRTT < 100*time.Millisecond || v.MinRTT > 100*time.Millisecond+2*h.step {
			t.Errorf("minimum round trip %v, want the path's 100 ms and at most two steps' wait for the ack", v.MinRTT)
		}
		if st := h.a.Neighbors()[0].Links[0]; st.MinRTT != v.MinRTT {
			t.Errorf("the link's status has a minimum round trip of %v, want its view's %v", st.MinRTT, v.MinRTT)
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
		// A sample lasts until the second half window after its own opens,
		// and the view is handed over every 500 ms.
		h.run(paceWindow+time.Second, both)
		if v := vx.last(); v.MinRTT < 350*time.Millisecond || v.MinRTT > 350*time.Millisecond+2*h.step {
			t.Errorf("minimum round trip %v a window after the way back slowed, want the path's 350 ms", v.MinRTT)
		}
	})
}

// The node's watcher hands every link's transport its view on its own
// tick, the dialled end's and the accepted end's alike.
func TestTheWatcherHandsEveryLinkItsView(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		x, y, _, _ := h.pipe()
		vx, vy := &viewing{pend: x}, &viewing{pend: y}
		la := h.a.addLink(transport.Identity{Node: h.b.id}, vx, true, "reality", 0, transport.Shaping{})
		lb := h.b.addLink(transport.Identity{Node: h.a.id}, vy, false, "reality", -1, transport.Shaping{})
		h.until("the link up", 5*time.Second, func() bool { return la.up() && lb.up() }, nil)
		pass(5 * time.Second)
		for _, c := range []struct {
			name string
			v    *viewing
		}{{"dialled", vx}, {"accepted", vy}} {
			c.v.mu.Lock()
			n := len(c.v.views)
			c.v.mu.Unlock()
			if n < 9 {
				t.Errorf("%s end: %d views in 5 s of 500 ms ticks, want about 10", c.name, n)
			}
		}
	})
}

// bounding is a pipe end whose transport reports an unsent bound, and a
// refusal at its first view.
type bounding struct {
	*pend
	n   int
	err error
}

func (b *bounding) ObservePath(transport.PathView) (int, error) {
	err := b.err
	b.err = nil
	return b.n, err
}

// A refusal of the unsent bound a link's transport reports is counted
// once, and logged without the socket's address. (The bound itself is
// the transport's to show: reality's Diag.)
func TestARefusedUnsentBoundIsCountedOnceAndLogged(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var log closeLog
		h := newHarness(t, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&log, nil)) })
		x, y, _, _ := h.pipe()
		refused := &net.OpError{Op: "raw-control", Net: "tcp",
			Source: net.TCPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.10:50123")), Err: errors.New("bad file descriptor")}
		bx := &bounding{pend: x, n: 65536, err: refused}
		la := h.a.addLink(transport.Identity{Node: h.b.id}, bx, true, "reality", 0, transport.Shaping{})
		h.b.addLink(transport.Identity{Node: h.a.id}, y, false, "reality", -1, transport.Shaping{})
		for range 3 {
			la.observe()
		}
		synctest.Wait() // the log is written to no more
		if got := h.a.Counters().UnsentBoundRefused; got != 1 {
			t.Errorf("%d refusals counted, want 1", got)
		}
		if !strings.Contains(log.b.String(), "refused its unsent bound") {
			t.Errorf("no refusal logged: %q", log.b.String())
		}
		if strings.Contains(log.b.String(), "192.0.2.10") || strings.Contains(log.b.String(), "50123") {
			t.Errorf("the refusal's log quotes the socket's address: %q", log.b.String())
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

// The view's current rate is the current half window's: once a link
// slows from 30 to 3 Mbit/s, or stops, it follows within a half window and
// a tick, where the window's highest stays.
func TestPaceCurrentRateFollowsADrop(t *testing.T) {
	const tick = int64(500 * time.Millisecond)
	const fast, slow = 30_000_000 / 8, 3_000_000 / 8
	for _, after := range []uint64{slow, 0} {
		var p pace
		p.rate.max = true
		if v := p.view(0); v.CurrentRate != 0 {
			t.Fatalf("current rate %d before a sample, want 0", v.CurrentRate)
		}
		var out uint64
		now := tick
		sample := func(rate uint64, d time.Duration) {
			for end := now + int64(d); now < end; now += tick {
				p.sampleRate(out, now)
				out += rate * uint64(tick) / uint64(time.Second)
			}
		}
		sample(fast, 12*time.Second)
		if v := p.view(0); v.CurrentRate != fast || v.SendRate != fast {
			t.Fatalf("current rate %d and send rate %d at %d B/s", v.CurrentRate, v.SendRate, fast)
		}
		sample(after, paceWindow/2+time.Duration(tick))
		if v := p.view(0); v.CurrentRate != after || v.SendRate != fast {
			t.Errorf("a half window and a tick after the rate fell to %d: current rate %d, want it; send rate %d, want %d still", after, v.CurrentRate, v.SendRate, fast)
		}
	}
}
