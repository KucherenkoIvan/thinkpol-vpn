package dataplane_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/jointest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// machine asks to join s until the test ends.
type machine struct {
	request join.Request
	answers chan join.Answer
	links   chan struct{} // a connection came up or closed
	stop    context.CancelFunc
	stopped chan struct{}
}

func askToJoin(t *testing.T, s *jointest.Space, host string) *machine {
	t.Helper()
	m := &machine{
		request: join.Request{
			WireGuardKey: netmap.GenerateWireGuardKey().Public(), MapKey: netmap.GenerateNodeKey().Public(), Host: host, Overlay: true,
		},
		answers: make(chan join.Answer, 100), links: make(chan struct{}, 100), stopped: make(chan struct{}),
	}
	sealed, err := m.request.Seal(s.Link.Admin)
	if err != nil {
		t.Fatal(err)
	}
	ask := join.Ask{Machine: join.MachineTag(m.request.WireGuardKey), Sealed: [join.SealedSize]byte(sealed)}
	var ctx context.Context
	ctx, m.stop = context.WithCancel(context.Background())
	opts := jointest.FastPaths
	opts.OnLinks = func() {
		select {
		case m.links <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(m.stopped)
		if err := dataplane.AskToJoin(ctx, s.Registry, s.Link, ask, opts, func(a join.Answer) { m.answers <- a }); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { m.stop(); <-m.stopped })
	return m
}

func (m *machine) hears(t *testing.T, want join.Outcome) join.Answer {
	t.Helper()
	select {
	case a := <-m.answers:
		if a.Outcome != want {
			t.Fatalf("told %v, want %v", a.Outcome, want)
		}
		return a
	case <-time.After(20 * time.Second):
		t.Fatalf("not told %v", want)
		return join.Answer{}
	}
}

func TestAMachineIsApproved(t *testing.T) {
	t.Parallel()
	s := jointest.NewSpace(t, memory.Latency(20*time.Millisecond))
	first := askToJoin(t, s, "laptop")
	first.hears(t, join.Kept)
	if r := s.Request(); r != first.request {
		t.Errorf("the admin reads %+v, want %+v", r, first.request)
	}
	if st := s.Server.Status(); len(st.Neighbors) != 0 || len(st.Skipped) != 0 {
		t.Errorf("a machine that only asks shows in the status: %+v, %+v", st.Neighbors, st.Skipped)
	}

	s.Approve(first.request)
	a := first.hears(t, join.Approved).Approval
	if a.IPv4.String() != "100.64.0.2/16" || a.IPv6.String() != "fd00:1:2::2/48" || len(a.ServerAddresses) != 2 {
		t.Errorf("approved with %+v", a)
	}
	if waiting, _ := s.Server.Waiting(); len(waiting) != 0 {
		t.Error("an approved request still waits")
	}
	first.stop()
	<-first.stopped
	askToJoin(t, s, "another with the link").hears(t, join.Used)
}

func TestTheSecondMachineIsToldTheLinkIsUsed(t *testing.T) {
	t.Parallel()
	s := jointest.NewSpace(t)
	first := askToJoin(t, s, "laptop")
	first.hears(t, join.Kept)
	first.stop()
	<-first.stopped
	askToJoin(t, s, "another").hears(t, join.Used)
	if r := s.Request(); r != first.request {
		t.Errorf("the second request took the first one's place: %+v", r)
	}
}

func TestAMachineIsDeclined(t *testing.T) {
	t.Parallel()
	s := jointest.NewSpace(t)
	m := askToJoin(t, s, "laptop")
	m.hears(t, join.Kept)
	s.Decline()
	m.hears(t, join.Declined)
	m.stop()
	<-m.stopped
	// one that was off when it happened
	askToJoin(t, s, "laptop").hears(t, join.Declined)
}

func TestARestartedServerIsAskedAgain(t *testing.T) {
	t.Parallel()
	s := jointest.NewSpace(t)
	m := askToJoin(t, s, "laptop")
	m.hears(t, join.Kept)
	s.Start()
	m.hears(t, join.Kept)
	if r := s.Request(); r != m.request {
		t.Errorf("the admin reads %+v, want %+v", r, m.request)
	}
}

// A place ends without a map that says so: its request goes, a machine is told until
// the server drops the secret, and hears nothing from then on.
func TestAPlaceEndsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := jointest.NewSpace(t)
		first := askToJoin(t, s, "laptop")
		first.hears(t, join.Kept)
		first.stop()
		<-first.stopped
		_, changed := s.Server.Waiting()
		bubble.Pass(8 * 24 * time.Hour)
		late := askToJoin(t, s, "laptop")
		late.hears(t, join.Ended)
		late.stop()
		<-late.stopped

		s.Server.DropExpired()
		select {
		case <-changed:
		default:
			t.Error("the admin isn't told that a request is gone")
		}
		if waiting, _ := s.Server.Waiting(); len(waiting) != 0 {
			t.Error("a request still waits after its place's end")
		}
		m := askToJoin(t, s, "laptop")
		bubble.Pass(time.Minute)
		if len(m.answers) != 0 {
			t.Errorf("the place still answers: %v", (<-m.answers).Outcome)
		}
	})
}
