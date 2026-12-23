package reality

import (
	"net"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// The bounds NotSentFor keeps to; exported for the path package's pace model. Below
// 16 KiB a fast writer may not refill the socket before the kernel has sent it all.
// Past 4 MiB the bound holds seconds at the rates where it still matters.
const (
	NotSentAutoMin = 16 << 10
	NotSentAutoMax = 4 << 20
)

// NotSentFor is the unsent bound for a link that the path layer sees as v, where cur
// is the bound set now (0: none yet): a quarter of the link's bandwidth-delay
// product, clamped.
//
// The measured round trip includes the bound's own wait (bound ÷ rate), and under a
// two-way load the far end's too, so the rule's fixed point is a third of the rate
// times the path's own round trip under a one-way load and a half under a two-way
// one. cur follows any lower value, but a higher one only from half as much again:
// were a small drop ignored, the bound's own wait would hold it well above the fixed
// point after a queue drains (path's pace model: 0.48 and 1.06 of rate × round trip).
func NotSentFor(cur int, v transport.PathView) int {
	want := NotSentAutoMin
	if v.SendRate > 0 && v.MinRTT > 0 {
		bdp := float64(v.SendRate) * v.MinRTT.Seconds()
		want = int(min(max(bdp/4, NotSentAutoMin), NotSentAutoMax))
	}
	if want > cur && 2*want < 3*cur {
		return cur
	}
	return want
}

// unsentBound's n is 0 for the kernel's own bound; refused is a refusal its first
// ObservePath reports.
type unsentBound struct {
	gate    unsentGate
	n       int
	auto    bool
	refused error
	set     func(net.Conn, int) (bool, error)
}

// boundUnsent: a fixed bound the socket refuses is an error, so the link isn't made.
// Under auto the link keeps the kernel's own bound and reports the refusal later.
func (t *Transport) boundUnsent(tcp net.Conn) (unsentBound, error) {
	n := t.notSent
	if t.notSentAuto {
		n = NotSentAutoMin
	}
	set, err := t.setNotSent(tcp, n)
	if err == nil && !set {
		return unsentBound{}, nil
	}
	var g unsentGate
	if err == nil {
		g, err = newUnsentGate(tcp)
	}
	switch {
	case err == nil:
		return unsentBound{gate: g, n: n, auto: t.notSentAuto, set: t.setNotSent}, nil
	case t.notSentAuto:
		return unsentBound{refused: err, set: t.setNotSent}, nil
	default:
		return unsentBound{}, err
	}
}

// ObservePath: a bound the socket refuses ends the link's auto; the refusal is
// returned once.
func (l *link) ObservePath(v transport.PathView) (int, error) {
	l.co.cap.Store(int64(recordCap(v.CurrentRate)))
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

// NotSent is for tests: the agent's, that a node's settings reach its transports.
func (t *Transport) NotSent() (bytes int, auto bool) { return t.notSent, t.notSentAuto }
