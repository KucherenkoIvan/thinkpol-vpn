// Package decide holds the path layer's decisions: when a link is dead or quiet,
// which endpoint is dialed next and which hop a packet takes. It runs, dials, logs and
// locks nothing (a lint rule holds it to its imports): the caller says what the time
// is and what was seen, brings the random numbers, holds its own lock and does what
// comes back.
//
// Times are the node's, in nanoseconds; zero is never.
package decide

import (
	"encoding/binary"
	"math"
	"math/bits"
	"time"
)

// The rules are docs/design/path-liveness.md's.
const (
	// A link never answered probes this often, until Timing.DialTimeout.
	firstProbeEvery = 2 * time.Second
	// CloseGrace is how long a dead link waits for its close notice to leave (a
	// write may be blocked on a stalled stream).
	CloseGrace = 50 * time.Millisecond
	// A frame further than reorderWindow behind the newest seq read isn't
	// reordered but from a new link at the far end (a redial onto this one, its
	// seq drawn afresh), and its seq is acked from then on.
	reorderWindow = 1024
	// A seq this far from the newest read, either way, is a new link's at the far
	// end, not frames lost: its node may have restarted unseen (udp).
	newFarEnd = 1 << 16
)

type Range struct{ Min, Max time.Duration }

func (r Range) at(u uint32) int64 {
	hi, _ := bits.Mul64(uint64(r.Max-r.Min), uint64(u)<<32)
	return int64(r.Min) + int64(hi)
}

// Timing is what one link's rules go by.
type Timing struct {
	Burst, Response, Idle Range         // S's, R's and I's
	ControlHold           time.Duration // the longest either end holds a control frame
	Delay                 time.Duration // D: both ends' shaping delay
	WakeupLimit           time.Duration // W
	DialTimeout           time.Duration // how long a link never answered may take, W included
}

// Liveness is one link's. The link reads the exported fields and sets Latest,
// Writing and UntoldSince.
type Liveness struct {
	Timing

	// Serial numbers: Latest is the newest seq written, highAck the newest ack
	// read that counted, Recv the newest seq read (haveRecv once there is one).
	Latest, highAck, Recv uint32
	haveRecv              bool

	created  int64
	answered bool // once

	clock   int64 // P: the latest answer, or the latest burst's first frame
	prev    int64 // the previous frame that expects an answer
	Spacing int64 // S, drawn at each answer

	suspectAt int64 // the earliest standing deadline for an answer
	idleAt    int64 // the latest answer plus I
	// UntoldSince is when the node's map version changed, until the far end
	// answers a probe sent since (0). Meanwhile packets don't put idleAt off, so
	// a busy link probes once too.
	UntoldSince int64

	// Writing is when the transport call in progress began: the link sets it
	// before every one that can block, and 0 once it returned.
	Writing int64

	SuspectSince int64 // suspect since then: probed, waiting up to T
	siblings     bool  // the second probe goes to the siblings too
	secondSent   bool
	secondAt     int64
	deadAt       int64

	closeAt  int64 // dead: closes then, notice sent or not
	CloseWhy string

	srtt, rttvar int64 // probes' round trips; measured once one came back
	measured     bool

	nextProbe int64 // while never answered
}

func NewLiveness(t Timing, now int64, random [12]byte) Liveness {
	before := binary.BigEndian.Uint32(random[:4]) - 1
	t.Burst.Max = max(t.Burst.Min, t.Burst.Max-t.Delay)
	v := Liveness{Timing: t, Latest: before, highAck: before, created: now, clock: now, nextProbe: now + int64(firstProbeEvery)}
	v.draw(now, [8]byte(random[4:]))
	return v
}

func (v *Liveness) draw(now int64, random [8]byte) {
	v.Spacing = v.Burst.at(binary.BigEndian.Uint32(random[:4]))
	v.idleAt = now + v.Idle.at(binary.BigEndian.Uint32(random[4:]))
}

// R is how long an answer may take.
func (v *Liveness) R() int64 {
	if !v.measured {
		return int64(v.Response.Max)
	}
	return min(max(v.srtt+4*v.rttvar, int64(v.Response.Min)), int64(v.Response.Max))
}

// answerBy is when a link never answered closes.
func (v *Liveness) answerBy() int64 { return v.created + int64(v.DialTimeout) }

// Probed takes the reply to the probe sent at sent and returns the smoothed round
// trip.
func (v *Liveness) Probed(now, sent int64) int64 {
	rtt := now - sent
	if !v.measured {
		v.srtt, v.rttvar, v.measured = rtt, rtt/2, true
	} else {
		d := v.srtt - rtt
		if d < 0 {
			d = -d
		}
		v.rttvar = (3*v.rttvar + d) / 4
		v.srtt = (7*v.srtt + rtt) / 8
	}
	if sent > v.UntoldSince {
		v.UntoldSince = 0
	}
	return max(v.srtt, 1)
}

// Read takes the seq of a frame read and reports whether the far end's link is a
// new one.
func (v *Liveness) Read(seq uint32) bool {
	d := int32(seq - v.Recv)
	restarted := v.haveRecv && (d > newFarEnd || d < -newFarEnd)
	if !v.haveRecv || d > 0 || d < -reorderWindow {
		v.Recv, v.haveRecv = seq, true
	}
	return restarted
}

// Answers reports whether a frame read is an answer, by its ack or as the reply to
// a probe still awaited. Then call Answered. Nothing answers a link that is closing.
func (v *Liveness) Answers(ack uint32, reply bool) bool {
	return (v.acks(ack) || reply) && v.closeAt == 0
}

// An answer's ack is newer than any before, or covers the latest frame
// written. One ahead of that frame, or 2³¹ behind it, is ignored.
func (v *Liveness) acks(ack uint32) bool {
	if d := int32(ack - v.Latest); d > 0 || d == math.MinInt32 {
		return false
	}
	if int32(ack-v.highAck) > 0 {
		v.highAck = ack
		return true
	}
	return ack == v.Latest
}

// packet: the answer came with one, not with a frame of liveness's own.
func (v *Liveness) Answered(now int64, packet bool, random [8]byte) {
	idleAt := v.idleAt
	v.answered, v.clock = true, now
	v.suspectAt, v.SuspectSince, v.secondAt, v.deadAt = 0, 0, 0, 0
	v.draw(now, random)
	if v.UntoldSince != 0 && packet && idleAt > now {
		v.idleAt = idleAt
	}
}

// Wrote applies the busy rules to a frame that expects an answer. A deadline
// stands until an answer.
func (v *Liveness) Wrote(w int64) {
	if due := v.due(w); due != 0 {
		if w-v.prev >= v.Spacing {
			v.clock = w
		}
		if v.suspectAt == 0 || due < v.suspectAt {
			v.suspectAt = due
		}
	}
	v.prev = w
}

// due returns 0 for a frame that starts no deadline. One that opens a burst is due
// within S + R, one within a burst within R.
func (v *Liveness) due(w int64) int64 {
	switch {
	case w-v.clock < v.Spacing:
		return 0
	case w-v.prev >= v.Spacing:
		return w + v.Spacing + v.R()
	}
	return w + v.R()
}

// held is when the write in progress makes the link suspect if the transport still
// holds it (0: never): a full send buffer holds it, and the frames queued behind it
// never reach the busy rules. One begun sooner than S after the clock counts as
// written S after it.
func (v *Liveness) held() int64 {
	if v.Writing == 0 {
		return 0
	}
	if due := v.due(v.Writing); due != 0 {
		return due
	}
	return v.clock + v.Spacing + v.R()
}

// suspect waits T: a probe's longest round trip, held at both ends and shaped by
// both, and the transport's wakeup limit.
func (v *Liveness) suspect(now int64, siblings bool) {
	t := int64(2*v.ControlHold+v.Delay+v.WakeupLimit) + v.R()
	v.SuspectSince, v.siblings, v.secondSent = now, siblings, false
	v.secondAt, v.deadAt = now+t/2, now+t
}

// Nudge makes a link suspect at once, if it is up and isn't yet; then it is to
// probe. siblings: its second probe goes to them too.
func (v *Liveness) Nudge(now int64, siblings bool) bool {
	if v.Doubted() || !v.answered {
		return false
	}
	v.suspect(now, siblings)
	return true
}

// Doubted: suspect, or dead and closing.
func (v *Liveness) Doubted() bool { return v.SuspectSince != 0 || v.closeAt != 0 }

// Retire closes the link once its notice had CloseGrace to leave.
func (v *Liveness) Retire(now int64, why string) { v.CloseWithin(CloseGrace, now, why) }

// CloseWithin closes the link d from now, if the far end doesn't before.
func (v *Liveness) CloseWithin(d time.Duration, now int64, why string) {
	if v.closeAt == 0 {
		v.closeAt, v.CloseWhy = now+int64(d), why
	}
}

// Next is when to call Check.
func (v *Liveness) Next() int64 {
	if v.closeAt != 0 {
		return v.closeAt
	}
	var next int64
	at := func(t int64) {
		if t != 0 && (next == 0 || t < next) {
			next = t
		}
	}
	switch {
	case !v.answered:
		at(v.answerBy())
		at(v.nextProbe)
	case v.SuspectSince != 0:
		if !v.secondSent {
			at(v.secondAt)
		}
		at(v.deadAt)
	default:
		at(v.suspectAt)
		at(v.held())
		at(v.idleAt)
	}
	return next
}

// Actions are what the link is to do.
type Actions struct {
	Probe, Siblings, Notice bool   // probe, have the siblings probe, send a close notice
	Close                   string // why, if it is to
}

func (v *Liveness) Check(now int64) Actions {
	var a Actions
	switch {
	case v.closeAt != 0:
		if now >= v.closeAt {
			a.Close = v.CloseWhy
		}
	case !v.answered && now >= v.answerBy():
		a.Close = "no answer within " + v.DialTimeout.String()
	case !v.answered:
		if now >= v.nextProbe {
			v.nextProbe = now + int64(firstProbeEvery)
			a.Probe = true
		}
	case v.SuspectSince != 0:
		switch {
		case now >= v.deadAt:
			v.Retire(now, "no answer within T of turning suspect")
			a.Notice = true
		case !v.secondSent && now >= v.secondAt:
			v.secondSent = true
			a.Probe, a.Siblings = true, v.siblings
		}
	default:
		held := v.held()
		if v.suspectAt != 0 && now >= v.suspectAt || held != 0 && now >= held || now >= v.idleAt {
			v.suspect(now, true)
			a.Probe = true
		}
	}
	return a
}
