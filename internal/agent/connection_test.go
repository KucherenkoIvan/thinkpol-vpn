package agent

import (
	"errors"
	"testing"
)

// Every method from every state: the state it moves to, or refused, in
// place.
func TestConnectionLifecycle(t *testing.T) {
	const refused = ConnectionState(255)
	states := []ConnectionState{ConnectionStopped, ConnectionStarting, ConnectionRunning, ConnectionRemoved, ConnectionRetrying}
	for _, tc := range []struct {
		method string
		do     func(*connection) error
		// to is by state, in the order of states.
		to [5]ConnectionState
	}{
		{"connect", func(c *connection) error { return c.connect(true) },
			[5]ConnectionState{ConnectionStarting, refused, refused, refused, ConnectionStarting}},
		{"connect out of its space", func(c *connection) error { return c.connect(false) },
			[5]ConnectionState{ConnectionRemoved, refused, refused, refused, refused}},
		{"resume", (*connection).resume,
			[5]ConnectionState{refused, refused, ConnectionStarting, ConnectionStarting, ConnectionStarting}},
		{"started", (*connection).started,
			[5]ConnectionState{refused, ConnectionRunning, refused, refused, refused}},
		{"start failed, retried", func(c *connection) error { return c.startFailed(true) },
			[5]ConnectionState{refused, ConnectionRetrying, refused, refused, refused}},
		{"start failed, down again", func(c *connection) error { return c.startFailed(false) },
			[5]ConnectionState{refused, ConnectionStopped, refused, refused, refused}},
		{"disconnect", (*connection).disconnect,
			[5]ConnectionState{refused, refused, ConnectionStopped, ConnectionStopped, ConnectionStopped}},
		{"remove", (*connection).remove,
			[5]ConnectionState{ConnectionStopped, refused, ConnectionRemoved, ConnectionRemoved, ConnectionRemoved}},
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
		want             ConnectionState
	}{
		{false, false, ConnectionStopped},
		{false, true, ConnectionStopped},
		{true, false, ConnectionStarting},
		{true, true, ConnectionRemoved},
	} {
		if c := newConnection(tc.connect, tc.removed); c.state != tc.want {
			t.Errorf("connect %v, removed %v: %s, want %s", tc.connect, tc.removed, c.state, tc.want)
		}
	}
}
