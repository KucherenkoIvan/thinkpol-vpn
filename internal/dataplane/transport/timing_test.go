package transport_test

import (
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

type timed struct {
	transport.Transport
	timing transport.Timing
}

func (t timed) DefaultTiming() transport.Timing { return t.timing }

func TestATransportsDefaultTimingIsBounded(t *testing.T) {
	const s = time.Second
	for _, tc := range []struct {
		wakeup, lo, hi time.Duration
		ok             bool
	}{
		{0, 5 * s, 5 * s, true},
		{30 * s, 10 * time.Minute, 10 * time.Minute, true},
		{31 * s, 5 * s, 14 * s, false},
		{-s, 5 * s, 14 * s, false},
		{s / 2, 5 * s, 14 * s, false},
		{0, 4 * s, 14 * s, false},
		{0, 5 * s, 601 * s, false},
		{0, 15 * s, 14 * s, false},
		{0, 0, 0, false},
	} {
		timing := transport.Timing{WakeupLimit: tc.wakeup, IdleCheckMin: tc.lo, IdleCheckMax: tc.hi}
		if _, err := transport.NewRegistry(timed{memory.NewNetwork(memory.Datagram), timing}); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", timing, err)
		}
	}
}
