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
// Window bytes judged every Sample, a candidate's trial capped at Trial, a
// wait of Gap after a try (doubled per no-better try in a row), Uniform
// no-better tries in a row before a wait of an hour, at most PerHour
// tries in any hour, and accepted links left behind retired after Shadow.
// Zero fields are the defaults.
type LossRule struct {
	Window             uint64
	Sample, Trial, Gap time.Duration
	Uniform, PerHour   int
	Shadow             time.Duration
}

// Apply sets r in o.
func (r LossRule) Apply(o Options) Options {
	o.loss = lossTuning{window: r.Window, sample: r.Sample, trial: r.Trial, gap: r.Gap, uniform: r.Uniform, perHour: r.PerHour, shadow: r.Shadow}
	return o
}

// LossWindowOf is the bytes of a loss window under o.
func LossWindowOf(o Options) uint64 { return o.loss.withDefaults().window }

// LossMeter and Redials are the loss rule's parts, for their unit tests.
type (
	LossMeter = lossMeter
	Redials   = redials
	Judge     = judge
)

// The outcomes of a try (tryOutcome).
const (
	NotATry  = notATry
	Better   = better
	NoBetter = noBetter
)

// AddReading is lossMeter.add with the default rule but for its window
// and window age.
func (m *lossMeter) AddReading(sent, resent uint64, now int64, window uint64, age time.Duration) (float64, bool) {
	return m.add(transport.Resends{Sent: sent, Resent: resent}, now, lossTuning{window: window, windowAge: age}.withDefaults())
}

// NewRedials is a dial loop's loss rule with gap, uniformWait, uniform
// and perHour, the default threshold (4 %) and windows in a row (2), and
// redials off if off.
func NewRedials(gap, uniformWait time.Duration, uniform, perHour int, off bool) *Redials {
	return &redials{t: lossTuning{off: off, gap: gap, uniform: uniform, uniformWait: uniformWait, perHour: perHour}.withDefaults()}
}

func (r *redials) ShouldTry(share float64, now int64) bool { return r.shouldTry(share, now) }
func (r *redials) Baseline() float64                       { return r.baseline() }
func (r *redials) Done(now int64, o tryOutcome, carried bool) {
	r.done(now, o, carried)
}
func (r *redials) NotBefore() int64     { return r.notBefore }
func (r *redials) Counts() RedialCounts { return r.counts() }

// NewJudge is a judge of a candidate against base under the default rule
// (threshold 4 %, two windows after the first), fed by Take.
func NewJudge(base float64) *Judge {
	n := &Node{}
	n.opts.loss = lossTuning{}.withDefaults()
	return &judge{n: n, base: base}
}

// Take is judge.take: the share of the candidate's next window.
func (j *judge) Take(share float64) (done, keepNew bool) { return j.take(share) }

// Verdict is the judge's outcome so far.
func (j *judge) Verdict() tryOutcome { return j.verdict }

// EffectiveLoss is the loss rule o runs with: its operator settings over
// the defaults.
func EffectiveLoss(o Options) (off bool, threshold float64, gap time.Duration, perHour int) {
	o, err := o.withDefaults()
	if err != nil {
		panic(err)
	}
	return o.loss.off, o.loss.threshold, o.loss.gap, o.loss.perHour
}
