package path

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// The bounds below are docs/design/path-liveness.md's, on an unshaped
// link unless a test says otherwise: S from 0.5 s to 1.5 s, R from 250 ms
// (the fake clock's round trips are near zero) to 1 s when a test pins
// it there, T = 2·500 ms + D + R.

// slowest pins every draw at its top and R at 1 s: the design's worst
// cases.
func slowest(o *Options) {
	o.Rand = constRand(0xff)
	o.Response = Range{time.Second, time.Second}
}

// near checks got against want, give or take tol.
func near(t *testing.T, what string, got, want, tol time.Duration) {
	t.Helper()
	if got < want-tol || got > want+tol {
		t.Errorf("%s after %v, want %v ± %v", what, got, want, tol)
	}
}

// closedAfterAnswer steps the clock until l closes and returns how long
// after its latest answer that was.
func (h *harness) closedAfterAnswer(l *link, limit time.Duration, each func()) time.Duration {
	h.t.Helper()
	var at time.Duration
	h.until("the link closed", limit, func() bool {
		if l.closed() {
			return true
		}
		at = h.sinceAnswer(l) + h.step
		return false
	}, each)
	return at
}

// lose makes each wire lose every frame from now on.
func lose(ws ...*wire) {
	for _, w := range ws {
		w.mu.Lock()
		w.lost = true
		w.mu.Unlock()
	}
}

// Under two-way traffic acks prove both directions: no probe goes either
// way, across seq's wrap too.
func TestBusyLinksSendNoProbes(t *testing.T) {
	for _, r := range []struct {
		name string
		rand constRand
	}{{"seq from 0", 0x00}, {"seq from 2³²-1", 0xff}} {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, func(o *Options) { o.Rand = r.rand })
				la, lb, ab, ba := h.link("udp", transport.Shaping{})
				from := h.elapsed()
				h.run(30*time.Second, func() { data(la); data(lb) })
				if n := probes(ab, from) + probes(ba, from); n != 0 {
					t.Fatalf("%d probes under two-way traffic", n)
				}
				if !la.up() || !lb.up() {
					t.Fatal("the link went down under two-way traffic")
				}
			})
		})
	}
}

// The control counters count liveness's own frames, written and read, and
// nothing else: two-way traffic moves neither, an idle exchange moves
// both by the probes and replies on the wires.
func TestControlCountersCountOnlyLivenessFrames(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		la, lb, ab, ba := h.link("udp", transport.Shaping{})
		counted := func() (sent, read uint64) {
			a, b := la.node.Counters(), lb.node.Counters()
			return a.ControlSent + b.ControlSent, a.ControlReceived + b.ControlReceived
		}
		control := func(from time.Duration) uint64 {
			n := uint64(0)
			for _, w := range []*wire{ab, ba} {
				for _, k := range kinds(w, from) {
					if k[0] == kindProbe || k[0] == kindProbeReply {
						n++
					}
				}
			}
			return n
		}
		sent0, read0 := counted()
		h.run(10*time.Second, func() { data(la); data(lb) })
		if sent, read := counted(); sent != sent0 || read != read0 {
			t.Fatalf("two-way traffic moved the control counters: sent %d → %d, read %d → %d", sent0, sent, read0, read)
		}
		from := h.elapsed()
		h.until("an idle exchange", 30*time.Second, func() bool { return probes(ab, from)+probes(ba, from) > 0 }, nil)
		h.run(time.Second, nil) // the reply is read
		want := control(from)
		if sent, read := counted(); want == 0 || sent-sent0 != want || read-read0 != want {
			t.Fatalf("after an idle exchange of %d probes and replies: sent %d, read %d", want, sent-sent0, read-read0)
		}
	})
}

// A seq that wraps keeps counting: two-way traffic across 2³² sends no
// probes.
func TestSeqWrapsWithoutProbes(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, func(o *Options) { o.Rand = &firstSeqs{seqs: []uint32{math.MaxUint32 - 200}} })
		la, lb, ab, ba := h.link("udp", transport.Shaping{})
		from := h.elapsed()
		h.run(10*time.Second, func() { data(la); data(lb) })
		if n := probes(ab, from) + probes(ba, from); n != 0 {
			t.Fatalf("%d probes under two-way traffic across the wrap", n)
		}
		la.lmu.Lock()
		latest := la.lv.latest
		la.lmu.Unlock()
		if latest > 1000 {
			t.Fatalf("seq at %d: never wrapped", latest)
		}
	})
}

// firstSeqs is an Options.Rand that starts a node's links' seqs at seqs in
// turn (the last again once they run out) and draws every range's bottom.
type firstSeqs struct {
	mu   sync.Mutex
	seqs []uint32
}

func (s *firstSeqs) Read(p []byte) (int, error) {
	clear(p)
	if len(p) == 12 { // initLiveness: the first seq, then S and I
		s.mu.Lock()
		binary.BigEndian.PutUint32(p, s.seqs[0])
		if len(s.seqs) > 1 {
			s.seqs = s.seqs[1:]
		}
		s.mu.Unlock()
	}
	return len(p), nil
}

// The answer rule, in serial arithmetic: newer than any ack before, or
// covering the latest frame; an ack ahead of it or 2³¹ behind is ignored.
func TestAnAckAnswersWhenNewerOrCoveringTheLatestFrame(t *testing.T) {
	for _, tc := range []struct {
		name            string
		latest, highAck uint32
		acks            []uint32
		want            []bool
	}{
		{"newer, then stale", 5, 3, []uint32{4, 4}, []bool{true, false}},
		{"covers the latest, again", 5, 5, []uint32{5, 5}, []bool{true, true}},
		{"ahead of the latest", 5, 3, []uint32{6}, []bool{false}},
		{"2³¹ behind", 5, 3, []uint32{5 + 1<<31}, []bool{false}},
		{"older than the newest ack", 5, 4, []uint32{3}, []bool{false}},
		{"across the wrap", 2, math.MaxUint32 - 1, []uint32{math.MaxUint32, 0, 1, 2}, []bool{true, true, true, true}},
		{"behind across the wrap", 1, 0, []uint32{math.MaxUint32}, []bool{false}},
	} {
		l := &link{lv: liveness{latest: tc.latest, highAck: tc.highAck}}
		for i, ack := range tc.acks {
			if got := l.ackAnswerLocked(ack); got != tc.want[i] {
				t.Errorf("%s: ack %d (latest %d): answer %v, want %v", tc.name, ack, tc.latest, got, tc.want[i])
			}
		}
	}
}

// A new link at one end that lands on the far end's open link (a udp
// redial after a blip whose close notice was lost, a device waking from
// suspend) draws its first seq afresh, behind the one the far end last
// read half the time, by more than the reorder window. The far end acks the
// new seq from the new link's first frame on, so two-way traffic sends no
// probes.
func TestAReattachedFarEndIsAckedAfresh(t *testing.T) {
	for _, end := range []string{"A", "B"} {
		t.Run(end+" re-attaches", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, func(o *Options) { o.Rand = &firstSeqs{seqs: []uint32{1 << 20, 0}} })
				la, lb, ab, ba := h.link("udp", transport.Shaping{})
				h.run(3*time.Second, func() { data(la); data(lb) })
				l := &la
				if end == "B" {
					l = &lb
				}
				*l = h.reattach(*l)
				traffic := func() {
					data(la)
					data(lb)
				}
				h.until("the new link up", 5*time.Second, func() bool { return (*l).up() }, traffic)
				h.run(time.Second, traffic)
				from := h.elapsed()
				h.run(10*time.Second, traffic)
				if n := probes(ab, from) + probes(ba, from); n != 0 {
					t.Fatalf("%d probes under two-way traffic after %s re-attached", n, end)
				}
				if !la.up() || !lb.up() {
					t.Fatal("a link went down")
				}
			})
		})
	}
}

// A link dead under two-way traffic, whichever direction broke, is
// closed at both ends S + R + T after their last answer: 2.0 s with the
// shortest draws, 4.5 s with the longest.
func TestALinkDeadUnderTrafficClosesWithinTheBusyBound(t *testing.T) {
	for _, tc := range []struct {
		name string
		tune func(*Options)
		want time.Duration
	}{
		{"shortest", nil, 2 * time.Second},
		{"longest", slowest, 4500 * time.Millisecond},
	} {
		for _, lost := range []string{"A to B", "B to A"} {
			t.Run(tc.name+", "+lost+" lost", func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					h := newHarness(t, tc.tune)
					la, lb, ab, ba := h.link("udp", transport.Shaping{})
					traffic := func() {
						data(la)
						data(lb)
					}
					h.run(3*time.Second, traffic)
					if lost == "B to A" {
						lose(ba)
					} else {
						lose(ab)
					}
					var atA, atB time.Duration
					h.until("both ends closed", 10*time.Second, func() bool { return la.closed() && lb.closed() }, func() {
						traffic()
						if atA == 0 && la.closed() {
							atA = time.Duration(la.node.now() - la.lastAnswer.Load())
						}
						if atB == 0 && lb.closed() {
							atB = time.Duration(lb.node.now() - lb.lastAnswer.Load())
						}
					})
					tol := 3 * h.step
					near(t, "A closed", atA, tc.want, tol)
					near(t, "B closed", atB, tc.want, tol)
				})
			})
		}
	}
}

// holdAfter makes w take n more frames and then hold its writer in the next
// write for good, as a stream's full send buffer does behind a blackhole.
func holdAfter(w *wire, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	never := make(chan struct{})
	w.hold = func() <-chan struct{} {
		if n--; n >= 0 {
			return nil
		}
		return never
	}
}

// slowAfter makes w hold its writer until free closes, and from then on d
// in each write, as a stream does whose full send buffer drains again.
func (h *harness) slowAfter(w *wire, free <-chan struct{}, d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hold = func() <-chan struct{} {
		select {
		case <-free:
		default:
			return free
		}
		held := make(chan struct{})
		time.AfterFunc(d, func() { close(held) })
		return held
	}
}

// busyBounds are S + R + T with the shortest and the longest draws.
var busyBounds = []struct {
	name string
	tune func(*Options)
	want time.Duration
}{
	{"shortest", nil, 2 * time.Second},
	{"longest", slowest, 4500 * time.Millisecond},
}

// A link that dies under traffic on a stream whose buffer fills before S is
// over: the writer is held in one write, so no frame written S after the
// last answer ever tells the rules. The held write counts as one: closed
// S + R + T after the last answer all the same, not after the idle wait. A
// frame held S or more after the last answer (the buffer filled as the link
// fell quiet) counts from its own write, S + R + T after it, whatever the
// frame: a keepalive, which expects no answer, too. The close line says how
// long the write was held.
// So it is on a link that batches, whose held call may bring no frame: the
// end mark before a lone handshake.
func TestALinkWhoseWriterIsHeldClosesWithinTheBusyBound(t *testing.T) {
	const quiet = 4 * time.Second
	sendKeepalive := func(l *link) { l.send(wgFrame(wgData, keepaliveSize, 0)) }
	for _, tc := range busyBounds {
		for _, held := range []struct {
			name  string
			after int // writes the wire still takes
			quiet time.Duration
			send  func(*link)
			only  string // the writer it is of, if not both
		}{
			{"held before S", 5, 0, data, ""},
			{"a burst's first frame held", 0, quiet, data, ""},
			{"a keepalive held", 0, quiet, sendKeepalive, ""},
			{"an end mark held", 1, quiet, endMark(sendKeepalive), "batching"},
		} {
			for _, writer := range []string{"one by one", "batching"} {
				if held.only != "" && held.only != writer {
					continue
				}
				t.Run(tc.name+", "+held.name+", "+writer, func(t *testing.T) {
					t.Parallel()
					inBubble(t, func(t *testing.T) {
						log := &closeLog{}
						h := newHarness(t, func(o *Options) {
							if tc.tune != nil {
								tc.tune(o)
							}
							o.Log = slog.New(slog.NewTextHandler(log, nil))
						})
						h.batches = writer == "batching"
						la, lb, ab, ba := h.link("reality", transport.Shaping{})
						h.run(3*time.Second, func() { data(la); data(lb) })
						h.run(h.step, nil) // the last frames are written and answered
						lose(ab, ba)
						holdAfter(ab, held.after)
						h.run(held.quiet, nil)
						held.send(la)
						var each func()
						if held.quiet == 0 {
							each = func() { data(la) }
						}
						got := h.closedAfterAnswer(la, 40*time.Second, each)
						near(t, "A closed", got, held.quiet+tc.want+closeGrace, 4*h.step)
						blocked := log.writeBlocked(t, h.b.id)
						near(t, "A's write had been held", blocked, tc.want, time.Duration(held.after+5)*h.step)
					})
				})
			}
		}
	}
}

// endMark sends by first, a frame that expects no answer, and has the
// writer take a handshake while it holds a packet: it ends that unit first,
// in a call that brings no frame.
func endMark(first func(*link)) func(*link) {
	return func(l *link) {
		n := 0
		l.tl.(*batchEnd).taking = func([]byte) {
			switch n++; n {
			case 1:
				data(l)
				data(l)
			case 2:
				queueHandshake(l, 1)
			}
		}
		first(l)
	}
}

// Once its last write returned, a link whose frames expect no answer is
// idle, not held: not suspect until the idle rule, whether the write was of
// a keepalive or of a frame the transport refused.
func TestALinkIsNotHeldOnceItsWriteReturned(t *testing.T) {
	for _, batches := range []bool{false, true} {
		for name, size := range map[string]int{"a keepalive": keepaliveSize, "refused": dataSize} {
			t.Run(fmt.Sprintf("%s, batching %v", name, batches), func(t *testing.T) {
				inBubble(t, func(t *testing.T) {
					h := newHarness(t, nil)
					h.batches = batches
					la, _, ab, _ := h.link("reality", transport.Shaping{})
					h.run(2*time.Second, nil)
					ab.mu.Lock()
					ab.limit = HeaderSize + keepaliveSize
					ab.mu.Unlock()
					from := h.elapsed()
					la.send(wgFrame(wgData, size, 0))
					h.run(4*time.Second, nil)
					if n := probes(ab, from); n != 0 || la.doubted() {
						t.Errorf("%d probes, suspect %v, 4s after the link's only write", n, la.doubted())
					}
				})
			})
		}
	}
}

// closeLog is a log both nodes write to.
type closeLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *closeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// writeBlocked is what the close line of the link to neighbor says of its
// writer.
func (l *closeLog) writeBlocked(t *testing.T, neighbor NodeID) time.Duration {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.b.String()) {
		if !strings.Contains(line, `msg="link closed"`) || !strings.Contains(line, fmt.Sprintf("neighbor=%v ", neighbor)) {
			continue
		}
		_, after, _ := strings.Cut(line, "write_blocked=")
		d, err := time.ParseDuration(strings.TrimSpace(strings.SplitN(after+" ", " ", 2)[0]))
		if err != nil {
			t.Fatalf("no write_blocked in %q", line)
		}
		return d
	}
	t.Fatalf("no close line of the link to %v in:\n%s", neighbor, l.b.String())
	return 0
}

// A stall that ends before S + R + T is over closes nothing: the link
// turned suspect behind its held writer, and the answers that come once the
// stream moves again clear that, though the buffer still drains and the
// writer is in a write nearly all the time.
func TestALinkWhoseWriterIsFreedInTimeStaysUp(t *testing.T) {
	for _, tc := range busyBounds {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, tc.tune)
				la, lb, ab, ba := h.link("reality", transport.Shaping{})
				traffic := func() { data(la); data(lb) }
				h.run(3*time.Second, traffic)
				free := make(chan struct{})
				h.slowAfter(ab, free, 200*time.Millisecond)
				// The answers come in the middle of a later write.
				ba.mu.Lock()
				ba.delay = 100 * time.Millisecond
				ba.mu.Unlock()
				h.run(tc.want-500*time.Millisecond, traffic)
				if !la.doubted() {
					t.Fatal("the link isn't suspect with its writer held past S + R")
				}
				close(free)
				h.run(10*time.Second, traffic)
				if !la.up() || !lb.up() {
					t.Fatal("the link closed though its writer was freed in time")
				}
				if la.doubted() {
					t.Error("the link is still suspect under answered traffic")
				}
			})
		})
	}
}

// A stream that holds each write a while, as a saturated uplink's does, is
// no dead one: while answers come, no probe goes, though a write is in
// progress nearly all the time.
func TestAHeldWriterThatIsAnsweredSendsNoProbes(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		la, lb, ab, ba := h.link("reality", transport.Shaping{})
		free := make(chan struct{})
		close(free)
		h.slowAfter(ab, free, 400*time.Millisecond)
		traffic := func() { data(la); data(lb) }
		h.run(3*time.Second, traffic)
		from := h.elapsed()
		h.run(30*time.Second, traffic)
		if n := probes(ab, from) + probes(ba, from); n != 0 {
			t.Errorf("%d probes while a slow writer's frames were answered", n)
		}
		if !la.up() || !lb.up() {
			t.Error("the link went down")
		}
	})
}

// A receive-only end whose sending side broke hears the far end's close
// notice within the busy bound on udp; without the notice (reality, where
// it waits behind a stalled stream) it finds the link dead by the idle
// rule, I + T after its last answer: 26 s.
func TestAReceiveOnlyEndClosesOnTheNoticeOrByTheIdleRule(t *testing.T) {
	for _, tc := range []struct {
		transport string
		notice    bool
	}{{"udp", true}, {"reality", false}} {
		t.Run(tc.transport, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, slowest)
				h.step = 50 * time.Millisecond
				la, lb, ab, ba := h.link(tc.transport, transport.Shaping{})
				h.run(3*time.Second, func() { data(la) })
				lose(ba)
				if !tc.notice {
					ab.mu.Lock()
					ab.drop = isNotice
					ab.mu.Unlock()
				}
				lost := h.elapsed()
				sending := func() {
					if !la.closed() {
						data(la)
					}
				}
				if tc.notice {
					h.until("B closed", 30*time.Second, lb.closed, sending)
					if took := h.elapsed() - lost; took > 4500*time.Millisecond+3*h.step {
						t.Fatalf("B closed %v after its sending side broke, want within 4.5 s", took)
					}
					return
				}
				got := h.closedAfterAnswer(lb, 40*time.Second, sending)
				near(t, "B closed", got, 26*time.Second, 3*h.step)
			})
		})
	}
}

// A sparse sender, a frame every X s each answered at once until the link
// goes deaf, is found X s plus 2.0–4.5 s after its last answer. On reality,
// whose idle wait (8 s at least) is longer than every X here: on udp an X
// past 5 s can meet an idle probe first, which finds the link sooner.
func TestASparseSenderFindsADeadLinkAfterItsNextFrame(t *testing.T) {
	for _, x := range []time.Duration{2 * time.Second, 5 * time.Second, 7 * time.Second} {
		for _, tc := range []struct {
			name string
			tune func(*Options)
			want time.Duration
		}{
			{"shortest", nil, 2 * time.Second},
			{"longest", slowest, 4500 * time.Millisecond},
		} {
			t.Run(fmt.Sprintf("X %v, %s", x, tc.name), func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					h := newHarness(t, tc.tune)
					la, lb, ab, ba := h.link("reality", transport.Shaping{})
					var next time.Duration
					var seen uint64
					poll := func() {
						if h.elapsed() >= next && !la.closed() {
							data(la)
							next = h.elapsed() + x
						}
						if n := h.b.counters.unknownPeer.Load(); n != seen && !lb.closed() {
							seen = n
							data(lb) // the response
						}
					}
					h.run(3*x, poll)
					before := probes(ab, 0)
					h.run(2*x, poll)
					if n := probes(ab, 0) - before; n != 0 {
						t.Errorf("%d probes while every frame was answered", n)
					}
					lose(ab, ba)
					got := h.closedAfterAnswer(la, 3*x+10*time.Second, poll)
					near(t, "A closed", got, x+tc.want, 4*h.step)
				})
			})
		}
	}
}

// A SYN sent 0.4 s after an answer, with S at 1.5 s, and its retries 1 s
// and then 2 s apart: only the second retry opens a burst, so the link is
// found 7.9 s after the answer (the design's ≤ 8.0 s).
func TestASYNSoonAfterAnAnswerOpensABurstOnItsSecondRetry(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, slowest)
		la, lb, ab, ba := h.link("udp", transport.Shaping{})
		h.run(time.Second, func() { data(la); data(lb) })
		h.run(2*time.Second, nil) // both quiet: the next frame opens a burst
		data(la)
		synctest.Wait() // B's frame answers it
		data(lb)
		h.run(h.step, nil)
		lose(ab, ba)
		answer := la.lastAnswer.Load()
		sends := []time.Duration{400 * time.Millisecond, 1400 * time.Millisecond, 3400 * time.Millisecond}
		got := h.closedAfterAnswer(la, 15*time.Second, func() {
			since := time.Duration(la.node.now() - answer)
			if len(sends) > 0 && since >= sends[0] {
				data(la)
				sends = sends[1:]
			}
		})
		near(t, "A closed", got, 7900*time.Millisecond, 3*h.step)
	})
}

// Idle links probe after a wait drawn per transport: one exchange per
// draw, every interval within the transport's range, and spread: fewer
// than half of 30 consecutive pairs of intervals within 1 s of each other.
func TestIdleLinksProbeAtIntervalsDrawnPerTransport(t *testing.T) {
	for _, tc := range []struct {
		transport string
		r         Range
	}{
		{"reality", Range{8 * time.Second, 24 * time.Second}},
		{"udp", Range{5 * time.Second, 14 * time.Second}},
	} {
		t.Run(tc.transport, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				seed := byte(0)
				h := newHarness(t, func(o *Options) {
					seed++
					o.Rand = newSeededRand(seed)
				})
				h.step = 100 * time.Millisecond
				_, _, ab, ba := h.link(tc.transport, transport.Shaping{})
				from := h.elapsed()
				count := func() int { return probes(ab, from) + probes(ba, from) }
				h.until("32 exchanges", 40*tc.r.Max, func() bool { return count() >= 32 }, nil)
				var at []time.Duration
				for _, w := range []*wire{ab, ba} {
					w.mu.Lock()
					for _, r := range w.written {
						if r.at >= from && r.f[0] == kindProbe {
							at = append(at, r.at)
						}
					}
					w.mu.Unlock()
				}
				slices.Sort(at)
				// Both ends' waits may run out within one trip of each other:
				// two probes, one exchange.
				var gaps []time.Duration
				for i := 1; i < len(at); i++ {
					if g := at[i] - at[i-1]; g >= time.Second {
						gaps = append(gaps, g)
					}
				}
				tol := 2 * h.step
				for _, g := range gaps {
					if g < tc.r.Min-tol || g > tc.r.Max+tol {
						t.Errorf("an idle exchange %v after the last, want within %v–%v", g, tc.r.Min, tc.r.Max)
					}
				}
				alike := 0
				for i := 1; i <= 30 && i < len(gaps); i++ {
					if d := gaps[i] - gaps[i-1]; d > -time.Second && d < time.Second {
						alike++
					}
				}
				if alike >= 15 {
					t.Errorf("%d of 30 consecutive intervals within 1 s of each other: %v", alike, gaps)
				}
			})
		})
	}
}

// A dead idle link is found I + T after its last answer: 26 s on reality,
// 16 s on udp, with the longest draws.
func TestADeadIdleLinkClosesWithinTheIdleBound(t *testing.T) {
	for _, tc := range []struct {
		transport string
		want      time.Duration
	}{{"reality", 26 * time.Second}, {"udp", 16 * time.Second}} {
		t.Run(tc.transport, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, slowest)
				h.step = 50 * time.Millisecond
				la, lb, ab, ba := h.link(tc.transport, transport.Shaping{})
				lose(ab, ba)
				var atB time.Duration
				got := h.closedAfterAnswer(la, 40*time.Second, func() {
					if atB == 0 && lb.closed() {
						atB = time.Duration(lb.node.now() - lb.lastAnswer.Load())
					}
				})
				near(t, "A closed", got, tc.want, 3*h.step)
				h.until("B closed", 5*time.Second, lb.closed, nil)
				if atB == 0 {
					atB = time.Duration(lb.node.now() - lb.lastAnswer.Load())
				}
				near(t, "B closed", atB, tc.want, 3*h.step)
			})
		})
	}
}

// When a busy link and its idle sibling to the same neighbor die
// together, the busy link's second probe goes to the sibling too, which is
// found S + R + 1.5·T after the busy link's last answer (5.5 s), not after
// its own idle wait.
func TestASecondProbeFindsADeadSibling(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, slowest)
		h.step = 50 * time.Millisecond
		la1, lb1, ab1, ba1 := h.link("udp", transport.Shaping{})
		la2, _, ab2, ba2 := h.link("udp", transport.Shaping{})
		traffic := func() {
			if !la1.closed() {
				data(la1)
			}
			if !lb1.closed() {
				data(lb1)
			}
		}
		h.run(3*time.Second, traffic)
		lose(ab1, ba1, ab2, ba2)
		answer := la1.lastAnswer.Load()
		h.until("A's idle link closed", 30*time.Second, la2.closed, traffic)
		got := time.Duration(la2.node.now() - answer)
		if got > 5500*time.Millisecond+3*h.step {
			t.Fatalf("the idle sibling closed %v after the busy link's last answer, want within 5.5 s", got)
		}
	})
}

// A shaped link (D = 2 s: both ends' MaxDelay of 1 s) stays up while each
// direction holds frames back 1 s, and dies max(4.5 s, 3.5 s + D) = 5.5 s
// after its last answer at either end (the accepting end learns D from its
// link).
func TestAShapedLinkWaitsForItsDelay(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, slowest)
		h.step = 50 * time.Millisecond
		s := transport.Shaping{BatchWindow: 500 * time.Millisecond, Jitter: 500 * time.Millisecond}
		la, lb, ab, ba := h.link("udp", s)
		if la.delay != int64(2*time.Second) || lb.delay != int64(2*time.Second) {
			t.Fatalf("D %v at A, %v at B; want 2s", time.Duration(la.delay), time.Duration(lb.delay))
		}
		for _, w := range []*wire{ab, ba} {
			w.mu.Lock()
			w.delay = time.Second
			w.mu.Unlock()
		}
		traffic := func() {
			if !la.closed() {
				data(la)
			}
			if !lb.closed() {
				data(lb)
			}
		}
		h.run(30*time.Second, traffic)
		if la.closed() || lb.closed() {
			t.Fatal("the shaped link closed while its frames came 1 s late")
		}
		lose(ab, ba)
		var atB time.Duration
		got := h.closedAfterAnswer(la, 20*time.Second, func() {
			traffic()
			if atB == 0 && lb.closed() {
				atB = time.Duration(lb.node.now() - lb.lastAnswer.Load())
			}
		})
		near(t, "A closed", got, 5500*time.Millisecond, 4*h.step)
		h.until("B closed", 5*time.Second, lb.closed, nil)
		if atB == 0 {
			atB = time.Duration(lb.node.now() - lb.lastAnswer.Load())
		}
		near(t, "B closed", atB, 5500*time.Millisecond, 4*h.step)
	})
}

// A link never answered is judged by the dial timeout alone, traffic or not:
// it probes every 2 s until then. Every frame carries its number, from the
// first one on.
func TestALinkNeverAnswered(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, func(o *Options) { o.Rand = &firstSeqs{seqs: []uint32{41}} })
		x, _, ab, _ := h.pipe()
		lose(ab)
		la := h.a.addLink(transport.Identity{Node: NodeID{9}}, x, true, "udp", 0, transport.Shaping{})
		took := h.until("the link closed", 10*time.Second, la.closed, func() { data(la) })
		near(t, "closed", took, DefaultDialTimeout, 2*h.step)
		if n := probes(ab, 0); n != 3 {
			t.Errorf("%d probes, want one at once and one every 2 s", n)
		}
		for i, r := range ab.written {
			off := packetSeq
			if r.f[0] == kindProbe {
				off = probeSeq
			}
			if seq := binary.BigEndian.Uint32(r.f[off:]); seq != uint32(41+i) {
				t.Fatalf("frame %d has seq %d, want %d", i, seq, 41+i)
			}
		}
	})
}

// One lost probe costs a new link 2 s, not the link.
func TestALostFirstProbeIsSentAgain(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		x, y, ab, ba := h.pipe()
		lose(ab, ba)
		la := h.a.addLink(transport.Identity{Node: h.b.id}, x, true, "udp", 0, transport.Shaping{})
		lb := h.b.addLink(transport.Identity{Node: h.a.id}, y, false, "udp", -1, transport.Shaping{})
		h.run(time.Second, nil)
		for _, w := range []*wire{ab, ba} {
			w.mu.Lock()
			w.lost = false
			w.mu.Unlock()
		}
		took := h.until("up at both ends", 5*time.Second, func() bool { return la.up() && lb.up() }, nil)
		near(t, "up", took, time.Second, 2*h.step)
	})
}

// Packets moving to another of the neighbor's links hint that the link
// they came on before went silent: once silent for R, it probes at once
// rather than after its idle wait.
func TestAHintProbesASilentLink(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, slowest)
		_, lb1, ab1, _ := h.link("udp", transport.Shaping{})
		_, lb2, _, _ := h.link("udp", transport.Shaping{})
		h.run(time.Second, func() { data(lb1) })
		h.run(1100*time.Millisecond, nil) // silent past R (1 s)
		from := h.elapsed()
		data(lb2)
		h.run(3*h.step, nil)
		if probes(ab1, from) == 0 {
			t.Fatal("the silent link sent no probe when the neighbor's packets came another way")
		}
	})
}

// The follower sends where the leader's latest packet came from, not
// where its own latest answer came from: an idle exchange on another of
// the neighbor's links leaves it on the leader's link. Once that link
// closes, it sends on the other.
func TestTheFollowerSendsWhereTheLeadersPacketsCame(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, nil)
		la1, lb1, _, _ := h.link("udp", transport.Shaping{})
		_, lb2, _, ba2 := h.link("udp", transport.Shaping{})
		h.run(time.Second, func() { data(la1) })
		if l, _ := lb1.nb.pick(); l != lb1 {
			t.Fatal("the follower doesn't send where the leader's packets came")
		}
		h.run(h.step, nil)
		from := h.elapsed()
		lb2.probe(lb2.node.now())
		h.until("the idle exchange answered", time.Second, func() bool { return lb2.lastAnswer.Load() > lb1.lastAnswer.Load() }, nil)
		if probes(ba2, from) == 0 {
			t.Fatal("no idle exchange on the other link")
		}
		if l, _ := lb1.nb.pick(); l != lb1 {
			t.Fatal("an idle exchange on another link drew the follower off the leader's link")
		}
		lb1.close("closed by the test", nil)
		if l, up := lb1.nb.pick(); l != lb2 || !up {
			t.Fatal("with the leader's link closed, the follower doesn't send on the other")
		}
	})
}

// By default each link draws from a generator of its own, seeded apart:
// two links' first seqs and waits differ. An Options.Rand that fails
// panics rather than draw every range's bottom.
func TestEachLinkDrawsApart(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		n, err := NewNode(NodeID{1}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = n.Close() }()
		h := &harness{t: t}
		var ls []*link
		for range 2 {
			x, _, _, _ := h.pipe()
			ls = append(ls, n.addLink(transport.Identity{Node: NodeID{9}}, x, true, "udp", 0, transport.Shaping{}))
		}
		a, b := &ls[0].lv, &ls[1].lv
		if a.highAck == b.highAck || a.spacing == b.spacing && a.idleAt-ls[0].created == b.idleAt-ls[1].created {
			t.Fatalf("two links drew alike: seqs from %d and %d, S %v and %v", a.highAck, b.highAck, time.Duration(a.spacing), time.Duration(b.spacing))
		}
	})
	t.Run("a failing Rand", func(t *testing.T) {
		n, err := NewNode(NodeID{1}, Options{Rand: failingRand{}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = n.Close() }()
		defer func() {
			if recover() == nil {
				t.Fatal("a link drew from a failing Rand without a panic")
			}
		}()
		h := &harness{t: t}
		x, _, _, _ := h.pipe()
		n.addLink(transport.Identity{Node: NodeID{9}}, x, true, "udp", 0, transport.Shaping{})
	})
}

type failingRand struct{}

func (failingRand) Read([]byte) (int, error) { return 0, errors.New("no randomness") }
