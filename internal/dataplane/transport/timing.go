package transport

import (
	"fmt"
	"time"
)

// Timing is what is normal for a transport's links; each transport declares its
// defaults, the config may set others (transports.<name>). Whether a link is alive
// stays core's own judgement, by the answers it gets.
type Timing struct {
	// WakeupLimit is how much longer than usual an answer may take, in whole
	// seconds.
	WakeupLimit time.Duration
	// An idle link is checked after a wait drawn from IdleCheckMin to IdleCheckMax.
	IdleCheckMin, IdleCheckMax time.Duration
}

// The config's keys have the same bounds.
const (
	MaxWakeupLimit = 30 * time.Second
	MinIdleCheck   = 5 * time.Second
	MaxIdleCheck   = 10 * time.Minute
)

func (t Timing) check() error {
	switch {
	case t.WakeupLimit < 0 || t.WakeupLimit > MaxWakeupLimit || t.WakeupLimit%time.Second != 0:
		return fmt.Errorf("a wakeup limit of %v: want whole seconds, up to %v", t.WakeupLimit, MaxWakeupLimit)
	case t.IdleCheckMin < MinIdleCheck || t.IdleCheckMax > MaxIdleCheck || t.IdleCheckMin > t.IdleCheckMax:
		return fmt.Errorf("an idle check of %v to %v: want a range within %v to %v", t.IdleCheckMin, t.IdleCheckMax, MinIdleCheck, MaxIdleCheck)
	}
	return nil
}
