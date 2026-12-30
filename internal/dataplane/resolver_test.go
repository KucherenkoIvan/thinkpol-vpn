package dataplane_test

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// dnsRecorder keeps the last configuration an engine gave its resolver.
type dnsRecorder struct {
	mu   sync.Mutex
	last dataplane.ResolverConfig
	n    int
	// unanswered is what it says of its last minute.
	unanswered atomic.Bool
}

func (r *dnsRecorder) Unanswered() bool { return r.unanswered.Load() }

func (r *dnsRecorder) Update(c dataplane.ResolverConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last, r.n = c, r.n+1
}

func (r *dnsRecorder) config() dataplane.ResolverConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

func routeKind(c dataplane.ResolverConfig, name string) (dataplane.NameRouteKind, netip.Addr) {
	if c.Route == nil {
		return dataplane.ResolveDirect, netip.Addr{}
	}
	r := c.Route(name)
	return r.Kind, r.Via
}

// A device's resolver serves its own and its peers' names, and resolves
// other names by its rules: direct ones by the domestic upstream, the
// rest through the tunnel at its chain's exit, also while it is an exit itself. One that
// runs closed off serves the space's overlay as an exit; otherwise it has none.
func TestTheResolverFollowsTheMapAndTheRules(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		s.section.Node.Egress, s.closedOff = true, true
		a.section.SpaceName, a.section.Node.Name = "home", "device-a"
		a.section.Node.Egress = true // its own names still go by its rules
		for i, name := range map[netmap.NodeID]string{s.id: "server-1", b.id: "device-b"} {
			j := slices.IndexFunc(a.section.Peers, func(p netmap.Peer) bool { return p.ID == i })
			a.section.Peers[j].Name = name
		}
		withChain(t, a, s, "domain-suffix:example.net -> direct", "local -> direct", "default -> chain:exit2")
		recs := map[*node]*dnsRecorder{}
		for _, nd := range []*node{s, a, b} {
			recs[nd] = &dnsRecorder{}
			nd.dns = recs[nd]
			nd.start(t, net)
		}

		c := recs[a].config()
		if !slices.Equal(c.Listen, []netip.Addr{a.v4, a.v6}) {
			t.Errorf("device listens on %v", c.Listen)
		}
		if !slices.Contains(c.Clients, netip.PrefixFrom(a.v4, 32)) || slices.Contains(c.Clients, space4) {
			t.Errorf("device's clients %v: itself only", c.Clients)
		}
		if !slices.Equal(c.Zones, []string{"home.tpol.internal", "home.thinkpol.internal"}) {
			t.Errorf("zones %q", c.Zones)
		}
		wantNames := map[string][]netip.Addr{"device-a": {a.v4, a.v6}, "server-1": {s.v4, s.v6}, "device-b": {b.v4, b.v6}}
		if !maps.EqualFunc(c.Names, wantNames, slices.Equal) {
			t.Errorf("names %v", c.Names)
		}
		if k, _ := routeKind(c, "www.example.net"); k != dataplane.ResolveDirect {
			t.Errorf("a direct name goes %v", k)
		}
		if k, via := routeKind(c, "example.com"); k != dataplane.ResolveTunnel || via != s.v4 {
			t.Errorf("a tunnel name goes %v via %v", k, via)
		}

		if c.RouteAddr == nil {
			t.Fatal("no routes for reverse names")
		}
		if r := c.RouteAddr(netip.MustParseAddr("192.168.1.1")); r.Kind != dataplane.ResolveDirect {
			t.Errorf("a local address's reverse name goes %v", r.Kind)
		}
		if r := c.RouteAddr(netip.MustParseAddr("192.0.2.1")); r.Kind != dataplane.ResolveTunnel || r.Via != s.v4 {
			t.Errorf("an internet address's reverse name goes %v via %v", r.Kind, r.Via)
		}

		if c := recs[s].config(); !slices.Equal(c.Listen, []netip.Addr{s.v4, s.v6}) || !slices.Contains(c.Clients, space4) || len(c.Zones) != 0 || c.Route != nil {
			t.Errorf("exit's resolver: %+v", c)
		}
		if c := recs[b].config(); len(c.Zones) != 0 || len(c.Names) != 0 {
			t.Errorf("a device without a space name has names: %+v", c)
		} else if k, _ := routeKind(c, "example.com"); k != dataplane.ResolveDirect {
			t.Errorf("without rules a name goes %v, as every address goes direct", k)
		}

		// A device's own rules decide names at once.
		if err := a.engine.SetRules(rules.Local{Rules: []netmap.Rule{mustRule(t, "domain:example.com -> direct")}}); err != nil {
			t.Fatal(err)
		}
		if k, _ := routeKind(recs[a].config(), "example.com"); k != dataplane.ResolveDirect {
			t.Errorf("after SetRules: %v", k)
		}
		if k, _ := routeKind(recs[a].config(), "example.org"); k != dataplane.ResolveTunnel {
			t.Errorf("after SetRules, another name: %v", k)
		}

		// A peer the map takes away leaves DNS with it; a chain whose exit
		// can't carry traffic blocks rather than going direct.
		a.section.Peers = slices.DeleteFunc(a.section.Peers, func(p netmap.Peer) bool { return p.ID == b.id })
		a.section.Chains = []netmap.Chain{{Name: "exit2", ExitNode: netmap.NodeID{9}}}
		a.apply(t)
		c = recs[a].config()
		if _, ok := c.Names["device-b"]; ok {
			t.Errorf("a removed peer's name stays: %v", c.Names)
		}
		if k, _ := routeKind(c, "example.org"); k != dataplane.ResolveBlock {
			t.Errorf("a chain without its exit: %v", k)
		}

		if a.engine.Status().NamesUnanswered {
			t.Error("names unanswered, though the resolver doesn't say so")
		}
		recs[a].unanswered.Store(true)
		if !a.engine.Status().NamesUnanswered {
			t.Error("the status keeps the resolver's unanswered names to itself")
		}

		// A closed off node with egress off serves no one.
		s.section.Node.Egress = false
		s.apply(t)
		if c := recs[s].config(); len(c.Listen) != 0 {
			t.Errorf("an exit whose egress went off listens on %v", c.Listen)
		}
	})
}

// changeRecorder keeps, for each time it is told that sites go another way, what the route
// table and the resolver had by then.
type changeRecorder struct {
	dnsRecorder
	routes *fakeRouteTable
	told   []string
}

func (r *changeRecorder) Update(c dataplane.ResolverConfig) {
	r.dnsRecorder.Update(c)
	if !c.SitesChanged {
		return
	}
	const site = "www.example.org"
	calls, _ := r.routes.since(0)
	way := calls[len(calls)-1].Sites(site, netip.MustParseAddr("192.0.2.1"))
	r.told = append(r.told, fmt.Sprint(way, " ", c.Route(site).Kind == dataplane.ResolveDirect))
}

// Whoever keeps an app from going by an old answer hears of every change of a rule by name,
// once, when all else has it, and of nothing else.
func TestAChangedRuleByNameIsToldOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		s.section.Node.Egress = true
		space := func(texts ...string) {
			withChain(t, a, s, append(texts, "geoip:dm -> direct", "default -> chain:exit2")...)
		}
		space()
		rt := &fakeRouteTable{}
		rec := &changeRecorder{routes: rt}
		a.routes, a.dns, a.sites = rt, rec, true
		a.section.Presets = netmap.RulePresets{Chain: "exit2"}
		s.start(t, net)
		a.start(t, net)
		began := &dnsRecorder{}
		b.section.Rules, b.dns = []netmap.Rule{mustRule(t, "domain:www.example.org -> direct")}, began
		if b.start(t, net); began.n == 0 || began.config().SitesChanged {
			t.Error("a start with a rule by name counts as a change")
		}
		set := func(split rules.SplitTunnel, texts ...string) func() {
			l := rules.Local{SplitTunnel: split}
			for _, text := range texts {
				l.Rules = append(l.Rules, mustRule(t, text))
			}
			return func() {
				if err := a.engine.SetRules(l); err != nil {
					t.Fatal(err)
				}
			}
		}
		bySpace := func(texts ...string) func() { return func() { space(texts...); a.apply(t) } }
		const suffix, name = "domain-suffix:example.org", "domain:www.example.org"
		direct, tunnel, block := fmt.Sprint(netmap.Direct, " true"), fmt.Sprint(netmap.ToChain("exit2"), " false"), fmt.Sprint(netmap.Block, " false")
		for _, step := range []struct {
			what string
			do   func()
			told string // empty: not told
		}{
			{"the start without a rule by name", func() {}, ""},
			{"an own rule", set(rules.SplitTunnelSpace, name+" -> direct"), direct},
			{"the same again", set(rules.SplitTunnelSpace, name+" -> direct"), ""},
			{"its action", set(rules.SplitTunnelSpace, name+" -> block"), block},
			{"an own rule by address beside it", set(rules.SplitTunnelSpace, "cidr:192.0.2.0/24 -> direct", name+" -> block"), ""},
			{"a rule that never decides", set(rules.SplitTunnelSpace, name+" -> block", name+" -> direct"), ""},
			{"no own rule", set(rules.SplitTunnelSpace), tunnel},
			{"the same map", func() { a.apply(t) }, ""},
			{"a map with another rule by address", bySpace("cidr:198.51.100.0/24 -> direct"), ""},
			{"a map with a rule by name", bySpace(suffix + " -> direct"), direct},
			{"a list that arrived", func() { _ = a.engine.ReloadRules() }, ""},
			{"a preset without the space's rules", set(rules.SplitTunnelOff), tunnel},
			{"the space's rules again", set(rules.SplitTunnelSpace), direct},
			{"a map without it", bySpace(), tunnel},
		} {
			rec.told = nil
			step.do()
			synctest.Wait()
			var want []string
			if step.told != "" {
				want = []string{step.told}
			}
			if !slices.Equal(rec.told, want) {
				t.Errorf("%s: told %q, want %q", step.what, rec.told, want)
			}
		}
	})
}
