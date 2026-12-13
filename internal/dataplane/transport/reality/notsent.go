package reality

import (
	"net"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// The bounds NotSentFor keeps to. A link starts at the lower one until it
// is measured. Exported, with NotSentFor, for the path package's pace
// model, the rule's only caller outside reality. Below 16 KiB a fast
// writer may not refill the socket before the kernel has sent it all. Past 4 MiB the bound holds seconds at the
// rates where it still matters.
const (
	NotSentAutoMin = 16 << 10
	NotSentAutoMax = 4 << 20
)

// NotSentFor is the unsent bound for a link that the path layer sees as v,
// where cur is the bound set now (0: none yet). The bound is a quarter of
// the link's bandwidth-delay product (v.SendRate × v.MinRTT), clamped to
// NotSentAutoMin–NotSentAutoMax, and NotSentAutoMin until both are
// measured. The round trip the path layer measures includes the bound's
// own wait (bound ÷ rate), and under a two-way load the far end's too
// (its acks wait behind its own bound), so the rule's fixed point is a
// third of the rate times the path's own round trip under a one-way load
// and a half under a two-way one; below about 0.5 Mbit/s at 100 ms the
// floor holds more. cur is kept while the new value is within a step of
// it (more than 2/3 and less than 3/2 of cur), so the option is set again
// only when the estimate moves; the bound then rests anywhere within a
// step of the fixed point: a step past a quarter when it climbs from the
// floor, up to 0.6 (one-way) or 1.5 (two-way) of rate × round trip after
// the round trip falls (the path package's pace model).
func NotSentFor(cur int, v transport.PathView) int {
	want := NotSentAutoMin
	if v.SendRate > 0 && v.MinRTT > 0 {
		bdp := float64(v.SendRate) * v.MinRTT.Seconds()
		want = int(min(max(bdp/4, NotSentAutoMin), NotSentAutoMax))
	}
	if cur > 0 && 3*want > 2*cur && 2*want < 3*cur {
		return cur
	}
	return want
}

// unsentBound is a link's unsent bound: the bytes set on its socket (0:
// the kernel's own, also where nothing can set one), whether the path
// layer's view re-sets it, and a refusal its first ObservePath reports.
type unsentBound struct {
	n       int
	auto    bool
	refused error
	set     func(net.Conn, int) (bool, error) // Transport.setNotSent
}

// boundUnsent sets a new link's unsent bound on its socket:
// Options.NotSentLowat, or under Options.NotSentAuto NotSentAutoMin until
// the path layer's view of the link arrives (ObservePath). A fixed bound
// the socket refuses is an error: the link isn't made. Under auto the link
// keeps the kernel's own bound instead, and reports the refusal later.
// Where nothing sets a bound (no such option, or no socket), the link
// keeps the kernel's own and reports 0.
func (t *Transport) boundUnsent(tcp net.Conn) (unsentBound, error) {
	n := t.notSent
	if t.notSentAuto {
		n = NotSentAutoMin
	}
	set, err := t.setNotSent(tcp, n)
	switch {
	case err == nil && !set:
		return unsentBound{}, nil
	case err == nil:
		return unsentBound{n: n, auto: t.notSentAuto, set: t.setNotSent}, nil
	case t.notSentAuto:
		return unsentBound{refused: err, set: t.setNotSent}, nil
	default:
		return unsentBound{}, err
	}
}

// ObservePath re-sets an auto-bounded link's unsent bound from v
// (NotSentFor) once it moved by a step, and returns the bound in force. A
// bound the socket refuses ends the link's auto: it keeps the bound it
// has, and the refusal is returned once.
func (l *link) ObservePath(v transport.PathView) (int, error) {
	b := &l.bound
	if err := b.refused; err != nil {
		b.refused = nil
		return b.n, err
	}
	if !b.auto {
		return b.n, nil
	}
	next := NotSentFor(b.n, v)
	if next == b.n {
		return b.n, nil
	}
	if _, err := b.set(l.tcp, next); err != nil {
		if l.isClosed() {
			return b.n, nil
		}
		b.auto = false
		return b.n, err
	}
	b.n = next
	l.unsent.Store(int64(next))
	return next, nil
}

// LossThreshold is the threshold of its links' loss windows
// (Options.LossThreshold; 0: the default). Only tests call it: the
// agent's, that a node's settings reach its transports.
func (t *Transport) LossThreshold() float64 { return t.lossThreshold }

// NotSent is the unsent bound the transport gives its links
// (Options.NotSentLowat, Options.NotSentAuto). Only tests call it: the
// agent's, that a node's settings reach its transports.
func (t *Transport) NotSent() (bytes int, auto bool) { return t.notSent, t.notSentAuto }
