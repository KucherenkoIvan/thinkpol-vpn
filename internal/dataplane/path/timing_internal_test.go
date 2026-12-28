package path

import (
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// What the config leaves out is the transport's own, also when the transport says it
// only later, and the idle check stays a range.
func TestTimingsNotSetAreTheTransportsOwn(t *testing.T) {
	timing := func(wakeup, lo, hi time.Duration) transport.Timing {
		return transport.Timing{WakeupLimit: wakeup * time.Second, IdleCheckMin: lo * time.Second, IdleCheckMax: hi * time.Second}
	}
	idle := func(lo, hi time.Duration) *Range { return &Range{lo * time.Second, hi * time.Second} }
	var own transport.Timing
	for name, tc := range map[string]struct {
		set       LinkOptions
		own, want transport.Timing
	}{
		"none set":            {LinkOptions{}, timing(8, 20, 40), timing(8, 20, 40)},
		"a limit alone":       {LinkOptions{WakeupLimit: new(3 * time.Second)}, timing(8, 20, 40), timing(3, 20, 40)},
		"a limit of zero":     {LinkOptions{WakeupLimit: new(time.Duration(0))}, timing(8, 20, 40), timing(0, 20, 40)},
		"an idle check alone": {LinkOptions{IdleCheck: idle(5, 14)}, timing(8, 20, 40), timing(8, 5, 14)},
		"a min above its max": {LinkOptions{IdleCheck: idle(60, 0)}, timing(8, 20, 40), timing(8, 60, 60)},
		"a max below its min": {LinkOptions{IdleCheck: idle(0, 10)}, timing(8, 20, 40), timing(8, 10, 10)},
	} {
		o := tc.set
		o.DefaultTiming = func() transport.Timing { return own }
		own = tc.own
		if got := o.timing(); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}
