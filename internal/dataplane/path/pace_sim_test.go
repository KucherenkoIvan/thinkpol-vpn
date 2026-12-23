package path

import (
	"math"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// paceSim is one link under the estimator (pace) and reality's rule
// (reality.NotSentFor) at both its ends, a millisecond at a time. Each end
// writes frames into its own socket, which takes a write while it holds
// fewer unsent bytes than that end's bound, as TCP_NOTSENT_LOWAT does; a
// socket sends at the path's rate, and its bytes reach the other end half
// the path's round trip later, plus the bottleneck's standing queue. A
// frame carries the ack of what its end had read when it was written, so
// an ack waits behind its own end's bound too. An end replies to a probe
// with the next frame it writes. The rate an end's estimator sees is the
// bytes written into its socket, sampled on the watcher's tick: a raised
// bound is taken up at once, as the kernel takes it.
type paceSim struct {
	rate float64       // bytes/s the path takes, each way
	base time.Duration // the path's own round trip
	// standing is the bottleneck queue's extra one-way wait, each way, at
	// a time since the start (nil: none).
	standing func(at time.Duration) time.Duration
	// load and farLoad are the bytes/s the near and the far end have to
	// send at a time since the start: 0 (or a nil farLoad) none, +Inf all
	// they can.
	load, farLoad func(at time.Duration) float64
	// refill is how often the near end's writer gets to the socket; the
	// far end's gets to it every millisecond.
	refill time.Duration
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
	ticks, farTicks []paceTick
	// probeRTT is each of the near end's probes' round trip (probe to
	// reply), at the time it was sent.
	probeRTT []paceTick
}

// paceFrame is a frame in a paceSim socket, or on the path.
type paceFrame struct {
	seq, ack uint32
	left     int
	at       int64 // on the path: when it arrives
	probeAt  int64 // a probe: when it was sent; 0 none
	replyTo  int64 // a reply: when the probe it answers was sent; 0 none
}

// paceEnd is one end of a paceSim link.
type paceEnd struct {
	p            pace
	sock, inbox  []paceFrame
	unsent       int
	budget, owed float64
	latest, recv uint32
	out          uint64
	bound        int
	probes       []int64 // its probes waiting to be written
	replies      []int64 // the other end's probes waiting for a reply
	nextProbe    int64
	load         func(time.Duration) float64
	refill       int64
	probeEvery   func(time.Duration) time.Duration
	ticks        []paceTick
	probeRTT     []paceTick
}

func (s paceSim) run() paceRun {
	const (
		ms    = int64(time.Millisecond)
		frame = 1400
		// r is the answer window: Options.Response's default top, R
		// before it is measured and under load.
		r = int64(time.Second)
	)
	none := func(time.Duration) float64 { return 0 }
	near := &paceEnd{bound: reality.NotSentAutoMin, nextProbe: 3 * int64(time.Second), load: s.load, refill: int64(s.refill), probeEvery: s.probeEvery}
	far := &paceEnd{bound: reality.NotSentAutoMin, nextProbe: 7 * int64(time.Second), load: s.farLoad, refill: ms, probeEvery: every(s.peerProbeEvery)}
	if far.load == nil {
		far.load = none
	}
	half := int64(s.base / 2)
	step := func(e, o *paceEnd, now int64) {
		at := time.Duration(now)
		for len(e.inbox) > 0 && e.inbox[0].at <= now {
			m := e.inbox[0]
			e.inbox = e.inbox[1:]
			e.recv = m.seq
			e.p.ackedLocked(m.ack, e.latest, now, r)
			if m.replyTo != 0 {
				e.p.probedLocked(now-m.replyTo, now)
				e.probeRTT = append(e.probeRTT, paceTick{at: time.Duration(m.replyTo), view: transport.PathView{MinRTT: time.Duration(now - m.replyTo)}})
			}
			if m.probeAt != 0 {
				e.replies = append(e.replies, m.probeAt)
			}
		}
		if now >= e.nextProbe {
			e.probes = append(e.probes, now)
			e.nextProbe = now + int64(e.probeEvery(at))
		}
		load := e.load(at)
		if !math.IsInf(load, 1) {
			e.owed = min(e.owed+load/1000, 64*frame)
		}
		write := func(f paceFrame, expects bool) {
			e.latest++
			f.seq, f.ack, f.left = e.latest, e.recv, frame
			e.sock = append(e.sock, f)
			e.unsent += frame
			e.out += frame
			e.p.timeLocked(e.latest, now, expects, r)
		}
		if now%e.refill == 0 {
			for e.unsent < e.bound && (len(e.probes) > 0 || len(e.replies) > 0) {
				if len(e.probes) > 0 {
					write(paceFrame{probeAt: e.probes[0]}, true)
					e.probes = e.probes[1:]
				} else {
					write(paceFrame{replyTo: e.replies[0]}, false)
					e.replies = e.replies[1:]
				}
			}
			for e.unsent < e.bound && (math.IsInf(load, 1) || e.owed >= frame) {
				write(paceFrame{}, true)
				e.owed -= frame
			}
		}
		e.budget += s.rate / 1000
		for len(e.sock) > 0 && e.budget > 0 {
			f := &e.sock[0]
			n := min(f.left, int(e.budget))
			if n == 0 {
				break
			}
			f.left -= n
			e.unsent -= n
			e.budget -= float64(n)
			if f.left == 0 {
				f.at = now + half
				if s.standing != nil {
					f.at += int64(s.standing(at))
				}
				o.inbox = append(o.inbox, *f)
				e.sock = e.sock[1:]
			}
		}
		if len(e.sock) == 0 {
			e.budget = 0
		}
		if now%int64(500*time.Millisecond) == 0 {
			e.p.sampleRate(e.out, now)
			v := e.p.view(e.p.rtt.value())
			e.bound = reality.NotSentFor(e.bound, v)
			e.p.bound(e.bound)
			e.ticks = append(e.ticks, paceTick{at: at, bound: e.bound, view: v, unsent: e.unsent})
		}
	}
	near.p.rate.max, far.p.rate.max = true, true
	for now := int64(0); now < int64(s.dur); now += ms {
		step(near, far, now)
		step(far, near, now)
	}
	return paceRun{ticks: near.ticks, farTicks: far.ticks, probeRTT: near.probeRTT}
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
// probes wait behind the bound; the far end's own bound stays at the
// floor, as it writes only replies), and no probe waits past the answer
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

func saturating(time.Duration) float64 { return math.Inf(1) }

// TestPaceUnderAGrowingQueue: both ends saturating at 20 Mbit/s and
// 100 ms while the bottleneck's standing queue grows for 30 s, to 150 ms
// each way, and never drains: no sample in any window comes without it.
// Each end's minimum round trip then follows the path's growing round
// trip, and its bound, within a step, a half of the rate times it (the
// fixed point under a two-way load, where an ack waits behind the far
// end's bound too): the bound grows with the path's queue, never by its
// own bytes, and its own wait stays under the answer window.
func TestPaceUnderAGrowingQueue(t *testing.T) {
	const (
		rate = 2_500_000
		base = 100 * time.Millisecond
	)
	standing := func(at time.Duration) time.Duration {
		return min(max(at-5*time.Second, 0)/200, 150*time.Millisecond)
	}
	run := paceSim{
		rate: rate, base: base, refill: time.Millisecond, standing: standing,
		load: saturating, farLoad: saturating,
		probeEvery:     every(time.Second),
		peerProbeEvery: time.Second,
		dur:            60 * time.Second,
	}.run()
	for end, ticks := range map[string][]paceTick{"near": run.ticks, "far": run.farTicks} {
		var first, last int
		for _, k := range ticks {
			if k.at < 5*time.Second {
				continue
			}
			if first == 0 {
				first = k.bound
			}
			last = k.bound
			path := base + 2*standing(k.at)
			if limit := 1.5 * rate * path.Seconds() / 2; float64(k.bound) > max(limit, reality.NotSentAutoMin) {
				t.Fatalf("%s end at %v: the bound is %d (view %+v), past a step over half of rate × the path's round trip %v (%.0f)", end, k.at, k.bound, k.view, path, limit/1.5)
			}
			if wait := time.Duration(float64(k.bound) / rate * float64(time.Second)); wait > time.Second {
				t.Fatalf("%s end at %v: the bound holds %v of sending, past the answer window", end, k.at, wait)
			}
		}
		t.Logf("%s end: bound from %d to %d", end, first, last)
		if last < 2*first {
			t.Fatalf("%s end: the bound went from %d to %d under a queue that grew to %v each way: the minimum didn't follow the path", end, first, last, standing(60*time.Second))
		}
	}
}

// TestPaceAfterAQueueDrains: the near end, or both, saturating while the
// bottleneck's standing queue grows to 300 ms each way and then goes, for good or to
// come back as a sawtooth up to 80 ms (a loss-based sender's queue at the
// bottleneck). A writer's bound climbs with the queue and, once it drains, comes down
// to the rule's fixed point: a third of rate × the path's own round trip, or a half
// under a two-way load, a sawtooth's shortest round trips adding a little. It stays
// there: it doesn't run away, and doesn't sink below a fifth.
func TestPaceAfterAQueueDrains(t *testing.T) {
	const (
		base  = 100 * time.Millisecond
		drain = 30 * time.Second
	)
	for _, mbit := range []float64{8, 100} {
		for _, twoWay := range []bool{false, true} {
			for _, sawtooth := range []bool{false, true} {
				rate, fixed := mbit*1e6/8, 1./3
				s := paceSim{
					rate: rate, base: base, refill: time.Millisecond, load: saturating,
					probeEvery: every(time.Second), peerProbeEvery: 9 * time.Second,
					dur: drain + 60*time.Second,
					standing: func(at time.Duration) time.Duration {
						switch {
						case at < drain:
							return min(max(at-5*time.Second, 0)/20, 300*time.Millisecond)
						case sawtooth:
							return at % (7 * time.Second) * 80 / 7000
						}
						return 0
					},
				}
				if twoWay {
					s.farLoad, s.peerProbeEvery, fixed = saturating, time.Second, 1./2
				}
				most := fixed * 1.05
				if sawtooth {
					most = fixed * 1.3
				}
				run := s.run()
				ends := map[string][]paceTick{"near": run.ticks}
				if twoWay {
					ends["far"] = run.farTicks
				}
				bdp := rate * base.Seconds()
				for end, ticks := range ends {
					climbed, least, highest := 0., math.Inf(1), 0.
					for _, k := range ticks {
						b := float64(k.bound) / bdp
						if k.at < drain {
							climbed = max(climbed, b)
						}
						if k.at >= drain+20*time.Second {
							least, highest = min(least, b), max(highest, b)
						}
					}
					if climbed < 2*fixed || least < 0.2 || highest > most {
						t.Errorf("%g Mbit/s, two-way %v, sawtooth %v, %s end: the bound climbed to %.2f × rate × round trip and, drained, kept to %.2f–%.2f; want at least %.2f, then 0.20–%.2f",
							mbit, twoWay, sawtooth, end, climbed, least, highest, 2*fixed, most)
					}
				}
			}
		}
	}
}

// TestPaceClimbsBackFromBelowCapacity: a link at 100 Mbit/s and 100 ms
// that carried 2 Mbit/s for 15 s each way (its bound at the floor, 16 KiB,
// which the path sends in 1.3 ms) and whose writer gets to the socket
// every 2 ms, so that at the floor it can't keep the path full: when both
// ends' load saturates, the rate it reaches raises the bound, which raises
// the rate, up to within a step of a quarter of the rate times the round
// trip (or of a half, the fixed point when every sample waits behind both
// ends' bounds).
func TestPaceClimbsBackFromBelowCapacity(t *testing.T) {
	const (
		rate = 12_500_000
		base = 100 * time.Millisecond
		slow = 15 * time.Second
	)
	load := func(at time.Duration) float64 {
		if at < slow {
			return 250_000
		}
		return math.Inf(1)
	}
	run := paceSim{
		rate: rate, base: base, refill: 2 * time.Millisecond,
		load: load, farLoad: load,
		probeEvery:     every(20 * time.Second),
		peerProbeEvery: 20 * time.Second,
		dur:            slow + 15*time.Second,
	}.run()
	quarter, half := rate*base.Seconds()/4, rate*base.Seconds()/2
	for _, k := range run.ticks {
		if k.at == slow-time.Second && k.bound != reality.NotSentAutoMin {
			t.Fatalf("at %v, under 2 Mbit/s, the bound is %d, want the floor", k.at, k.bound)
		}
		if k.at >= slow+10*time.Second && (float64(k.bound) < quarter/1.5 || float64(k.bound) > 1.5*half) {
			t.Fatalf("at %v, saturating, the bound is %d (view %+v), want within a step of %.0f to %.0f", k.at, k.bound, k.view, quarter, half)
		}
	}
}
