package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// secondTransport is a second memory network under a name of its own.
type secondTransport struct{ transport.Transport }

func (secondTransport) Name() string { return "second" }

// withSecond gives a's and b's sections the second transport beside the first.
func (s *testSpace) withSecond(t *testing.T, version uint64, fallback bool) []byte {
	return s.buildBoth(t, version, func(a, b *netmap.Section) {
		at := netip.MustParseAddrPort("192.0.2.1:443")
		a.Node.Listeners = append(a.Node.Listeners, netmap.Listener{Transport: "second", Address: at})
		a.Inbound = append(a.Inbound, netmap.InboundLink{Peer: s.b.ID, Transport: "second", Credential: s.secret})
		b.Links[0].Endpoints = append(b.Links[0].Endpoints, netmap.Endpoint{Transport: "second", Address: at, Credential: s.secret, FallbackOnly: fallback})
	})
}

// startWithSecond runs a and b with both transports, a on a map that has them.
func startWithSecond(t *testing.T, s *testSpace, prepare func(*Config)) (a *runningNode, b *deviceNode) {
	return startWithBoth(t, s, memory.NewNetwork(memory.Datagram), prepare)
}

func startWithBoth(t *testing.T, s *testSpace, first transport.Transport, prepare func(*Config)) (a *runningNode, b *deviceNode) {
	reg, err := transport.NewRegistry(first, secondTransport{memory.NewNetwork(memory.Datagram)})
	if err != nil {
		t.Fatal(err)
	}
	both := everything
	both.Transports = []string{memory.Name, "second"}
	m, err := netmap.Verify(s.withSecond(t, 2, false), s.trust())
	if err != nil {
		t.Fatal(err)
	}
	a = newRunningNode()
	dp := a.dataPlane(t, reg, s.a, m)
	dp.Member = membershipOf(t, m, s.a, true, both)
	a.run(t, dp)
	synctest.Wait() // it listens
	return a, startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, _ *Platform) {
		c.Allowed = both
		writeFile(t, c.MapPath(), s.withSecond(t, 2, false), 0o600)
		prepare(c)
	}})
}

// carries waits until the device's link is up over transport.
func (d *deviceNode) carries(t *testing.T, transport string) {
	t.Helper()
	soon(t, func() bool {
		for _, n := range neighborsOf(d.node.Status()) {
			for _, l := range n.Links {
				if n.State == path.Up && l.Active && l.Transport == transport {
					return true
				}
			}
		}
		return false
	})
}

func TestAStoredTransportCarriesTheFirstLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, b := startWithSecond(t, s, func(c *Config) {
			choose(t, *c, domain.Choices{Transports: domain.TransportChoices{s.a.ID: {Order: []string{"second"}}}})
		})
		b.carries(t, "second")
	})
}

// The member's order decides what is dialed and in which order, as long as the map
// has it.
func TestOnlyThePickedTransportsAreTried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		first := refusing{memory.NewNetwork(memory.Datagram), new(atomic.Bool), make(chan struct{}, 100)}
		a, b := startWithBoth(t, s, first, func(*Config) {})
		ctx, relay := context.Background(), s.a.ID
		follow := func(version uint64, fallback bool) {
			t.Helper()
			env := s.withSecond(t, version, fallback)
			a.maps <- env
			a.applied(t, version)
			b.maps <- env
			b.applied(t, version)
		}
		set := func(order ...string) {
			t.Helper()
			if err := b.node.SetTransports(ctx, relay, domain.TransportChoice{Order: order}); err != nil {
				t.Errorf("%v: %v", order, err)
			}
		}
		shows := func(order ...string) {
			t.Helper()
			if got := b.node.Status().EntryNodes; len(got) != 1 || got[0].Choice.Off || !slices.Equal(got[0].Choice.Order, order) {
				t.Errorf("relays %+v, want the order %v", got, order)
			}
		}
		b.carries(t, memory.Name)
		shows()

		set("second", memory.Name)
		shows("second", memory.Name)
		b.carries(t, "second")
		set(memory.Name)
		b.carries(t, memory.Name)
		shows(memory.Name)

		// The other would answer, and isn't tried.
		first.refused.Store(true)
		set(memory.Name)
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		for range 10 {
			<-first.dials
		}
		if slices.ContainsFunc(neighborsOf(b.node.Status()), func(n path.NeighborStatus) bool { return n.State == path.Up }) {
			t.Errorf("a link that wasn't picked is up: %+v", neighborsOf(b.node.Status()))
		}

		set("second")
		b.carries(t, "second")
		first.refused.Store(false)
		follow(3, true)
		shows()
		b.carries(t, memory.Name)
		follow(4, false)
		shows("second")
		b.carries(t, "second")
	})
}

// gone is a relay of b's beside a that doesn't run.
var gone = exitID("exit3")

func (s *testSpace) withGone(t *testing.T, version uint64, edits ...func(*netmap.Peer)) []byte {
	return s.buildBoth(t, version, func(_, b *netmap.Section) {
		v4, v6 := overlay(9)
		b.Peers = append(b.Peers, netmap.Peer{ID: gone, WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: []netip.Addr{v4, v6}, Paths: []netmap.Path{{FirstHop: gone}}})
		for _, edit := range edits {
			edit(&b.Peers[len(b.Peers)-1])
		}
		b.Links = append(b.Links, netmap.Link{Peer: gone, Endpoints: []netmap.Endpoint{{Transport: memory.Name, Address: netip.MustParseAddrPort("192.0.2.9:443"), Credential: s.secret}}})
	})
}

// A relay that is off isn't dialed, and that is no problem of the device's. Turning
// off the last one that is on disconnects, and it is as it was after Connect.
func TestARelayIsTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{})
		ctx := context.Background()
		b.maps <- s.withGone(t, 2)
		b.applied(t, 2)
		soon(t, func() bool { return len(neighborsOf(b.node.Status())) == 2 })
		set := func(relay netmap.NodeID, choice domain.TransportChoice) {
			t.Helper()
			if err := b.node.SetTransports(ctx, relay, choice); err != nil {
				t.Fatal(err)
			}
		}
		off := func(want ...netmap.NodeID) {
			t.Helper()
			var got []netmap.NodeID
			for _, r := range b.node.Status().EntryNodes {
				if r.Choice.Off {
					got = append(got, r.ID)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("off: %v, want %v", got, want)
			}
		}

		set(gone, domain.TransportChoice{Off: true})
		off(gone)
		b.carries(t, memory.Name)
		soon(t, func() bool { st := b.node.Status(); return len(neighborsOf(st)) == 1 && st.Health().Level == HealthOK })

		set(s.a.ID, domain.TransportChoice{Order: []string{memory.Name}})
		set(s.a.ID, domain.TransportChoice{Off: true})
		off(gone)
		if st := b.node.Status(); st.Connection != domain.ConnectionStopped {
			t.Errorf("without a relay the tunnel is %v", st.Connection)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		b.carries(t, memory.Name)

		// Off isn't in force once it would leave no relay; turning the other off
		// then is a choice of its own.
		set(gone, domain.TransportChoice{})
		set(s.a.ID, domain.TransportChoice{Off: true})
		off(s.a.ID)
		b.maps <- s.build(t, 3)
		b.applied(t, 3)
		off()
		b.carries(t, memory.Name)
		b.maps <- s.withGone(t, 4)
		b.applied(t, 4)
		off(s.a.ID)
	})
}

// What only a relay that is off leads to stays the tunnel's, in mode lan too, where
// anything else goes out beside it.
func TestTheAddressesBehindARelayThatIsOffStayInTheTunnel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		lan := newOverlayAlone()
		b := startDevice(t, s, reg, true, lan.opt())
		b.maps <- s.withGone(t, 2)
		b.applied(t, 2)
		if err := b.node.SetTransports(context.Background(), gone, domain.TransportChoice{Off: true}); err != nil {
			t.Fatal(err)
		}
		soon(t, func() bool { return len(neighborsOf(b.node.Status())) == 1 })
		lan.table.mu.Lock()
		defer lan.table.mu.Unlock()
		nodes := lan.table.wants[len(lan.table.wants)-1].Nodes
		v4, v6 := overlay(9)
		if !slices.Contains(nodes, v4) || !slices.Contains(nodes, v6) {
			t.Errorf("the tunnel takes %v, want %v and %v among them", nodes, v4, v6)
		}
	})
}

// With the relay off that leads to the exit there is no internet, and the status says so.
func TestAnExitBehindARelayThatIsOffDoesntAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{})
		s.deviceChains = []netmap.Chain{{Name: "exit3", ExitNode: gone}}
		s.deviceRules = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("exit3")}}
		b.maps <- s.withGone(t, 2)
		b.applied(t, 2)
		if err := b.node.SetTransports(context.Background(), gone, domain.TransportChoice{Off: true}); err != nil {
			t.Fatal(err)
		}
		soon(t, func() bool { return len(neighborsOf(b.node.Status())) == 1 })
		if h := b.node.Status().Health(); h.Level != HealthDown || !slices.Equal(h.Problems, []Problem{ProblemExitNodeNoHandshake}) {
			t.Errorf("health %+v", h)
		}
	})
}

// A link to another device isn't one to a server: it isn't picked for, and with it alone
// the device is disconnected.
func TestAnotherDeviceIsNoRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{})
		b.maps <- s.withGone(t, 2, func(p *netmap.Peer) { p.Sleeps = true })
		b.applied(t, 2)
		b.carries(t, memory.Name)
		if got := b.node.Status().EntryNodes; len(got) != 1 || got[0].ID != s.a.ID {
			t.Errorf("relays %+v", got)
		}
		off := domain.TransportChoice{Off: true}
		if err := b.node.SetTransports(context.Background(), gone, off); !errors.Is(err, domain.ErrUnknownNode) {
			t.Errorf("a device turned off: %v", err)
		}
		if err := b.node.SetTransports(context.Background(), s.a.ID, off); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Connection != domain.ConnectionStopped || st.EntryNodes[0].Choice.Off {
			t.Errorf("without a relay the tunnel is %v, relays %+v", st.Connection, st.EntryNodes)
		}
	})
}

// refusing is a transport whose dials fail while refused is set.
type refusing struct {
	transport.Transport
	refused *atomic.Bool
	dials   chan struct{} // refused ones
}

func (r refusing) Dialer() transport.Dialer { return refusingDialer{r.Transport.Dialer(), r} }

type refusingDialer struct {
	transport.Dialer
	r refusing
}

func (d refusingDialer) Dial(ctx context.Context, address string, cfg transport.DialConfig) (transport.Link, error) {
	if d.r.refused.Load() {
		d.r.dials <- struct{}{}
		return nil, errors.New("refused")
	}
	return d.Dialer.Dial(ctx, address, cfg)
}

// A member whose link fell back picks the order it has already: its first transport is
// tried at once, however long it was to be left alone. So does going back to the
// space's order.
func TestAPickOfTheFirstTransportIsTriedAtOnce(t *testing.T) {
	for _, picked := range [][]string{{memory.Name, "second"}, nil} {
		t.Run(fmt.Sprint("picked ", picked), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				first := refusing{memory.NewNetwork(memory.Datagram), new(atomic.Bool), make(chan struct{}, 100)}
				first.refused.Store(true)
				s := newTestSpace(t)
				_, b := startWithBoth(t, s, first, func(*Config) {})
				b.carries(t, "second")
				// After the tenth failure it is left alone for minutes.
				for range 10 {
					<-first.dials
				}
				synctest.Wait()
				first.refused.Store(false)
				if err := b.node.SetTransports(context.Background(), s.a.ID, domain.TransportChoice{Order: picked}); err != nil {
					t.Fatal(err)
				}
				b.carries(t, memory.Name)
			})
		})
	}
}

// withExits offers b the exits; its chains are exit2 through a, and exit1 and exit3 through
// nodes behind a.
func (s *testSpace) withExits(t *testing.T, version uint64, exits ...string) []byte {
	return s.buildBoth(t, version, func(a, b *netmap.Section) {
		a.Node.Egress = true
		b.Chains = []netmap.Chain{{Name: "exit2", ExitNode: s.a.ID}}
		for i, name := range []string{"exit1", "exit3"} {
			id := exitID(name)
			v4, v6 := overlay(byte(10 + i))
			b.Peers = append(b.Peers, netmap.Peer{ID: id, WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: []netip.Addr{v4, v6}, Paths: []netmap.Path{{FirstHop: s.a.ID}}})
			b.Chains = append(b.Chains, netmap.Chain{Name: name, ExitNode: id})
		}
		b.Rules = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("exit2")}}
		b.Presets = netmap.RulePresets{Chain: "exit2", Exits: exits}
	})
}

func exitID(chain string) netmap.NodeID { return netmap.NodeID{chain[0], chain[len(chain)-1]} }

// A member picks among the exits the map offers and no other chain; the choice
// waits while the map doesn't offer it.
func TestAPickedExitIsTheDevices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		var failing atomic.Bool
		b := startDevice(t, s, reg, true, deviceOpt{tuning: func(tu *tuning) {
			tu.tableFault = func() error {
				if failing.Load() {
					return errLayout
				}
				return nil
			}
		}})
		ctx := context.Background()
		b.tunnel(t, domain.ConnectionRunning)
		if st := b.node.Status(); st.Exit != "" || len(st.Exits) != 0 {
			t.Errorf("a space with no way out offers %v, in use %q", st.Exits, st.Exit)
		}
		uses := func(chain string, exit netmap.NodeID, offered ...string) {
			t.Helper()
			st := b.node.Status()
			if st.Exit != chain || !slices.Equal(st.Exits, offered) || !st.RulesEnforced {
				t.Errorf("exit %q of %v, enforced %v; want %q of %v", st.Exit, st.Exits, st.RulesEnforced, chain, offered)
			}
			if got := st.DataPlane.Rules.DefaultExitNodes[0]; got != exit {
				t.Errorf("the internet leaves by %v, want %v", got, exit)
			}
		}
		follow := func(version uint64, exits ...string) {
			t.Helper()
			b.maps <- s.withExits(t, version, exits...)
			b.applied(t, version)
		}
		follow(2, "exit2", "exit1")
		uses("exit2", s.a.ID, "exit2", "exit1")
		if err := b.node.SetExit(ctx, "exit3"); !errors.Is(err, domain.ErrUnknownExit) {
			t.Errorf("a chain not offered as an exit: %v", err)
		}
		if err := b.node.SetExit(ctx, "exit1"); err != nil {
			t.Fatal(err)
		}
		uses("exit1", exitID("exit1"), "exit2", "exit1")
		follow(3, "exit2")
		uses("exit2", s.a.ID, "exit2")
		follow(4, "exit2", "exit1")
		uses("exit1", exitID("exit1"), "exit2", "exit1")

		// The router keeps the exit it had: the status doesn't call the new one
		// enforced.
		failing.Store(true)
		if err := b.node.SetExit(ctx, ""); !errors.Is(err, domain.ErrSplitTunnelNotEnforced) {
			t.Errorf("got %v, want ErrSplitTunnelNotEnforced", err)
		}
		if st := b.node.Status(); st.Exit != "exit2" || st.RulesEnforced {
			t.Errorf("exit %q, enforced %v, while laying it out fails", st.Exit, st.RulesEnforced)
		}
		failing.Store(false)
		soon(t, func() bool { return b.node.Status().RulesEnforced })
		uses("exit2", s.a.ID, "exit2", "exit1")

		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.node.SetExit(ctx, "exit1"); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Exit != "exit1" {
			t.Errorf("disconnected: exit %q", st.Exit)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		uses("exit1", exitID("exit1"), "exit2", "exit1")

		b.maps <- s.buildWithout(t, 5, s.b)
		b.tunnel(t, domain.ConnectionRemoved)
		if st := b.node.Status(); len(st.Exits) != 0 || len(st.EntryNodes) != 0 {
			t.Errorf("removed, but offers %v and links to %v", st.Exits, st.EntryNodes)
		}
	})
}

// The status names the exit that the rules in force use, not the first one offered.
func TestTheExitInUseIsTheRules(t *testing.T) {
	for _, c := range []struct {
		name, splitTunnel, picked string
		byDefault                 netmap.Action
		want                      string
	}{
		{"the space keeps the internet out", "space", "", netmap.Direct, ""},
		{"picked, but the space keeps the internet out", "space", "exit3", netmap.Direct, ""},
		{"everything into the tunnel", "off", "", netmap.Direct, "exit2"},
		{"picked, everything into the tunnel", "off", "exit3", netmap.Direct, "exit3"},
		{"the space's rules name another", "space", "", netmap.ToChain("exit1"), "exit1"},
		{"picked over the space's rules", "space", "exit3", netmap.ToChain("exit1"), "exit3"},
	} {
		p := report{chosen: ruleChoice{c.splitTunnel, c.picked}, section: netmap.Section{
			Rules:   []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: c.byDefault}},
			Presets: netmap.RulePresets{Chain: "exit2", Exits: []string{"exit2", "exit3"}},
		}}
		if got := p.statusWith(nil).Exit; got != c.want {
			t.Errorf("%s: exit %q, want %q", c.name, got, c.want)
		}
	}
}
