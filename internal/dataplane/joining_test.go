package dataplane_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/jointest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// machine asks to join s until the test ends.
type machine struct {
	key     netmap.WireGuardPrivateKey
	request join.Request
	ask     join.Ask
	answers chan join.Answer
	links   chan struct{} // a connection came up or closed
	stop    context.CancelFunc
	giveUp  context.CancelCauseFunc
	stopped chan struct{}
}

func askToJoin(t *testing.T, s *jointest.Space, host string) *machine {
	t.Helper()
	key := netmap.GenerateWireGuardKey()
	m := &machine{
		key: key,
		request: join.Request{
			WireGuardKey: key.Public(), MapKey: netmap.GenerateNodeKey().Public(), Host: host, LAN: true,
		},
		links: make(chan struct{}, 100),
	}
	sealed, err := m.request.Seal(s.Link.Admin)
	if err != nil {
		t.Fatal(err)
	}
	m.asks(t, s, join.Ask{Machine: join.MachineTag(m.request.WireGuardKey), Sealed: [join.SealedSize]byte(sealed)})
	return m
}

// asks begins to ask, for the first time or once m gave up.
func (m *machine) asks(t *testing.T, s *jointest.Space, ask join.Ask) {
	t.Helper()
	m.ask, m.answers, m.stopped = ask, make(chan join.Answer, 100), make(chan struct{})
	stopped, answers := m.stopped, m.answers
	var ctx context.Context
	ctx, m.giveUp = context.WithCancelCause(context.Background())
	ctx, m.stop = context.WithCancel(ctx)
	opts := jointest.FastPaths
	opts.OnLinks = func() {
		select {
		case m.links <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(stopped)
		if err := dataplane.AskToJoin(ctx, s.Registry, s.Link, ask, opts, func(a join.Answer) { answers <- a }); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { m.stop(); <-stopped })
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

// comesIn runs the approved machine as a node, with a map of the given version.
func (m *machine) comesIn(t *testing.T, s *jointest.Space, a *join.Approval, version uint64) {
	t.Helper()
	secret, err := a.Credential(m.key)
	if err != nil {
		t.Fatal(err)
	}
	opts, up := jointest.FastPaths, make(chan struct{}, 1)
	opts.OnUp = func() {
		select {
		case up <- struct{}{}:
		default:
		}
	}
	e, err := dataplane.NewEngine(dataplane.EngineConfig{
		ID: a.Node, Space: transport.SpaceID(s.Link.Space), WireGuardKey: m.key,
		Registry: s.Registry, TUN: tuntest.NewChannelTUN().TUN(), Path: opts,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	e.SetMapVersion(version)
	server := s.Link.Server
	server.Credential = secret
	if err := e.Apply(context.Background(), netmap.Section{
		Node: netmap.NodeSettings{
			ID: a.Node, Switches: netmap.Switches{LAN: true}, IPv4: a.IPv4.Addr(), IPv6: a.IPv6.Addr(),
			IPv4Network: a.IPv4.Masked(), IPv6Network: a.IPv6.Masked(),
		},
		Links: []netmap.Link{{Peer: a.Server, Endpoints: []netmap.Endpoint{server}}},
		Peers: []netmap.Peer{{ID: a.Server, WireGuardKey: a.ServerKey, Addresses: a.ServerAddresses, Paths: []netmap.Path{{FirstHop: a.Server}}}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-up:
	case <-time.After(20 * time.Second):
		t.Fatal("the approved machine didn't come in")
	}
}

// The link counts until the approved machine runs its own map, and not a moment after.
func TestAPlaceEndsWhenItsMachineHasComeIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := jointest.NewSpace(t)
		first := askToJoin(t, s, "laptop")
		first.hears(t, join.Kept)
		s.Approve(first.request)
		a := first.hears(t, join.Approved).Approval
		first.stop()
		<-first.stopped

		first.comesIn(t, s, a, 0) // for its first map
		bubble.Pass(time.Minute)
		s.Server.DropExpired()
		if open := s.Server.OpenPlaces(); len(open) != 1 {
			t.Errorf("%d open places before the machine has its map, want 1", len(open))
		}
		second := askToJoin(t, s, "another with the link")
		second.hears(t, join.Used)
		second.stop()
		<-second.stopped

		first.comesIn(t, s, a, 1)
		bubble.Pass(time.Minute)
		before := s.Server.Inbound(linksettings.UDP)
		if open := s.Server.OpenPlaces(); len(open) != 0 {
			t.Errorf("open for a machine that is in: %v", open)
		}
		if links, _ := before.Snapshot(); len(links) != 2 {
			t.Errorf("%d secrets count, want the machine's and the place's", len(links))
		}
		asker := askToJoin(t, s, "another with the link")
		bubble.Pass(time.Minute)
		s.Server.DropExpired()
		if links, _ := before.Snapshot(); len(links) != 1 || links[0].Peer.Place {
			t.Errorf("the link's secret still counts: %d", len(links))
		}
		s.Reapply()
		if links, _ := before.Snapshot(); len(links) != 1 || links[0].Peer.Place {
			t.Error("the next map brought the place back")
		}
		bubble.Pass(time.Minute)
		if len(asker.answers) != 0 {
			t.Errorf("the place still answers: %v", (<-asker.answers).Outcome)
		}
	})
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

// A machine that takes its request back keeps the place: nobody else with the link gets it,
// not even who withdraws in that machine's name.
func TestAWithdrawnRequestKeepsThePlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := jointest.NewSpace(t, memory.Latency(20*time.Millisecond))
		waiting := func() int {
			bubble.Pass(time.Second)
			w, _ := s.Server.Waiting()
			return len(w)
		}
		usedFor := func(host string) {
			t.Helper()
			m := askToJoin(t, s, host)
			m.hears(t, join.Used)
			m.giveUp(join.ErrWithdrawn)
			bubble.Pass(time.Second)
		}
		withdraws := func(tag join.Tag) {
			m := &machine{links: make(chan struct{}, 100)}
			m.asks(t, s, join.Withdrawal(tag))
			bubble.Pass(time.Second)
			m.stop()
		}
		withdraws(join.Tag{}) // where nobody has asked it takes no place
		first := askToJoin(t, s, "laptop")
		first.hears(t, join.Kept)
		if usedFor("a copy of the link"); waiting() != 1 {
			t.Error("another machine took the request back")
		}
		if first.giveUp(join.ErrWithdrawn); waiting() != 0 {
			t.Error("the admin still sees the request")
		}
		usedFor("a copy, after the withdrawal")

		first.asks(t, s, first.ask)
		first.hears(t, join.Kept)
		if waiting() != 1 || s.Request() != first.request {
			t.Error("the machine's own request isn't back")
		}
		first.stop()
		<-first.stopped
		withdraws(first.ask.Machine)
		usedFor("a copy, after a forged withdrawal")
		first.asks(t, s, first.ask)
		if first.hears(t, join.Kept); waiting() != 1 {
			t.Error("a forged withdrawal shuts the machine out")
		}
	})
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
