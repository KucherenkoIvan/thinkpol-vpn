package dataplane_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// fakeRouteTable records what the engine enforces; failing makes the next
// calls fail.
type fakeRouteTable struct {
	mu      sync.Mutex
	calls   []dataplane.RouteTableWant
	failing int
	closed  bool
	// hold, if set, keeps Enforce until it is closed; entered hears
	// when an Enforce is held, held is the Want it holds.
	hold, entered chan struct{}
	held          dataplane.RouteTableWant
}

var errKernel = errors.New("the kernel said no")

func (f *fakeRouteTable) Enforce(_ context.Context, w dataplane.RouteTableWant) error {
	f.mu.Lock()
	hold, entered := f.hold, f.entered
	f.held = w
	f.mu.Unlock()
	if hold != nil {
		entered <- struct{}{}
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, w)
	if f.failing > 0 {
		f.failing--
		return errKernel
	}
	return nil
}

func (f *fakeRouteTable) Status() dataplane.RouteTableStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return dataplane.RouteTableStatus{Enforced: f.failing == 0, Routes: len(f.calls)}
}

func (f *fakeRouteTable) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

// since returns the calls after the first n, and how many there are.
func (f *fakeRouteTable) since(n int) ([]dataplane.RouteTableWant, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls[n:]), len(f.calls)
}

// directOf is the local ranges and prefixes, less the space's overlay
// networks (decided before any rule).
func directOf(t *testing.T, prefixes ...string) *lists.Set {
	t.Helper()
	var b, overlay lists.Builder
	b.AddSet(lists.Local())
	for _, p := range prefixes {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	_ = overlay.AddPrefix(space4)
	_ = overlay.AddPrefix(space6)
	s, _ := b.Build()
	o, _ := overlay.Build()
	return s.Minus(o)
}

// The OS routing table gets the rules' direct set and the links'
// endpoints; a direct set that shrinks is taken out before the router
// changes and only then put back as the new set, and a removal that fails
// falls back to nothing direct.
func TestRouteTableFollowsTheRules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "local -> direct", "cidr:198.51.100.0/24 -> direct", "default -> chain:exit2")
		a.section.Presets = netmap.RulePresets{Chain: "exit2"}
		rt := &fakeRouteTable{}
		a.routes = rt
		s.start(t, net)
		a.start(t, net)

		spaceDirect := directOf(t, "198.51.100.0/24")
		calls, n := rt.since(0)
		if len(calls) != 1 {
			t.Fatalf("%d Enforce calls for the first Apply, want 1", len(calls))
		}
		w := calls[0]
		if w.TUN != "loopbackTun1" || !w.IPv6 || !w.Direct.Equal(spaceDirect) ||
			!slices.Contains(w.Overlay, space4) || !slices.Contains(w.Overlay, space6) || len(w.Overlay) != 2 ||
			!slices.Equal(w.Bypass, []netip.Addr{s.listen.Addr()}) {
			t.Fatalf("enforced %+v", w)
		}
		if st := a.engine.Status().RouteTable; !st.Enforced || st.Routes != 1 {
			t.Errorf("status %+v", st)
		}

		// "Everything": only the local ranges go direct. The country's routes
		// go first, then the router changes, then the (same) final set.
		if err := a.engine.SetRules(rules.Local{SplitTunnel: rules.SplitTunnelOff}); err != nil {
			t.Fatal(err)
		}
		calls, n = rt.since(n)
		if len(calls) != 2 || !calls[0].Direct.Equal(directOf(t)) || !calls[1].Direct.Equal(directOf(t)) {
			t.Fatalf("switching to everything enforced %d wants: %v", len(calls), calls)
		}
		if got := routeOf(t, a, netip.MustParseAddr("198.51.100.7")); got != exitOf(s) {
			t.Errorf("198.51.100.7 after switching: %s", got)
		}

		// Back to the space's rules: growing needs no removal first.
		if err := a.engine.SetRules(rules.Local{Apps: []string{"org.example.a"}}); err != nil {
			t.Fatal(err)
		}
		calls, n = rt.since(n)
		if len(calls) != 1 || !calls[0].Direct.Equal(spaceDirect) || !slices.Equal(calls[0].Apps, []string{"org.example.a"}) {
			t.Fatalf("switching back enforced %v", calls)
		}

		// The removal fails: nothing goes direct, until the final set is in.
		rt.mu.Lock()
		rt.failing = 1
		rt.mu.Unlock()
		if err := a.engine.SetRules(rules.Local{SplitTunnel: rules.SplitTunnelOff}); err != nil {
			t.Fatal(err)
		}
		calls, n = rt.since(n)
		if len(calls) != 3 || calls[1].Direct != nil || !calls[2].Direct.Equal(directOf(t)) {
			t.Fatalf("a failed removal enforced %v", calls)
		}

		// The final set fails: Apply says so, by step.
		rt.mu.Lock()
		rt.failing = 1
		rt.mu.Unlock()
		if err := a.engine.SetRules(rules.Local{}); !errors.Is(err, errKernel) {
			t.Fatalf("SetRules with the route table failing: %v", err)
		}
		a.section.Rules = a.section.Rules[1:] // local no longer direct
		rt.mu.Lock()
		rt.failing = 3
		rt.mu.Unlock()
		if err := a.engine.Apply(context.Background(), a.section); !errors.Is(err, errKernel) {
			t.Fatalf("Apply with the route table failing: %v", err)
		}
		if st := a.engine.Status(); st.LastApplyError != dataplane.StepRouteTable {
			t.Errorf("last apply error %q, want %q", st.LastApplyError, dataplane.StepRouteTable)
		}
		_, _ = rt.since(n)
		if err := a.engine.Close(); err != nil {
			t.Fatal(err)
		}
		if !rt.closed {
			t.Error("Close left the route table")
		}
	})
}

// Status doesn't wait while the OS routing table changes (seconds at a
// country's size).
func TestStatusDoesNotWaitForTheRouteTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "cidr:198.51.100.0/24 -> direct", "default -> chain:exit2")
		a.section.Presets = netmap.RulePresets{Chain: "exit2"}
		rt := &fakeRouteTable{}
		a.routes = rt
		s.start(t, net)
		a.start(t, net)
		hold := make(chan struct{})
		rt.mu.Lock()
		rt.hold, rt.entered = hold, make(chan struct{}, 4)
		rt.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- a.engine.SetRules(rules.Local{SplitTunnel: rules.SplitTunnelOff}) }()
		<-rt.entered
		status := make(chan struct{})
		go func() { _ = a.engine.Status(); close(status) }()
		select {
		case <-status:
		case <-time.After(5 * time.Second):
			t.Fatal("Status waited for the route table")
		}
		select {
		case err := <-done:
			t.Fatalf("SetRules returned while its route table was held: %v", err)
		default:
		}
		close(hold)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// The OS table's direct routes shrink while the router still routes the
// old rules, and grow once it routes the new ones: a destination the
// rules stop sending direct never leaves around the tunnel meanwhile.
func TestDirectRoutesShrinkBeforeTheRouterChangesAndGrowAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "local -> direct", "cidr:198.51.100.0/24 -> direct", "default -> chain:exit2")
		a.section.Presets = netmap.RulePresets{Chain: "exit2"}
		rt := &fakeRouteTable{}
		a.routes = rt
		s.start(t, net)
		a.start(t, net)
		// The links settle first: an event of theirs would wait for the lock a held
		// Enforce keeps, and routeOf for it.
		bubble.Pass(raiseHold + linksSettle)
		dst := netip.MustParseAddr("198.51.100.7")
		// during is one held Enforce: where the router sends dst meanwhile,
		// and whether the Want being enforced sends it direct.
		type during struct {
			route  string
			direct bool
		}
		// set switches the rules to l, holding each Enforce while it checks
		// the router and the Want against steps, one per Enforce.
		set := func(l rules.Local, steps ...during) {
			t.Helper()
			hold, entered := make(chan struct{}), make(chan struct{}, 8)
			rt.mu.Lock()
			rt.hold, rt.entered = hold, entered
			rt.mu.Unlock()
			done := make(chan error, 1)
			go func() { done <- a.engine.SetRules(l) }()
			defer func() {
				close(hold) // whatever else it enforces goes through
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if n := len(entered); n > 0 {
					t.Errorf("%v: %d more Enforce calls than %d", l.SplitTunnel, n, len(steps))
				}
			}()
			for i, want := range steps {
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Errorf("%v: %d Enforce calls, want %d", l.SplitTunnel, i, len(steps))
					return
				}
				rt.mu.Lock()
				direct := rt.held.Direct.Contains(dst)
				rt.mu.Unlock()
				if direct != want.direct {
					t.Errorf("%v, Enforce %d: the OS table sends %v direct: %v, want %v", l.SplitTunnel, i+1, dst, direct, want.direct)
				}
				if got := routeOf(t, a, dst); got != want.route {
					t.Errorf("%v, Enforce %d: the router sends %v %s, want %s", l.SplitTunnel, i+1, dst, got, want.route)
				}
				hold <- struct{}{}
			}
		}
		// Shrinking: the OS table stops sending it direct while the router
		// still does, then the router sends it to the chain's exit as the
		// final set goes in.
		set(rules.Local{SplitTunnel: rules.SplitTunnelOff}, during{sentDirect, false}, during{exitOf(s), false})
		// Growing: the router sends it direct before the OS table does.
		set(rules.Local{}, during{sentDirect, true})
	})
}

// A change that drops some direct prefixes and adds others first narrows
// the OS table to what the old and the new direct set both hold, while
// the router still routes the old rules: an added prefix goes direct only
// once the router does, and a dropped one stops first.
func TestAMixedChangeShrinksToWhatBothHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "cidr:198.51.100.0/24 -> direct", "cidr:2001:db8:d0::/48 -> direct", "default -> chain:exit2")
		a.section.Presets = netmap.RulePresets{Chain: "exit2"}
		rt := &fakeRouteTable{}
		a.routes = rt
		s.start(t, net)
		a.start(t, net)
		calls, n := rt.since(0)
		if len(calls) != 1 {
			t.Fatalf("%d Enforce calls for the first Apply, want 1", len(calls))
		}
		old := calls[0].Direct

		withChain(t, a, s, "cidr:198.51.100.0/24 -> direct", "cidr:2001:db8:d1::/48 -> direct", "default -> chain:exit2")
		if err := a.engine.Apply(context.Background(), a.section); err != nil {
			t.Fatal(err)
		}
		calls, _ = rt.since(n)
		if len(calls) != 2 {
			t.Fatalf("a mixed change enforced %d wants, want 2 (the shrink, then the new set): %v", len(calls), calls)
		}
		shrunk, final := calls[0].Direct, calls[1].Direct
		kept, dropped, added := netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("2001:db8:d0::7"), netip.MustParseAddr("2001:db8:d1::7")
		if !final.Contains(kept) || !final.Contains(added) || final.Contains(dropped) {
			t.Fatalf("the new set %v", final.Prefixes())
		}
		if !shrunk.Contains(kept) || shrunk.Contains(dropped) || shrunk.Contains(added) || !shrunk.Equal(old.Intersect(final)) {
			t.Errorf("the shrink enforced %v, want what the old %v and the new %v both hold", shrunk.Prefixes(), old.Prefixes(), final.Prefixes())
		}
	})
}

// That the member allows the local network reaches the route table also where the
// space's rules send it direct all along. No longer allowed, it isn't from the first call.
func TestRouteTableLearnsThatTheLocalNetworkIsAllowed(t *testing.T) {
	for _, local := range []string{"direct", "chain:exit2"} {
		synctest.Test(t, func(t *testing.T) {
			net := memory.NewNetwork(memory.Datagram)
			a, s, _ := m0()
			withChain(t, a, s, "cidr:192.168.0.0/16 -> "+local, "default -> chain:exit2")
			rt := &fakeRouteTable{}
			a.routes = rt
			s.start(t, net)
			a.start(t, net)
			n := 0
			for _, lan := range [][]netip.Prefix{nil, {netip.MustParsePrefix("192.168.1.0/24")}, nil} {
				if err := a.engine.SetRules(rules.Local{LocalNetwork: lan}); err != nil {
					t.Fatal(err)
				}
				calls, total := rt.since(n)
				n = total
				for i, c := range calls {
					if c.LocalNetwork != (lan != nil) && (lan == nil || i == len(calls)-1) {
						t.Errorf("local network %s, allowed %v: call %d of %d said %v", local, lan, i+1, len(calls), c.LocalNetwork)
					}
				}
			}
		})
	}
}

// The route table gets the other nodes' overlay addresses from the map
// (a device that routes the overlay alone takes those into the TUN): a
// map update that adds a node adds its addresses, one that drops a node
// drops them; the node's own never.
func TestRouteTableGetsTheMapsNodes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		all := slices.Clone(a.section.Peers)
		a.section.Peers = a.section.Peers[:1] // server-1 only
		rt := &fakeRouteTable{}
		a.routes = rt
		s.start(t, net)
		a.start(t, net)
		last := func() []netip.Addr {
			t.Helper()
			rt.mu.Lock()
			defer rt.mu.Unlock()
			return rt.calls[len(rt.calls)-1].Nodes
		}
		if got, want := last(), []netip.Addr{s.v4, s.v6}; !slices.Equal(got, want) {
			t.Fatalf("nodes %v, want server-1's %v", got, want)
		}
		a.section.Peers = all
		a.apply(t)
		if got, want := last(), []netip.Addr{s.v4, b.v4, s.v6, b.v6}; !slices.Equal(got, want) {
			t.Errorf("after device-b joined: nodes %v, want %v", got, want)
		}
		a.section.Peers = all[:1]
		a.apply(t)
		if got, want := last(), []netip.Addr{s.v4, s.v6}; !slices.Equal(got, want) {
			t.Errorf("after device-b left: nodes %v, want %v", got, want)
		}
		// A peer that claims device-a's own address (skipped by the overlay)
		// gets no route for it.
		claimant := all[1]
		claimant.ID, claimant.WireGuardKey = netmap.NodeID{0, 0, 0, 0, 0, 0, 0, 9}, netmap.GenerateWireGuardKey().Public()
		claimant.Addresses = []netip.Addr{a.v4}
		a.section.Peers = append(all[:1:1], claimant)
		a.apply(t)
		if got, want := last(), []netip.Addr{s.v4, s.v6}; !slices.Equal(got, want) {
			t.Errorf("a peer claiming device-a's address: nodes %v, want %v", got, want)
		}
	})
}

// The OS is told which of the sets it is given for one change is the last.
func TestTheLastSetOfAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "cidr:198.51.100.0/24 -> direct", "default -> chain:exit2")
		a.section.Presets = netmap.RulePresets{Chain: "exit2"}
		rt := &fakeRouteTable{}
		a.routes = rt
		s.start(t, net)
		a.start(t, net)
		for what, change := range map[string]func() error{
			"a choice": func() error { return a.engine.SetRules(rules.Local{SplitTunnel: rules.SplitTunnelOff}) },
			"a list":   a.engine.ReloadRules,
		} {
			_, n := rt.since(0)
			if err := change(); err != nil {
				t.Fatal(err)
			}
			calls, _ := rt.since(n)
			for i, c := range calls {
				if last := i == len(calls)-1; c.Interim == last || last && c.ListArrived != (what == "a list") {
					t.Errorf("%s: set %d of %d is %+v", what, i+1, len(calls), c)
				}
			}
			if len(calls) == 0 {
				t.Errorf("%s: no set", what)
			}
		}
	})
}
