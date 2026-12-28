package path_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// unreachable fails every dial while down is set, as with no route to the
// far end, and dials over the fabric's network otherwise.
type unreachable struct {
	f    *fabric
	down *atomic.Bool
}

func (d unreachable) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if d.down.Load() {
		return nil, errors.New("no route to host")
	}
	return d.f.tr.Dial(ctx, endpoint, cfg)
}

// unanswered holds every dial until open is closed, as a far end that
// hasn't answered a handshake yet, then dials over the fabric's network.
type unanswered struct {
	f    *fabric
	open chan struct{}
}

func (d unanswered) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-d.open:
	}
	return d.f.tr.Dial(ctx, endpoint, cfg)
}

// dialB makes A dial B through dialer.
func dialB(f *fabric, dialer transport.Dialer) *fnode {
	f.add("A", "B")
	secret := f.accept("B", "A", transport.SpaceID{})
	a := f.node("A")
	a.table.Links = []path.Link{{Node: id("B"), Endpoints: []path.Endpoint{{
		Transport: memory.Name, Dialer: dialer, Address: "B",
		Config: transport.DialConfig{Credential: secret},
	}}}}
	a.Update(a.table)
	return a
}

// wantDownNoLinks fails unless B is listed at A as dialed, down, no links.
func wantDownNoLinks(t *testing.T, f *fabric) {
	t.Helper()
	s, ok := f.neighbor("A", "B")
	switch {
	case !ok:
		t.Fatal("B, dialed with no link, isn't listed")
	case s.Up || !s.Dialed || len(s.Links) != 0:
		t.Fatalf("B = %+v, want dialed, down, no links", s)
	}
}

// waitUpOnce waits for B up at A and checks it is listed once.
func waitUpOnce(t *testing.T, f *fabric, a *fnode) {
	t.Helper()
	f.waitUp("A", "B")
	listed := 0
	for _, s := range a.Neighbors() {
		if s.Node == id("B") {
			listed++
		}
	}
	if listed != 1 {
		t.Fatalf("B, linked, is listed %d times", listed)
	}
}

// A dial that has failed lists the node, down, at once: no time
// passes, so DialTimeout can't be what lists it.
func TestNeighborsListAFailedDialAtOnce(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		var down atomic.Bool
		down.Store(true)
		a := dialB(f, unreachable{f: f, down: &down})
		synctest.Wait()
		wantDownNoLinks(t, f)

		down.Store(false)
		waitUpOnce(t, f, a)
	})
}

// A first dial still waiting for an answer isn't down until DialTimeout has
// passed since it started; a link that comes up shows it up.
func TestNeighborsListAnUnansweredDialPastTheDialTimeout(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		open := make(chan struct{})
		a := dialB(f, unanswered{f: f, open: open})

		pass(path.DefaultDialTimeout - step)
		if s, _ := f.neighbor("A", "B"); !s.Dialing {
			t.Fatalf("before the dial timeout: %+v", s)
		}
		pass(step)
		wantDownNoLinks(t, f)
		if s, _ := f.neighbor("A", "B"); s.Dialing {
			t.Fatalf("after a dial failed: %+v", s)
		}

		close(open)
		waitUpOnce(t, f, a)
	})
}

// patient's dials take most of the time it says they may.
type patient struct{ f *fabric }

func (patient) DialTimeout() time.Duration { return 4 * path.DefaultDialTimeout }

func (d patient) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(3 * path.DefaultDialTimeout):
	}
	return d.f.tr.Dial(ctx, endpoint, cfg)
}

func TestASlowDialerHasItsOwnTime(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		began := time.Now()
		waitUpOnce(t, f, dialB(f, patient{f}))
		if took := time.Since(began); took > 4*path.DefaultDialTimeout {
			t.Errorf("up after %v: not by the first dial", took)
		}
	})
}

// A neighbor's UpSince is when its link came up, on the node's clock, and
// stays there as the clock moves on: a reader compares it with other
// instants instead of subtracting UpFor from a clock reading of its own,
// which a stall in between would move.
func TestANeighborsUpSinceIsWhenItCameUp(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		a := dialB(f, f.tr)
		waitUpOnce(t, f, a)
		first, _ := f.neighbor("A", "B")
		if want := time.Now().Add(-first.UpFor); !first.UpSince.Equal(want) {
			t.Fatalf("up since %v, want the clock less UpFor, %v", first.UpSince, want)
		}
		pass(3 * time.Second)
		later, ok := f.neighbor("A", "B")
		if !ok || !later.Up || !later.UpSince.Equal(first.UpSince) || later.UpFor < first.UpFor+3*time.Second {
			t.Fatalf("3 s later: %+v, want up since %v", later, first.UpSince)
		}
	})
}
