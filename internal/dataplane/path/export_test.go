package path

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// WatchEvery sets how often a node checks its links, on the wall clock:
// tests with a fake clock check often and step the clock in small steps.
func WatchEvery(o Options, d time.Duration) Options {
	o.watchEvery = d
	return o
}

// Timer is what a fake clock's AfterFunc returns.
type Timer = timer

// FakeTimers runs the links' deadline timers on after: tests run them on a
// fake clock.
func FakeTimers(o Options, after func(time.Duration, func()) Timer) Options {
	o.afterFunc = after
	return o
}

// LastSeen is the node time of the last sign of life from peer through via.
func (b *Bind) LastSeen(peer, via NodeID) int64 {
	ps := (*b.peers.Load())[peer]
	if ps == nil {
		return 0
	}
	v, ok := ps.eps.Load(via)
	if !ok {
		return 0
	}
	return v.(*peerEndpoint).lastSeen.Load()
}

// LossRule shortens the loss rule (redial.go) for tests: windows of
// window bytes judged every sample, a candidate judged within trial, a
// wait of gap after a try (doubled per failed try in a row), uniform
// failed tries in a row before a wait of an hour, at most perHour tries
// in any hour.
func LossRule(o Options, window uint64, sample, trial, gap time.Duration, uniform, perHour int) Options {
	o.loss = lossTuning{window: window, sample: sample, trial: trial, gap: gap, uniform: uniform, perHour: perHour}
	return o
}

// LossMeter and Redials are the loss rule's parts, for their unit tests.
type (
	LossMeter = lossMeter
	Redials   = redials
)

// AddReading is lossMeter.add with the default rule but for its window.
func (m *lossMeter) AddReading(sent, resent uint64, now int64, window uint64, age time.Duration) (float64, bool) {
	return m.add(transport.Resends{Sent: sent, Resent: resent}, now, lossTuning{window: window, windowAge: age}.withDefaults())
}

// NewRedials is a dial loop's loss rule with gap, uniform and perHour,
// and the default threshold (2 %) and windows in a row (2).
func NewRedials(gap, uniformWait time.Duration, uniform, perHour int) *redials {
	return &redials{t: lossTuning{gap: gap, uniform: uniform, uniformWait: uniformWait, perHour: perHour}.withDefaults()}
}

func (r *redials) Judged(share float64, now int64) bool { return r.judged(share, now) }
func (r *redials) Done(now int64, moved bool)           { r.done(now, moved) }
func (r *redials) NotBefore() int64                     { return r.notBefore }
func (r *redials) Counts() RedialCounts                 { return r.counts() }
