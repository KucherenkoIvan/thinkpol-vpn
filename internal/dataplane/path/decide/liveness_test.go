package decide

import (
	"bytes"
	"math"
	"slices"
	"testing"
	"time"
)

const ms = time.Millisecond

// timing is path-liveness.md's, on an unshaped reality link.
var timing = Timing{
	Burst: Range{500 * ms, 1500 * ms}, Response: Range{250 * ms, time.Second}, Idle: Range{8 * time.Second, 24 * time.Second},
	ControlHold: 500 * ms, DialTimeout: 6 * time.Second,
}

// deaf is a link the far end doesn't answer. Its times count from at0.
type deaf struct {
	Liveness
	now      int64
	probes   []time.Duration
	siblings []time.Duration
	notice   time.Duration
	closed   time.Duration
	why      string
}

const at0 = int64(1)

func since(t int64) time.Duration { return time.Duration(t - at0) }

// newLink draws the bottom of every range (0x00) or the top (0xff).
func newLink(t Timing, draw byte) *deaf {
	return &deaf{Liveness: NewLiveness(t, at0, [12]byte(bytes.Repeat([]byte{draw}, 12))), now: at0}
}

// answeredLink has its latest answer at 0. With the shortest draws R is at its
// bottom, with the longest at its top: the design's best and worst cases.
func answeredLink(t Timing, draw byte) *deaf {
	l := newLink(t, draw)
	if draw == 0 {
		l.Probed(at0, at0)
	}
	l.answer(draw)
	return l
}

func (l *deaf) answer(draw byte) { l.Answered(l.now, false, [8]byte(bytes.Repeat([]byte{draw}, 8))) }

// until does what the link says up to at. A look before the link asks for one, as an
// early timer takes, does nothing.
func (l *deaf) until(at time.Duration) {
	for end := at0 + int64(at); l.closed == 0; {
		next := l.Next()
		if early := min(next-1, end); early >= l.now && l.Check(early) != (Actions{}) {
			panic("the link acted before the time it gave")
		}
		if next > end {
			l.now = end
			return
		}
		l.now = max(l.now, next)
		a := l.Check(l.now)
		if a.Probe {
			l.probes = append(l.probes, since(l.now))
		}
		if a.Siblings {
			l.siblings = append(l.siblings, since(l.now))
		}
		if a.Notice {
			l.notice = since(l.now)
		}
		if a.Close != "" {
			l.closed, l.why = since(l.now), a.Close
		}
	}
}

func (l *deaf) write(at time.Duration) {
	l.until(at)
	l.Wrote(l.now)
}

func every(d time.Duration) []time.Duration {
	var at []time.Duration
	for t := d; t < time.Minute; t += d {
		at = append(at, t)
	}
	return at
}

// The bounds of path-liveness.md: how long after its last answer a dead link sends
// its close notice, with the shortest and the longest draws.
func TestADeadLinkIsFoundInTime(t *testing.T) {
	udp, shaped, sleepy := timing, timing, timing
	udp.Idle = Range{5 * time.Second, 14 * time.Second}
	shaped.Delay = 2 * time.Second
	sleepy.WakeupLimit = 3 * time.Second
	for _, tc := range []struct {
		name              string
		timing            Timing
		writes            []time.Duration
		held              time.Duration // when a write began that never returns
		shortest, longest time.Duration
	}{
		{"busy", timing, every(ms), 0, 2000 * ms, 4500 * ms},
		{"busy, shaped", shaped, every(ms), 0, 4000 * ms, 5500 * ms},
		{"busy, a transport that sleeps", sleepy, every(ms), 0, 5000 * ms, 7500 * ms},
		{"a frame every 2 s", timing, every(2 * time.Second), 0, 4000 * ms, 6500 * ms},
		{"a frame every 5 s", timing, every(5 * time.Second), 0, 7000 * ms, 9500 * ms},
		{"a frame every 7 s", timing, every(7 * time.Second), 0, 9000 * ms, 11500 * ms},
		{"a SYN and its retries", timing, []time.Duration{400 * ms, 1400 * ms, 3400 * ms}, 0, 3400 * ms, 7900 * ms},
		{"a lone frame soon after the answer", timing, []time.Duration{499 * ms}, 0, 9250 * ms, 26 * time.Second},
		{"a lone frame just S after it", timing, []time.Duration{500 * ms}, 0, 2500 * ms, 26 * time.Second},
		{"a write held before S", timing, nil, 100 * ms, 2000 * ms, 4500 * ms},
		{"a write held later", timing, nil, 4 * time.Second, 6000 * ms, 8500 * ms},
		{"idle", timing, nil, 0, 9250 * ms, 26 * time.Second},
		{"idle on udp", udp, nil, 0, 6250 * ms, 16 * time.Second},
	} {
		for draw, want := range map[byte]time.Duration{0x00: tc.shortest, 0xff: tc.longest} {
			l := answeredLink(tc.timing, draw)
			l.Wrote(at0) // what was answered
			if tc.held != 0 {
				l.until(tc.held)
				l.Writing = l.now
			}
			for _, at := range tc.writes {
				l.write(at)
			}
			l.until(time.Minute)
			// A frame each millisecond leaves up to one between S and the next.
			if off := l.notice - want; off < -ms || off > ms || l.closed != l.notice+CloseGrace {
				t.Errorf("%s, draws %#x: notice after %v, closed after %v, want %v and %v more", tc.name, draw, l.notice, l.closed, want, CloseGrace)
			}
			// T is what is left from the first probe on, and the second goes half way.
			if half := (l.probes[0] + l.notice) / 2; len(l.probes) != 2 || l.probes[1] != half || !slices.Equal(l.siblings, l.probes[1:]) {
				t.Errorf("%s, draws %#x: probes after %v, the siblings' after %v, want two and the siblings' with the second at %v", tc.name, draw, l.probes, l.siblings, half)
			}
		}
	}
}

func TestAnAnswerClearsASuspicion(t *testing.T) {
	l := answeredLink(timing, 0)
	l.write(time.Second)
	l.until(2900 * ms) // suspect after S + R, dead T later
	if !l.Doubted() || len(l.probes) != 2 {
		t.Fatalf("suspect %v after probes at %v", l.Doubted(), l.probes)
	}
	l.answer(0)
	l.until(2900*ms + timing.Idle.Min - 1)
	if l.Doubted() || len(l.probes) != 2 || l.closed != 0 {
		t.Errorf("suspect %v, probes at %v, closed after %v", l.Doubted(), l.probes, l.closed)
	}
}

func TestALinkNeverAnswered(t *testing.T) {
	l := newLink(timing, 0)
	l.write(time.Second)
	if l.Nudge(l.now, true) {
		t.Error("nudged before it was up")
	}
	l.until(time.Minute)
	if !slices.Equal(l.probes, []time.Duration{2 * time.Second, 4 * time.Second}) || l.closed != timing.DialTimeout || l.why != "no answer within 6s" {
		t.Errorf("probes after %v, closed after %v: %s", l.probes, l.closed, l.why)
	}
}

func TestANudge(t *testing.T) {
	for _, siblings := range []bool{false, true} {
		l := answeredLink(timing, 0)
		l.until(time.Second)
		if !l.Nudge(l.now, siblings) || l.Nudge(l.now, siblings) {
			t.Error("a link is nudged once")
		}
		l.until(time.Minute)
		if want := time.Second + 1250*ms; l.notice != want || (len(l.siblings) == 1) != siblings {
			t.Errorf("given up after %v, want %v; the siblings told %v, want %v", l.notice, want, l.siblings, siblings)
		}
	}
}

func TestNothingAnswersAClosingLink(t *testing.T) {
	l := answeredLink(timing, 0)
	l.CloseWithin(CloseGrace, l.now, "first")
	l.until(CloseGrace / 2)
	l.CloseWithin(CloseGrace, l.now, "second")
	if l.Answers(l.Latest, true) || l.Nudge(l.now, true) || !l.Doubted() {
		t.Error("a closing link was answered or nudged")
	}
	l.until(time.Minute)
	if l.closed != CloseGrace || l.why != "first" {
		t.Errorf("closed after %v: %s", l.closed, l.why)
	}
}

// Packets don't put off the probe that tells a new map version; it alone counts,
// and only one sent since.
func TestAnUntoldVersion(t *testing.T) {
	l := answeredLink(timing, 0)
	l.until(time.Second)
	l.UntoldSince = l.now
	busy := func(from, to time.Duration) {
		for at := from; at < to; at += 100 * ms {
			l.until(at)
			l.Answered(l.now, true, [8]byte{})
		}
	}
	busy(1100*ms, 9*time.Second)
	if !slices.Equal(l.probes, []time.Duration{timing.Idle.Min}) {
		t.Fatalf("probes after %v, want one when the wait that stood ends", l.probes)
	}
	l.Probed(l.now, l.UntoldSince)
	if l.UntoldSince == 0 {
		t.Error("told by a probe sent before the version changed")
	}
	l.Probed(l.now, l.UntoldSince+1)
	busy(9*time.Second, 40*time.Second)
	if len(l.probes) != 1 {
		t.Errorf("probes after %v, want no more once told", l.probes)
	}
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
		v := Liveness{Latest: tc.latest, highAck: tc.highAck}
		for i, ack := range tc.acks {
			if got := v.Answers(ack, false); got != tc.want[i] {
				t.Errorf("%s: ack %d (latest %d): answer %v, want %v", tc.name, ack, tc.latest, got, tc.want[i])
			}
		}
	}
	if v := (Liveness{Latest: 5, highAck: 4}); !v.Answers(3, true) {
		t.Error("the reply to a probe is an answer whatever its ack")
	}
}

func TestASeqFarFromTheLastIsANewFarEnds(t *testing.T) {
	for _, tc := range []struct {
		last      uint32
		by        int32
		recv      int32 // from last
		restarted bool
	}{
		{100, 1, 1, false}, {math.MaxUint32, 1, 1, false}, {100, 0, 0, false},
		{100, -1024, 0, false}, {100, -1025, -1025, false},
		{100, -65536, -65536, false}, {100, -65537, -65537, true},
		{100, 65536, 65536, false}, {100, 65537, 65537, true},
	} {
		var v Liveness
		if v.Read(tc.last) || v.Recv != tc.last {
			t.Fatalf("the first seq: %d", v.Recv)
		}
		if got := v.Read(tc.last + uint32(tc.by)); got != tc.restarted || v.Recv != tc.last+uint32(tc.recv) {
			t.Errorf("%d after %d: restarted %v, acks %d", tc.by, tc.last, got, v.Recv)
		}
	}
}

// R is the smoothed round trip and four deviations, within Response.
func TestTheWaitForAnAnswerFollowsTheRoundTrip(t *testing.T) {
	l := newLink(timing, 0)
	for _, tc := range []struct{ trip, smoothed, r time.Duration }{
		{0, 0, time.Second}, // not measured yet
		{200 * ms, 200 * ms, 600 * ms},
		{120 * ms, 190 * ms, 570 * ms},
		{10 * time.Second, 1416250 * time.Microsecond, time.Second},
	} {
		if tc.trip != 0 {
			if got := time.Duration(l.Probed(at0+int64(tc.trip), at0)); got != tc.smoothed {
				t.Errorf("smoothed to %v after %v, want %v", got, tc.trip, tc.smoothed)
			}
		}
		if got := time.Duration(l.R()); got != tc.r {
			t.Errorf("R %v after %v, want %v", got, tc.trip, tc.r)
		}
	}
	l = newLink(timing, 0)
	if got := l.Probed(at0, at0); got != 1 || l.R() != int64(timing.Response.Min) {
		t.Errorf("no time at all: smoothed to %d, R %v", got, time.Duration(l.R()))
	}
}
