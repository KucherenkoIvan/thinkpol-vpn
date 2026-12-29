package transport

import (
	"fmt"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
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
	// TellsNewsAtOnce: the version of a new map goes over a link in a message of its own, not
	// with the next check. A transport that hides its rhythm doesn't set it.
	TellsNewsAtOnce bool
}

const (
	MaxWakeupLimit = linksettings.MaxWakeupLimit
	MinIdleCheck   = linksettings.MinIdleCheck
	MaxIdleCheck   = linksettings.MaxIdleCheck
)

func (t Timing) check() error {
	switch {
	case !linksettings.WakeupLimitFits(t.WakeupLimit):
		return fmt.Errorf("a wakeup limit of %v: want whole seconds, up to %v", t.WakeupLimit, MaxWakeupLimit)
	case t.IdleCheckMin < MinIdleCheck || t.IdleCheckMax > MaxIdleCheck || t.IdleCheckMin > t.IdleCheckMax:
		return fmt.Errorf("an idle check of %v to %v: want a range within %v to %v", t.IdleCheckMin, t.IdleCheckMax, MinIdleCheck, MaxIdleCheck)
	}
	return nil
}
