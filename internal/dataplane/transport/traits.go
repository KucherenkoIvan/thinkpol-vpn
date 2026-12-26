package transport

import "time"

// Traits is what a transport says is normal for its links. Whether a link is
// alive stays core's own judgement, by the answers it gets.
type Traits struct {
	// AnswerWithin is how long an answer may take on a link that works, at most
	// MaxAnswerWithin. Zero: no longer than on any network.
	AnswerWithin time.Duration
	// IdleMin to IdleMax is how rarely an idle link is checked: after a wait drawn
	// between them, at most MaxIdle. Both zero: 5 to 14 s.
	IdleMin, IdleMax time.Duration
	// LastResort endpoints are dialed after all others, whatever the map's order.
	LastResort bool
}

const (
	MaxAnswerWithin = 30 * time.Second
	MaxIdle         = 10 * time.Minute
	minIdle         = 5 * time.Second
)

// Bounded is t within core's bounds.
func (t Traits) Bounded() Traits {
	if t.IdleMin == 0 && t.IdleMax == 0 {
		t.IdleMax = 14 * time.Second
	}
	t.AnswerWithin = min(max(t.AnswerWithin, 0), MaxAnswerWithin)
	t.IdleMin = min(max(t.IdleMin, minIdle), MaxIdle)
	t.IdleMax = min(max(t.IdleMax, t.IdleMin), MaxIdle)
	return t
}
