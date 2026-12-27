package agent

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"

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
		a.Inbound = append(a.Inbound, netmap.InboundLink{Peer: s.b.ID, PeerKind: netmap.NodeDevice, Transport: "second", Credential: s.secret})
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
	dp := a.dataPlane(reg, s.a, m)
	dp.Allowed = both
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
			writePreferences(t, *c, &preferencesv1.Preferences{Transports: map[string]string{s.a.ID.String(): "second"}})
		})
		b.carries(t, "second")
	})
}

// The transport a member puts first carries the link at once, and gives way while
// the map keeps it as a fallback; what can't be picked is refused.
func TestAPickedTransportGoesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		a, b := startWithSecond(t, s, func(*Config) {})
		ctx, relay := context.Background(), s.a.ID
		follow := func(version uint64, fallback bool) {
			t.Helper()
			env := s.withSecond(t, version, fallback)
			a.maps <- env
			a.applied(t, version)
			b.maps <- env
			b.applied(t, version)
		}
		shows := func(picked string, order ...RelayTransport) {
			t.Helper()
			want := []RelayStatus{{ID: relay, Name: relay.String(), Transports: order, Picked: picked}}
			if got := b.node.Status().Relays; !reflect.DeepEqual(got, want) {
				t.Errorf("relays %+v, want %+v", got, want)
			}
		}
		mem, second := RelayTransport{Name: memory.Name}, RelayTransport{Name: "second"}
		b.carries(t, memory.Name)
		shows("", mem, second)

		if err := b.node.SetTransport(ctx, relay, "second"); err != nil {
			t.Fatal(err)
		}
		shows("second", second, mem)
		b.carries(t, "second")
		for _, c := range []struct {
			node      netmap.NodeID
			transport string
			want      error
		}{{s.b.ID, "second", ErrUnknownNode}, {relay, "third", ErrUnknownTransport}} {
			if err := b.node.SetTransport(ctx, c.node, c.transport); !errors.Is(err, c.want) {
				t.Errorf("%v over %s: %v, want %v", c.node, c.transport, err, c.want)
			}
		}

		follow(3, true)
		fallback := RelayTransport{Name: "second", FallbackOnly: true}
		shows("", mem, fallback)
		b.carries(t, memory.Name)
		if err := b.node.SetTransport(ctx, relay, "second"); !errors.Is(err, ErrFallbackOnly) {
			t.Errorf("a fallback picked: %v", err)
		}
		follow(4, false)
		b.carries(t, "second")

		// Disconnected, the choice is taken as well.
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.node.SetTransport(ctx, relay, ""); err != nil {
			t.Fatal(err)
		}
		shows("", mem, second)
		if err := b.node.SetTransport(ctx, relay, "second"); err != nil {
			t.Fatal(err)
		}
		if err := b.node.Connect(ctx); err != nil {
			t.Fatal(err)
		}
		b.carries(t, "second")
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

// A member whose link fell back picks the transport that is first already: it is
// tried at once, however long it was to be left alone. So does going back to the
// space's order.
func TestAPickOfTheFirstTransportIsTriedAtOnce(t *testing.T) {
	for _, picked := range []string{memory.Name, ""} {
		t.Run("picked "+picked, func(t *testing.T) {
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
				if err := b.node.SetTransport(context.Background(), s.a.ID, picked); err != nil {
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
		a.Node.AllowEgress = true
		b.Chains = []netmap.Chain{{Name: "nl", Exit: s.a.ID}}
		for i, name := range []string{"de", "us"} {
			id := exitID(name)
			v4, v6 := overlay(byte(10 + i))
			b.Peers = append(b.Peers, netmap.Peer{ID: id, WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: []netip.Addr{v4, v6}, Paths: []netmap.Path{{FirstHop: s.a.ID}}})
			b.Chains = append(b.Chains, netmap.Chain{Name: name, Exit: id})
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
		b.tunnel(t, TunnelRunning)
		if st := b.node.Status(); st.Exit != "" || len(st.Exits) != 0 {
			t.Errorf("a space with no way out offers %v, in use %q", st.Exits, st.Exit)
		}
		uses := func(chain string, exit netmap.NodeID, offered ...string) {
			t.Helper()
			st := b.node.Status()
			if st.Exit != chain || !slices.Equal(st.Exits, offered) || !st.RulesEnforced {
				t.Errorf("exit %q of %v, enforced %v; want %q of %v", st.Exit, st.Exits, st.RulesEnforced, chain, offered)
			}
			if got := st.DataPlane.Rules.DefaultExits[0]; got != exit {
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
		b.tunnel(t, TunnelRemoved)
		if st := b.node.Status(); len(st.Exits) != 0 || len(st.Relays) != 0 {
			t.Errorf("removed, but offers %v and links to %v", st.Exits, st.Relays)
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
		p := report{mode: ModeDevice, chosen: ruleChoice{c.splitTunnel, c.picked}, section: netmap.Section{
			Rules:   []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: c.byDefault}},
			Presets: netmap.RulePresets{Chain: "nl", Exits: []string{"nl", "us"}},
		}}
		if got := p.statusWith(nil).Exit; got != c.want {
			t.Errorf("%s: exit %q, want %q", c.name, got, c.want)
		}
	}
}
