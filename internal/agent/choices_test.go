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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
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
	dp.membership = membershipOf(t, m, s.a, true, both)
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
				if n.Up && l.Active && l.Transport == transport {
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
			writePreferences(t, *c, &preferencesv1.Preferences{TransportChoices: map[string]*preferencesv1.TransportChoice{s.a.ID.String(): {Order: []string{"second"}}}})
		})
		b.carries(t, "second")
	})
}

// The member's order decides what is dialed and in which order, as long as the map
// has it; what can't be picked is refused.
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
		set := func(choice TransportChoice, want error) {
			t.Helper()
			if err := b.node.SetTransports(ctx, relay, choice); !errors.Is(err, want) {
				t.Errorf("%+v: %v, want %v", choice, err, want)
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

		set(TransportChoice{Order: []string{"second", memory.Name, "second"}}, nil)
		shows("second", memory.Name)
		b.carries(t, "second")
		set(TransportChoice{Order: []string{memory.Name}}, nil)
		b.carries(t, memory.Name)
		set(TransportChoice{Order: []string{memory.Name, "third"}}, ErrUnknownTransport)
		if err := b.node.SetTransports(ctx, s.b.ID, TransportChoice{}); !errors.Is(err, ErrUnknownNode) {
			t.Errorf("a node it doesn't link to: %v", err)
		}
		shows(memory.Name)

		// The other would answer, and isn't tried.
		first.refused.Store(true)
		set(TransportChoice{Order: []string{memory.Name}}, nil)
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		for range 10 {
			<-first.dials
		}
		if slices.ContainsFunc(neighborsOf(b.node.Status()), func(n path.NeighborStatus) bool { return n.Up }) {
			t.Errorf("a link that wasn't picked is up: %+v", neighborsOf(b.node.Status()))
		}

		set(TransportChoice{Order: []string{"second"}}, nil)
		b.carries(t, "second")
		first.refused.Store(false)
		follow(3, true)
		shows()
		b.carries(t, memory.Name)
		set(TransportChoice{Order: []string{"second"}}, ErrFallbackOnly)
		follow(4, false)
		shows("second")
		b.carries(t, "second")
	})
}

// gone is a relay of b's beside a that doesn't run.
var gone = exitID("us")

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
		set := func(relay netmap.NodeID, choice TransportChoice) {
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

		set(gone, TransportChoice{Off: true})
		off(gone)
		b.carries(t, memory.Name)
		soon(t, func() bool { st := b.node.Status(); return len(neighborsOf(st)) == 1 && st.Health().Level == HealthOK })

		set(s.a.ID, TransportChoice{Order: []string{memory.Name}})
		set(s.a.ID, TransportChoice{Off: true})
		off(gone)
		if st := b.node.Status(); st.Connection != ConnectionStopped {
			t.Errorf("without a relay the tunnel is %v", st.Connection)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		b.carries(t, memory.Name)

		// Off isn't in force once it would leave no relay; turning the other off
		// then is a choice of its own.
		set(gone, TransportChoice{})
		set(s.a.ID, TransportChoice{Off: true})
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
		if err := b.node.SetTransports(context.Background(), gone, TransportChoice{Off: true}); err != nil {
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
		s.deviceChains = []netmap.Chain{{Name: "us", ExitNode: gone}}
		s.deviceRules = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("us")}}
		b.maps <- s.withGone(t, 2)
		b.applied(t, 2)
		if err := b.node.SetTransports(context.Background(), gone, TransportChoice{Off: true}); err != nil {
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
		off := TransportChoice{Off: true}
		if err := b.node.SetTransports(context.Background(), gone, off); !errors.Is(err, ErrUnknownNode) {
			t.Errorf("a device turned off: %v", err)
		}
		if err := b.node.SetTransports(context.Background(), s.a.ID, off); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Connection != ConnectionStopped || st.EntryNodes[0].Choice.Off {
			t.Errorf("without a relay the tunnel is %v, relays %+v", st.Connection, st.EntryNodes)
		}
	})
}

// Both relays were turned off while there was a third: neither is off now, so turning one
// off is that one alone.
func TestTurningOneOffLeavesTheOtherOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		b := startDevice(t, s, reg, true, deviceOpt{prepare: func(c *Config, _ *Platform) {
			writeFile(t, c.MapPath(), s.withGone(t, 2), 0o600)
			off := &preferencesv1.TransportChoice{Off: true}
			writePreferences(t, *c, &preferencesv1.Preferences{TransportChoices: map[string]*preferencesv1.TransportChoice{s.a.ID.String(): off, gone.String(): off}})
		}})
		b.carries(t, memory.Name)
		if err := b.node.SetTransports(context.Background(), gone, TransportChoice{Off: true}); err != nil {
			t.Fatal(err)
		}
		st := b.node.Status()
		if st.Connection != ConnectionRunning || len(st.EntryNodes) != 2 {
			t.Fatalf("tunnel %v, relays %+v", st.Connection, st.EntryNodes)
		}
		for _, r := range st.EntryNodes {
			if r.Choice.Off != (r.ID == gone) {
				t.Errorf("relay %v: off is %v", r.ID, r.Choice.Off)
			}
		}
		b.carries(t, memory.Name)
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
				if err := b.node.SetTransports(context.Background(), s.a.ID, TransportChoice{Order: picked}); err != nil {
					t.Fatal(err)
				}
				b.carries(t, memory.Name)
			})
		})
	}
}

// withExits offers b the exits; its chains are nl through a, and de and us through
// nodes behind a.
func (s *testSpace) withExits(t *testing.T, version uint64, exits ...string) []byte {
	return s.buildBoth(t, version, func(a, b *netmap.Section) {
		a.Node.Egress = true
		b.Chains = []netmap.Chain{{Name: "nl", ExitNode: s.a.ID}}
		for i, name := range []string{"de", "us"} {
			id := exitID(name)
			v4, v6 := overlay(byte(10 + i))
			b.Peers = append(b.Peers, netmap.Peer{ID: id, WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: []netip.Addr{v4, v6}, Paths: []netmap.Path{{FirstHop: s.a.ID}}})
			b.Chains = append(b.Chains, netmap.Chain{Name: name, ExitNode: id})
		}
		b.Rules = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.ToChain("nl")}}
		b.Presets = netmap.RulePresets{Chain: "nl", Exits: exits}
	})
}

func exitID(chain string) netmap.NodeID { return netmap.NodeID{chain[0], chain[1]} }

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
		b.tunnel(t, ConnectionRunning)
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
		follow(2, "nl", "de")
		uses("nl", s.a.ID, "nl", "de")
		if err := b.node.SetExit(ctx, "us"); !errors.Is(err, ErrUnknownExit) {
			t.Errorf("a chain not offered as an exit: %v", err)
		}
		if err := b.node.SetExit(ctx, "de"); err != nil {
			t.Fatal(err)
		}
		uses("de", exitID("de"), "nl", "de")
		follow(3, "nl")
		uses("nl", s.a.ID, "nl")
		follow(4, "nl", "de")
		uses("de", exitID("de"), "nl", "de")

		// The router keeps the exit it had: the status doesn't call the new one
		// enforced.
		failing.Store(true)
		if err := b.node.SetExit(ctx, ""); !errors.Is(err, ErrSplitTunnelNotEnforced) {
			t.Errorf("got %v, want ErrSplitTunnelNotEnforced", err)
		}
		if st := b.node.Status(); st.Exit != "nl" || st.RulesEnforced {
			t.Errorf("exit %q, enforced %v, while laying it out fails", st.Exit, st.RulesEnforced)
		}
		failing.Store(false)
		soon(t, func() bool { return b.node.Status().RulesEnforced })
		uses("nl", s.a.ID, "nl", "de")

		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.node.SetExit(ctx, "de"); err != nil {
			t.Fatal(err)
		}
		if st := b.node.Status(); st.Exit != "de" {
			t.Errorf("disconnected: exit %q", st.Exit)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		uses("de", exitID("de"), "nl", "de")

		b.maps <- s.buildWithout(t, 5, s.b)
		b.tunnel(t, ConnectionRemoved)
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
		{"picked, but the space keeps the internet out", "space", "us", netmap.Direct, ""},
		{"everything into the tunnel", "off", "", netmap.Direct, "nl"},
		{"picked, everything into the tunnel", "off", "us", netmap.Direct, "us"},
		{"the space's rules name another", "space", "", netmap.ToChain("de"), "de"},
		{"picked over the space's rules", "space", "us", netmap.ToChain("de"), "us"},
	} {
		p := report{chosen: ruleChoice{c.splitTunnel, c.picked}, section: netmap.Section{
			Rules:   []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: c.byDefault}},
			Presets: netmap.RulePresets{Chain: "nl", Exits: []string{"nl", "us"}},
		}}
		if got := p.statusWith(nil).Exit; got != c.want {
			t.Errorf("%s: exit %q, want %q", c.name, got, c.want)
		}
	}
}
