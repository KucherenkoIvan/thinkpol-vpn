package transport

import (
	"fmt"
	"time"
)

// Timing is what is normal for a transport's links; each transport declares its
// defaults, the config may set others (transports.<name>). Whether a link is alive
// stays core's own judgement, by the answers it gets.
type Timing struct {
	// AnswerSlack is how much longer than on any network an answer may take.
	AnswerSlack time.Duration
	// An idle link is checked after a wait drawn from IdleMin to IdleMax.
	IdleMin, IdleMax time.Duration
}

// The config's keys have the same bounds.
const (
	MaxAnswerSlack = 30 * time.Second
	MinIdle        = 5 * time.Second
	MaxIdle        = 10 * time.Minute
)

func (t Timing) check() error {
	switch {
	case t.AnswerSlack < 0 || t.AnswerSlack > MaxAnswerSlack:
		return fmt.Errorf("answers %v later than usual: want 0s to %v", t.AnswerSlack, MaxAnswerSlack)
	case t.IdleMin < MinIdle || t.IdleMax > MaxIdle || t.IdleMin > t.IdleMax:
		return fmt.Errorf("idle links checked every %v to %v: want a range within %v to %v", t.IdleMin, t.IdleMax, MinIdle, MaxIdle)
	}
	return nil
}
