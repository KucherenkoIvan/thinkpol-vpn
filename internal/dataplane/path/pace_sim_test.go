package path

import (
	"math"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// paceSim is one link under the estimator (pace) and reality's rule
// (reality.NotSentFor), a millisecond at a time. The near end writes
// frames into a socket that takes a write while it holds fewer unsent
// bytes than the bound, as TCP_NOTSENT_LOWAT does; the socket sends at
// the path's rate, and its bytes reach the far end half the path's round
// trip later, plus a standing queue at the bottleneck. The far end
// replies to probes at once, acks with whatever it writes, and writes
// nothing else unless twoWay. The rate the estimator sees is the bytes
// written into the socket, sampled on the watcher's tick: a raised bound
// is taken up at once, as the kernel takes it.
type paceSim struct {
	rate float64       // bytes/s the path takes
	base time.Duration // the path's own round trip
	// standing is the bottleneck queue's extra one-way wait at a time
	// since the start (nil: none).
	standing func(at time.Duration) time.Duration
	// load is the bytes/s the near end has to send at a time since the
	// start: 0 none, +Inf all it can.
	load func(at time.Duration) float64
	// refill is how often the near end's writer gets to the socket.
	refill time.Duration
	// twoWay: the far end writes a frame every 10 ms (an inner TCP's
	// acks), acking what it read; otherwise only its probes and replies.
	twoWay bool
	// probeEvery is how often the near end probes at a time since the
	// start: liveness's idle wait, or under a one-way load its wait for
	// an answer.
	probeEvery func(at time.Duration) time.Duration
	// peerProbeEvery is how often the far end probes.
	peerProbeEvery time.Duration
	dur            time.Duration
}

// paceTick is one watcher tick of a paceSim run.
type paceTick struct {
	at     time.Duration
	bound  int
	view   transport.PathView
	unsent int
}

// paceRun is what a paceSim run saw.
type paceRun struct {
	ticks []paceTick
	// probeRTT is each of the near end's probes' round trip (probe to
	// reply), at the time it was sent.
	probeRTT []paceTick
}

func (s paceSim) run() paceRun {
	const (
		ms    = int64(time.Millisecond)
		frame = 1400
		// r is the answer window: Options.Response's default top, R
		// before it is measured and under load.
		r = int64(time.Second)
	)
	type sent struct {
		seq     uint32
		left    int
		probeAt int64 // a probe: when it was sent (probe()); 0 none
	}
	type toFar struct {
		at      int64
		seq     uint32
		probeAt int64
	}
	type toNear struct {
		at      int64
		ack     uint32
		probeAt int64 // the reply to a probe sent then
		probe   bool  // the far end's probe
	}
	var (
		p       pace
		run     paceRun
		sock    []sent
		unsent  int
		budget  float64
		farQ    []toFar
		nearQ   []toNear
		latest  uint32
		recv    uint32
		out     uint64
		owed    float64
		bound   = reality.NotSentAutoMin
		probes  []int64 // the near end's probes waiting to be written
		replies int     // replies to the far end's probes waiting
		nextOwn = 3 * int64(time.Second)
		nextFar = 7 * int64(time.Second)
	)
	p.rate.max = true
	half := int64(s.base / 2)
	write := func(now int64, probeAt int64, expects bool) {
		latest++
		sock = append(sock, sent{seq: latest, left: frame, probeAt: probeAt})
		unsent += frame
		out += frame
		p.timeLocked(latest, now, expects, r)
	}
	for now := int64(0); now < int64(s.dur); now += ms {
		at := time.Duration(now)
		for len(nearQ) > 0 && nearQ[0].at <= now {
			m := nearQ[0]
			nearQ = nearQ[1:]
			p.ackedLocked(m.ack, latest, now, r)
			switch {
			case m.probeAt != 0:
				p.probedLocked(now-m.probeAt, now)
				run.probeRTT = append(run.probeRTT, paceTick{at: time.Duration(m.probeAt), view: transport.PathView{MinRTT: time.Duration(now - m.probeAt)}})
			case m.probe:
				replies++
			}
		}
		for len(farQ) > 0 && farQ[0].at <= now {
			m := farQ[0]
			farQ = farQ[1:]
			recv = m.seq
			if m.probeAt != 0 {
				nearQ = append(nearQ, toNear{at: now + half, ack: recv, probeAt: m.probeAt})
			}
		}
		if s.twoWay && now%(10*ms) == 0 && recv != 0 {
			nearQ = append(nearQ, toNear{at: now + half, ack: recv})
		}
		if now >= nextFar {
			nearQ = append(nearQ, toNear{at: now + half, ack: recv, probe: true})
			nextFar += int64(s.peerProbeEvery)
		}
		if now >= nextOwn {
			probes = append(probes, now)
			nextOwn = now + int64(s.probeEvery(at))
		}
		load := s.load(at)
		if !math.IsInf(load, 1) {
			owed = min(owed+load/1000, 64*frame)
		}
		if now%int64(s.refill) == 0 {
			for unsent < bound && (len(probes) > 0 || replies > 0) {
				if len(probes) > 0 {
					write(now, probes[0], true)
					probes = probes[1:]
				} else {
					write(now, 0, false)
					replies--
				}
			}
			for unsent < bound && (math.IsInf(load, 1) || owed >= frame) {
				write(now, 0, true)
				owed -= frame
			}
		}
		budget += s.rate / 1000
		for len(sock) > 0 && budget > 0 {
			f := &sock[0]
			n := min(f.left, int(budget))
			if n == 0 {
				break
			}
			f.left -= n
			unsent -= n
			budget -= float64(n)
			if f.left == 0 {
				arrive := now + half
				if s.standing != nil {
					arrive += int64(s.standing(at))
				}
				farQ = append(farQ, toFar{at: arrive, seq: f.seq, probeAt: f.probeAt})
				sock = sock[1:]
			}
		}
		if len(sock) == 0 {
			budget = 0
		}
		if now%int64(500*time.Millisecond) == 0 {
			p.sampleRate(out, now)
			v := p.view(p.rtt.value())
			bound = reality.NotSentFor(bound, v)
			p.bound(bound)
			run.ticks = append(run.ticks, paceTick{at: at, bound: bound, view: v, unsent: unsent})
		}
	}
	return run
}

func every(d time.Duration) func(time.Duration) time.Duration {
	return func(time.Duration) time.Duration { return d }
}

// TestPaceAfterIdleUnderAOneWayUpload: a link idle for 17 s with only
// probes both ways, the far end's every 9 s and the near end's every 20 s,
// so the near end's reply to the far end's first probe is acked only by
// its second, 9 s later, the only sample in 13 s; then a saturating
// upload the far end answers only through its replies to the near end's
// probes, every second. The rate is the writes, the bound's take-up
// included. The bound settles within a step of a quarter of the rate
// times the path's true round trip (the fixed point is a third, since the
// probes wait behind the bound), and no probe waits past the answer
// window.
func TestPaceAfterIdleUnderAOneWayUpload(t *testing.T) {
	const (
		rate = 2_500_000 // 20 Mbit/s
		base = 100 * time.Millisecond
		idle = 17 * time.Second
	)
	run := paceSim{
		rate: rate, base: base, refill: time.Millisecond,
		load: func(at time.Duration) float64 {
			if at < idle {
				return 0
			}
			return math.Inf(1)
		},
		probeEvery: func(at time.Duration) time.Duration {
			if at < idle {
				return 20 * time.Second
			}
			return time.Second
		},
		peerProbeEvery: 9 * time.Second,
		dur:            idle + 60*time.Second,
	}.run()
	quarter := rate * base.Seconds() / 4
	for _, k := range run.ticks {
		if k.at < idle+5*time.Second {
			continue
		}
		if b := float64(k.bound); b > 1.5*quarter || b < quarter/1.5 {
			t.Fatalf("at %v the bound is %d (view %+v), want within a step of %.0f (rate × round trip ÷ 4)", k.at, k.bound, k.view, quarter)
		}
	}
	last := run.ticks[len(run.ticks)-1]
	t.Logf("bound %d, view %+v", last.bound, last.view)
	for _, pr := range run.probeRTT {
		if pr.view.MinRTT > time.Second {
			t.Fatalf("the probe sent at %v came back after %v, past the answer window", pr.at, pr.view.MinRTT)
		}
	}
}

// TestPaceUnderAGrowingQueue: two-way traffic at 100 Mbit/s and 100 ms
// while the bottleneck's standing queue grows for a minute, to 1.2 s each
// way, and never drains: no sample in any window comes without it. The
// minimum round trip then follows the path's growing round trip, and the
// bound a third of the rate times it: the bound grows with the path's
// queue, never by its own bytes, and its own wait stays under the answer
// window.
func TestPaceUnderAGrowingQueue(t *testing.T) {
	const (
		rate = 12_500_000
		base = 100 * time.Millisecond
	)
	standing := func(at time.Duration) time.Duration {
		return min(max(at-5*time.Second, 0)/50, 1200*time.Millisecond)
	}
	run := paceSim{
		rate: rate, base: base, refill: time.Millisecond, standing: standing, twoWay: true,
		load:           func(time.Duration) float64 { return math.Inf(1) },
		probeEvery:     every(20 * time.Second),
		peerProbeEvery: 20 * time.Second,
		dur:            70 * time.Second,
	}.run()
	var first, last int
	for _, k := range run.ticks {
		if k.at < 5*time.Second {
			continue
		}
		if first == 0 {
			first = k.bound
		}
		last = k.bound
		path := base + standing(k.at)
		if limit := 1.5 * rate * path.Seconds() / 3; float64(k.bound) > max(limit, reality.NotSentAutoMin) {
			t.Fatalf("at %v the bound is %d (view %+v), past a step over a third of rate × the path's round trip %v (%.0f)", k.at, k.bound, k.view, path, limit/1.5)
		}
		if wait := time.Duration(float64(k.bound) / rate * float64(time.Second)); wait > time.Second {
			t.Fatalf("at %v the bound holds %v of sending, past the answer window", k.at, wait)
		}
	}
	t.Logf("bound from %d to %d", first, last)
	if last < 2*first {
		t.Fatalf("the bound went from %d to %d under a queue that grew to %v: the minimum didn't follow the path", first, last, standing(70*time.Second))
	}
}

// TestPaceClimbsBackFromBelowCapacity: a link at 100 Mbit/s and 100 ms
// that carried 2 Mbit/s for 15 s (its bound at the floor, 16 KiB, which
// the path sends in 1.3 ms) and whose writer gets to the socket every
// 2 ms, so that at the floor it can't keep the path full: when the load
// saturates, the rate it reaches raises the bound, which raises the rate,
// up to within a step of a quarter of the rate times the round trip (or of
// a third, the fixed point when every sample waits behind the bound).
func TestPaceClimbsBackFromBelowCapacity(t *testing.T) {
	const (
		rate = 12_500_000
		base = 100 * time.Millisecond
		slow = 15 * time.Second
	)
	run := paceSim{
		rate: rate, base: base, refill: 2 * time.Millisecond, twoWay: true,
		load: func(at time.Duration) float64 {
			if at < slow {
				return 250_000
			}
			return math.Inf(1)
		},
		probeEvery:     every(20 * time.Second),
		peerProbeEvery: 20 * time.Second,
		dur:            slow + 15*time.Second,
	}.run()
	quarter, third := rate*base.Seconds()/4, rate*base.Seconds()/3
	for _, k := range run.ticks {
		if k.at == slow-time.Second && k.bound != reality.NotSentAutoMin {
			t.Fatalf("at %v, under 2 Mbit/s, the bound is %d, want the floor", k.at, k.bound)
		}
		if k.at >= slow+10*time.Second && (float64(k.bound) < quarter/1.5 || float64(k.bound) > 1.5*third) {
			t.Fatalf("at %v, saturating, the bound is %d (view %+v), want within a step of %.0f to %.0f", k.at, k.bound, k.view, quarter, third)
		}
	}
}
