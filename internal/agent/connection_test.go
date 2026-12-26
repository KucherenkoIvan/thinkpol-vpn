package agent

import (
	"errors"
	"testing"
)

// Every method from every state: the state it moves to, or refused, in
// place.
func TestConnectionLifecycle(t *testing.T) {
	const refused = Tunnel(255)
	states := []Tunnel{TunnelStopped, TunnelStarting, TunnelRunning, TunnelRemoved, TunnelRetrying}
	for _, tc := range []struct {
		method string
		do     func(*connection) error
		// to is by state, in the order of states.
		to [5]Tunnel
	}{
		{"connect", func(c *connection) error { return c.connect(true) },
			[5]Tunnel{TunnelStarting, refused, refused, refused, TunnelStarting}},
		{"connect out of its space", func(c *connection) error { return c.connect(false) },
			[5]Tunnel{TunnelRemoved, refused, refused, refused, refused}},
		{"resume", (*connection).resume,
			[5]Tunnel{refused, refused, TunnelStarting, TunnelStarting, TunnelStarting}},
		{"started", (*connection).started,
			[5]Tunnel{refused, TunnelRunning, refused, refused, refused}},
		{"start failed, retried", func(c *connection) error { return c.startFailed(true) },
			[5]Tunnel{refused, TunnelRetrying, refused, refused, refused}},
		{"start failed, down again", func(c *connection) error { return c.startFailed(false) },
			[5]Tunnel{refused, TunnelStopped, refused, refused, refused}},
		{"disconnect", (*connection).disconnect,
			[5]Tunnel{refused, refused, TunnelStopped, TunnelStopped, TunnelStopped}},
		{"remove", (*connection).remove,
			[5]Tunnel{TunnelStopped, refused, TunnelRemoved, TunnelRemoved, TunnelRemoved}},
	} {
		for i, from := range states {
			c := connection{state: from}
			err := tc.do(&c)
			want := tc.to[i]
			switch {
			case want == refused && (!errors.Is(err, errInvalidTransition) || c.state != from || c.refused != 1):
				t.Errorf("%s while %s: %v, now %s; want refused in place", tc.method, from, err, c.state)
			case want != refused && (err != nil || c.state != want || c.refused != 0):
				t.Errorf("%s while %s: %v, now %s; want %s", tc.method, from, err, c.state, want)
			}
		}
	}
}

func TestANewConnection(t *testing.T) {
	for _, tc := range []struct {
		connect, removed bool
		want             Tunnel
	}{
		{false, false, TunnelStopped},
		{false, true, TunnelStopped},
		{true, false, TunnelStarting},
		{true, true, TunnelRemoved},
	} {
		if c := newConnection(tc.connect, tc.removed); c.state != tc.want {
			t.Errorf("connect %v, removed %v: %s, want %s", tc.connect, tc.removed, c.state, tc.want)
		}
	}
}
