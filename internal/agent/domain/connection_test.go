package domain_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

const (
	stopped  = domain.ConnectionStopped
	starting = domain.ConnectionStarting
	running  = domain.ConnectionRunning
	removed  = domain.ConnectionRemoved
	retrying = domain.ConnectionRetrying
	serving  = domain.ConnectionServing
	refused  = domain.ConnectionState(255)
)

// in is a connection brought to each state by its own moves.
var in = map[domain.ConnectionState]func() *domain.Connection{
	stopped:  func() *domain.Connection { return domain.NewConnection(false, false) },
	starting: func() *domain.Connection { return domain.NewConnection(true, false) },
	running:  func() *domain.Connection { c := domain.NewConnection(true, false); _ = c.Started(); return c },
	removed:  func() *domain.Connection { return domain.NewConnection(true, true) },
	retrying: func() *domain.Connection {
		c := domain.NewConnection(true, true)
		_, _ = c.MapTaken(false)
		_ = c.StartFailed()
		return c
	},
	serving: func() *domain.Connection { c := domain.NewConnection(true, false); _ = c.Served(true); return c },
}

// The table of doc.go: every move from every state.
func TestTheConnectionsTable(t *testing.T) {
	type to struct {
		state domain.ConnectionState
		step  domain.Step
	}
	const stay, start, apply, stop = domain.Stay, domain.Start, domain.Apply, domain.Stop
	no := to{refused, stay}
	only := func(f func(*domain.Connection) error) func(*domain.Connection) (domain.Step, error) {
		return func(c *domain.Connection) (domain.Step, error) { return stay, f(c) }
	}
	states := []domain.ConnectionState{stopped, starting, running, removed, retrying, serving}
	for _, tc := range []struct {
		move string
		do   func(*domain.Connection) (domain.Step, error)
		to   [6]to // in the order of states
	}{
		{"connect", func(c *domain.Connection) (domain.Step, error) { return c.Connect(false) },
			[6]to{{starting, start}, no, {running, stay}, {removed, stay}, {starting, start}, no}},
		{"connect while out", func(c *domain.Connection) (domain.Step, error) { return c.Connect(true) },
			[6]to{{removed, stay}, no, {running, stay}, {removed, stay}, {removed, stay}, no}},
		{"disconnect", (*domain.Connection).Disconnect,
			[6]to{{stopped, stay}, no, {stopped, stop}, {stopped, stop}, {stopped, stop}, no}},
		{"a map that fits", func(c *domain.Connection) (domain.Step, error) { return c.MapTaken(false) },
			[6]to{{stopped, stay}, no, {running, apply}, {starting, start}, {starting, start}, {serving, apply}}},
		{"a map it is out of", func(c *domain.Connection) (domain.Step, error) { return c.MapTaken(true) },
			[6]to{{stopped, stop}, {removed, stop}, {removed, stop}, {removed, stop}, {removed, stop}, {removed, stop}}},
		{"retry due", func(c *domain.Connection) (domain.Step, error) { return c.RetryDue(), nil },
			[6]to{{stopped, stay}, {starting, stay}, {running, apply}, {removed, stay}, {starting, start}, {serving, stay}}},
		{"mode changed", func(c *domain.Connection) (domain.Step, error) { return c.ModeChanged(), nil },
			[6]to{{stopped, stay}, {starting, stay}, {starting, start}, {removed, stay}, {starting, start}, {serving, stay}}},
		{"started", only((*domain.Connection).Started),
			[6]to{no, {running, stay}, no, no, no, no}},
		{"first start failed", only((*domain.Connection).StartFailed),
			[6]to{no, {stopped, stay}, no, no, no, no}},
		{"served", only(func(c *domain.Connection) error { return c.Served(true) }),
			[6]to{no, {serving, stay}, no, {removed, stay}, {serving, stay}, {serving, stay}}},
		{"served nothing", only(func(c *domain.Connection) error { return c.Served(false) }),
			[6]to{no, {retrying, stay}, no, {removed, stay}, {retrying, stay}, {retrying, stay}}},
		{"end", only(func(c *domain.Connection) error { c.End(); return nil }),
			[6]to{{stopped, stay}, {stopped, stay}, {stopped, stay}, {stopped, stay}, {stopped, stay}, {stopped, stay}}},
		{"quit", only((*domain.Connection).Quit),
			[6]to{{stopped, stay}, no, no, no, no, no}},
		{"leave", only((*domain.Connection).Leave),
			[6]to{{stopped, stay}, no, no, no, no, no}},
	} {
		for i, from := range states {
			c := in[from]()
			if c.State() != from {
				t.Fatalf("made %s, want %s", c.State(), from)
			}
			step, err := tc.do(c)
			want := tc.to[i]
			var invalid *domain.InvalidMoveError
			switch {
			case want.state == refused:
				if !errors.As(err, &invalid) || invalid.State != from || !ddd.IsDomainError(err) || c.State() != from || step != stay || c.Refused() != 1 {
					t.Errorf("%s while %s: %v, step %d, now %s; want refused in place", tc.move, from, err, step, c.State())
				}
			case err != nil || c.State() != want.state || step != want.step || c.Refused() != 0:
				t.Errorf("%s while %s: %v, step %d, now %s; want step %d to %s", tc.move, from, err, step, c.State(), want.step, want.state)
			}
		}
	}
}

// Only a Connect of the member's that fails gives up; every other start is tried again.
func TestAFailedStartIsTriedAgainUnlessTheMemberAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		from domain.ConnectionState
		move func(*domain.Connection)
		want domain.ConnectionState
	}{
		"connect":                {stopped, func(c *domain.Connection) { _, _ = c.Connect(false) }, stopped},
		"connect while retrying": {retrying, func(c *domain.Connection) { _, _ = c.Connect(false) }, retrying},
		"back in the map":        {removed, func(c *domain.Connection) { _, _ = c.MapTaken(false) }, retrying},
		"retry":                  {retrying, func(c *domain.Connection) { c.RetryDue() }, retrying},
		"mode changed":           {running, func(c *domain.Connection) { c.ModeChanged() }, retrying},
	} {
		c := in[tc.from]()
		tc.move(c)
		if err := c.StartFailed(); err != nil || c.State() != tc.want || c.MeantUp() != (tc.want == retrying) {
			t.Errorf("%s: %v, %s, meant up %v; want %s", name, err, c.State(), c.MeantUp(), tc.want)
		}
	}
}

func TestAStartUnderTheServiceFollowsTheBootsRecord(t *testing.T) {
	yes, no := true, false
	for _, onBoot := range []bool{true, false} {
		if !domain.StartsConnected(&yes, onBoot) || domain.StartsConnected(&no, onBoot) || domain.StartsConnected(nil, onBoot) != onBoot {
			t.Errorf("connect-on-boot %v", onBoot)
		}
	}
	if s := domain.NewConnection(false, true).State(); s != stopped {
		t.Errorf("not connecting on a map it is out of: %s", s)
	}
}

func TestAConnectionTellsEachTimeItCameUp(t *testing.T) {
	c := in[running]()
	c.ModeChanged()
	_ = c.StartFailed()
	c.RetryDue()
	_ = c.Started()
	if got := c.PopEvents(); !slices.Equal(got, []domain.Event{domain.Connected, domain.Connected}) {
		t.Errorf("recorded %v", got)
	}
}
