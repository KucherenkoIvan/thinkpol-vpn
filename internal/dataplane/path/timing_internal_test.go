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
	var own transport.Timing
	for name, tc := range map[string]struct{ set, own, want transport.Timing }{
		"none set":            {timing(-1, 0, 0), timing(8, 20, 40), timing(8, 20, 40)},
		"no wakeup limit":     {timing(0, 0, 0), timing(8, 20, 40), timing(8, 20, 40)}, // no config at all
		"a limit of zero set": {timing(0, 5, 14), timing(8, 20, 40), timing(0, 5, 14)},
		"a min above its max": {timing(-1, 60, 0), timing(8, 20, 40), timing(8, 60, 60)},
		"a max below its min": {timing(3, 0, 10), timing(8, 20, 40), timing(3, 10, 10)},
	} {
		o := LinkOptions{Timing: tc.set, DefaultTiming: func() transport.Timing { return own }}
		own = tc.own
		if got := o.timing(); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}
