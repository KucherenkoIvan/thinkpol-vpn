package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	preferencesv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/preferences/v1"
)

// addrsConfigurator is an overlay configurator that keeps the TUN's
// addresses of each Apply.
type addrsConfigurator struct {
	mu      sync.Mutex
	applied [][]netip.Prefix
}

func (c *addrsConfigurator) Apply(_ context.Context, cfg netcfg.Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ifc := range cfg.Interfaces {
		c.applied = append(c.applied, slices.Clone(ifc.Addrs))
	}
	return nil
}

func (c *addrsConfigurator) DefaultRoute(context.Context, netcfg.Family) (netcfg.Route, error) {
	return netcfg.Route{}, errors.New("no default route here")
}

func (c *addrsConfigurator) Watch(ctx context.Context) (<-chan struct{}, error) {
	return make(chan struct{}), nil
}

func (c *addrsConfigurator) Survey(context.Context) (netcfg.Survey, error) {
	return netcfg.Survey{}, nil
}

func (c *addrsConfigurator) Close() error { return nil }

func (c *addrsConfigurator) last() []netip.Prefix {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.applied) == 0 {
		return nil
	}
	return c.applied[len(c.applied)-1]
}

// closedGuard is a leak guard that counts its removals (Close).
type closedGuard struct {
	routetable.Guard
	mu     sync.Mutex
	closes int
}

func (g *closedGuard) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closes++
	return nil
}

func (g *closedGuard) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closes
}

// overlayScope is device b's view of its route table, TUN configurator
// and leak guard, in mode network.
type overlayScope struct {
	table *wantsTable
	ifc   *addrsConfigurator
	// stale is the host's guard (a crashed run's); given is the guard
	// the route table was opened with.
	stale  *closedGuard
	mu     sync.Mutex
	given  []routetable.Guard
	opened int
}

func (o *overlayScope) opt() deviceOpt {
	return deviceOpt{prepare: func(c *Config, p *Platform) {
		c.Defaults.RouteScope = routetable.RouteScopeOverlay
		p.NewConfigurator = func(netcfg.Owner) (netcfg.Configurator, error) { return o.ifc, nil }
		p.NewGuard = func() routetable.Guard { return o.stale }
		p.NewRouteTable = func(_ *slog.Logger, g routetable.Guard) (RouteEnforcer, error) {
			o.mu.Lock()
			defer o.mu.Unlock()
			o.given, o.opened = append(o.given, g), o.opened+1
			return o.table, nil
		}
	}}
}

func newOverlayScope() *overlayScope {
	return &overlayScope{table: &wantsTable{}, ifc: &addrsConfigurator{}, stale: &closedGuard{}}
}

// A device that routes the overlay alone: the route table gets the
// other nodes' addresses and nothing else, the TUN's own addresses are
// host routes, the overlay works, there is no leak guard (a crashed
// run's is removed) and no kill switch (a crashed run's is removed, the
// crash posture holds nothing, a stored "on" reads refused), the rule
// preset raises no problem, and the status and the log say what the mode
// leaves out.
func TestAnOverlayScopeDeviceRoutesTheOtherNodesAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &memKillSwitches{}
		host.put(&firewall.KillSwitchRules{TUN: "thinkpol0", Mark: routetable.Mark, Allow: mustSet(t, "192.0.2.0/24")})
		scope := newOverlayScope()
		storedOn := deviceOpt{prepare: func(c *Config, _ *Platform) {
			writePreferences(t, *c, &preferencesv1.Preferences{KillSwitch: proto.Bool(true)})
		}}
		b := startDevice(t, s, reg, true, storedOn, withKillSwitch(host, nil), withSplitTunnel(rules.SplitTunnelOff), scope.opt())
		b.tunnel(t, TunnelRunning)
		a4, a6 := overlay(1)
		b4, b6 := overlay(2)
		b.ping(t, b4, a4)

		scope.table.mu.Lock()
		wants := slices.Clone(scope.table.wants)
		scope.table.mu.Unlock()
		if len(wants) == 0 {
			t.Fatal("the route table was never given a Want")
		}
		for _, w := range wants {
			if w.RouteScope != routetable.RouteScopeOverlay || len(w.Overlay) > 0 || w.Direct != nil || len(w.Bypass) > 0 || len(w.Upstreams) > 0 {
				t.Errorf("a Want with more than the node addresses: %+v", w)
			}
		}
		if got := wants[len(wants)-1].Nodes; !slices.Equal(got, []netip.Addr{a4, a6}) {
			t.Errorf("nodes %v, want the server's %v", got, []netip.Addr{a4, a6})
		}
		if got, want := scope.ifc.last(), []netip.Prefix{netip.PrefixFrom(b4, 32), netip.PrefixFrom(b6, 128)}; !slices.Equal(got, want) {
			t.Errorf("the TUN's addresses %v, want host routes %v", got, want)
		}
		scope.mu.Lock()
		given := slices.Clone(scope.given)
		scope.mu.Unlock()
		if len(given) == 0 || slices.ContainsFunc(given, func(g routetable.Guard) bool { return g != nil }) {
			t.Errorf("the route table was opened with guards %v, want none", given)
		}
		if n := scope.stale.count(); n != len(given) {
			t.Errorf("a crashed run's guard removed %d times for %d starts", n, len(given))
		}

		inPlace(t, host, "none")
		st := b.node.Status()
		if k := st.KillSwitch; !k.On || k.Active || k.Enforced || k.Error != KillSwitchOverlayRoutes {
			t.Errorf("kill switch %+v, want on, not active, not enforced (overlay_routes)", k)
		}
		if st.RouteScope != routetable.RouteScopeOverlay {
			t.Errorf("route scope %q", st.RouteScope)
		}
		h := st.Health()
		if !slices.Contains(h.Problems, ProblemKillSwitch) {
			t.Errorf("health %+v: a stored kill switch not applied isn't reported", h)
		}
		for _, p := range []Problem{ProblemSplitTunnelUnavailable, ProblemSplitTunnelNotEnforced, ProblemSplitTunnelIncomplete} {
			if slices.Contains(h.Problems, p) {
				t.Errorf("health %+v: the preset's %s, which routes nothing here", h, p)
			}
		}
		if n := strings.Count(b.log.String(), "routes: overlay only"); n != 1 {
			t.Errorf("the start says overlay only %d times, want once:\n%s", n, b.log)
		}

		// Turning it on is refused, and nothing is stored; off is taken, and
		// clears the report.
		ctx := context.Background()
		before := storedPreferences(t, b.node.cfg)
		if err := b.node.SetKillSwitch(ctx, true); !errors.Is(err, ErrKillSwitchOverlayRoutes) {
			t.Errorf("SetKillSwitch(on): %v, want ErrKillSwitchOverlayRoutes", err)
		}
		if after := storedPreferences(t, b.node.cfg); !proto.Equal(after, before) {
			t.Errorf("a refused toggle is stored: %v, was %v", after, before)
		}
		if err := b.node.SetKillSwitch(ctx, false); err != nil {
			t.Fatalf("SetKillSwitch(off): %v", err)
		}
		if k := b.node.Status().KillSwitch; k.On || k.Error != "" || !k.Enforced {
			t.Errorf("after off: %+v", k)
		}
		if host.rules() != nil || host.count() != 0 {
			t.Errorf("the kill switch was applied %d times, holds %+v", host.count(), host.rules())
		}
		// A disconnect leaves no kill switch either.
		if err := b.node.Disconnect(ctx); err != nil {
			t.Fatal(err)
		}
		if host.rules() != nil {
			t.Errorf("after a disconnect: %+v", host.rules())
		}
	})
}

// Before the node acts, a stored "on" already reads refused by the route
// scope, not pending.
func TestAnOverlayScopeDevicesStoredKillSwitchReadsRefusedFromTheStart(t *testing.T) {
	s := newTestSpace(t)
	cfg := testConfig(s.nodeDir(t, s.b, 1))
	cfg.Defaults.RouteScope = routetable.RouteScopeOverlay
	writePreferences(t, cfg, &preferencesv1.Preferences{KillSwitch: proto.Bool(true)})
	n, err := Prepare(cfg, Logs{}, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if k := n.Status().KillSwitch; !k.On || k.Enforced || k.Error != KillSwitchOverlayRoutes {
		t.Errorf("kill switch %+v, want on, not enforced, overlay_routes", k)
	}
	writePreferences(t, cfg, &preferencesv1.Preferences{KillSwitch: proto.Bool(false)})
	if n, err = Prepare(cfg, Logs{}, testPlatform()); err != nil {
		t.Fatal(err)
	}
	if k := n.Status().KillSwitch; k.Error != KillSwitchNotApplied {
		t.Errorf("kill switch off: %+v, want not_applied", k)
	}
}

// The direct upstreams' sockets are marked (Linux) or bound (macOS) past
// the route table, but not with the node addresses alone, which leave
// them to the OS's routing.
func TestUpstreamSocketsFollowTheRouteScope(t *testing.T) {
	if (&DataPlane{RouteTable: true, RouteScope: routetable.RouteScopeAll}).upstreamControl() == nil && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		t.Error("route table, all routes: the upstreams' sockets get no Control")
	}
	for name, dp := range map[string]*DataPlane{
		"overlay scope":  {RouteTable: true, RouteScope: routetable.RouteScopeOverlay},
		"no route table": {RouteScope: routetable.RouteScopeAll},
	} {
		if dp.upstreamControl() != nil {
			t.Errorf("%s: the upstreams' sockets get a Control", name)
		}
	}
}

// resolveVia is where d sends name's query: dns.Config's nil Route is
// every name direct.
func resolveVia(d dns.Config, name string) dns.RouteKind {
	if d.Route == nil {
		return dns.RouteDirect
	}
	return d.Route(name).Kind
}

// With the node addresses alone every name outside the space resolves
// direct, whatever the rules say (a chain's, a blocked one): they route
// nothing there. With all routes the rules decide.
func TestAnOverlayScopeResolvesEveryOtherNameDirect(t *testing.T) {
	via := []netip.Addr{netip.MustParseAddr("100.64.0.1")}
	routes := map[string]dataplane.NameRoute{
		"chain.example": {Kind: dataplane.ResolveTunnel, Via: via},
		"block.example": {Kind: dataplane.ResolveBlock},
	}
	c := dataplane.ResolverConfig{Zones: []string{"space.internal"},
		Route:     func(name string) dataplane.NameRoute { return routes[name] },
		RouteAddr: func(netip.Addr) dataplane.NameRoute { return dataplane.NameRoute{Kind: dataplane.ResolveBlock} },
	}
	all := dnsResolver{scope: routetable.RouteScopeAll}.config(c)
	if resolveVia(all, "chain.example") != dns.RouteTunnel || resolveVia(all, "block.example") != dns.RouteBlock {
		t.Fatal("all routes: the rules' routes don't reach the resolver")
	}
	d := dnsResolver{scope: routetable.RouteScopeOverlay}.config(c)
	for _, name := range []string{"chain.example", "block.example", "other.example"} {
		if got := resolveVia(d, name); got != dns.RouteDirect {
			t.Errorf("overlay scope: %s resolves %v, want direct", name, got)
		}
	}
	if d.RouteAddr != nil && d.RouteAddr(netip.MustParseAddr("192.0.2.1")).Kind != dns.RouteDirect {
		t.Error("overlay scope: an address's reverse name isn't direct")
	}
	if !slices.Equal(d.Zones, []string{"space.internal"}) {
		t.Errorf("overlay scope: zones %q, want the space's names still answered", d.Zones)
	}
}

// With the node addresses alone neither the exits nor the split tunnel
// route anything: none of their problems is the device's. With all
// routes they are.
func TestAnOverlayScopeRaisesNoProblemOfTheRules(t *testing.T) {
	st := Status{Mode: ModeDevice, Tunnel: TunnelRunning, DataPlane: &dataplane.Status{},
		SplitTunnel: "off", SplitTunnelUnavailable: true, RulesIncomplete: true, DefaultExitUnanswered: true}
	rulesProblems := []Problem{ProblemExitNoHandshake, ProblemSplitTunnelUnavailable, ProblemSplitTunnelNotEnforced, ProblemSplitTunnelIncomplete}
	st.RouteScope = routetable.RouteScopeAll
	h := st.Health()
	for _, p := range rulesProblems {
		if !slices.Contains(h.Problems, p) {
			t.Errorf("all routes: %+v, want %s", h, p)
		}
	}
	st.RouteScope = routetable.RouteScopeOverlay
	h = st.Health()
	for _, p := range rulesProblems {
		if slices.Contains(h.Problems, p) {
			t.Errorf("overlay scope: %+v raises %s", h, p)
		}
	}
	if h.Level == HealthDown {
		t.Errorf("overlay scope: %+v, down for an exit it doesn't use", h)
	}
}

// In mode network with dns on, the OS gets the node's resolver for
// the space's names alone (Supplemental): another VPN's resolvers keep
// every other name, so what the OS configuration reports of them (and a
// failure to publish the node's) is no unprotected DNS: no status flag,
// no event, no refused Connect. Stale upstreams are still told.
func TestAnOverlayScopeDevicePublishesTheSpacesResolverAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		s.deviceSpaceName = "home"
		_, reg := memoryRegistry(t)
		startNode(t, reg, s.a, s.verified(t, 1))
		sys := &fakeSystem{failSets: 1}
		withDNS := deviceOpt{
			prepare: func(c *Config, p *Platform) {
				c.DNS = true
				p.SetSystemDNS = sys.Set
				p.SystemUpstreams = func([]netip.Addr) ([]netip.Addr, error) { return nil, nil }
			},
			tuning: func(t *tuning) { t.dnsPort = 5353 },
		}
		b := startDevice(t, s, reg, false, newOverlayScope().opt(), withDNS)
		if err := b.node.Connect(context.Background()); err != nil {
			t.Fatalf("Connect with the resolver not published yet: %v", err)
		}
		if st := b.tunnel(t, TunnelRunning); st.DNSUnprotected || !slices.Contains(st.Health().Problems, ProblemSpaceNames) {
			t.Errorf("not published yet: status %+v, health %+v", st, st.Health())
		}
		soon(t, func() bool { n, _ := sys.counts(); return n == 1 })
		sys.mu.Lock()
		got := sys.set[0]
		sys.mu.Unlock()
		if !got.Supplemental || !slices.Equal(got.Search, []string{"home.tpol.internal", "home.thinkpol.internal"}) {
			t.Errorf("the system was given %+v, want a supplemental resolver for the space's domains", got)
		}

		sys.mu.Lock()
		sys.problem = errors.Join(fmt.Errorf("%w: another resolver takes every name", dns.ErrUnprotected),
			fmt.Errorf("%w: reading the primary service's DNS servers failed", dns.ErrUpstreamsStale))
		sys.mu.Unlock()
		st := b.node.Status()
		if st.SpaceNamesUnresolved {
			t.Errorf("published, yet %+v", st.Health())
		}
		if st.DNSUnprotected || st.DNSCauses != nil || slices.Contains(st.Health().Problems, ProblemDNSUnprotected) {
			t.Errorf("another VPN's resolver: status unprotected %v, causes %q, health %+v", st.DNSUnprotected, st.DNSCauses, st.Health())
		}
		if !st.DNSUpstreamsStale {
			t.Errorf("stale upstreams not told: %+v", st)
		}
		if err := b.node.Connect(context.Background()); err != nil {
			t.Errorf("Connect beside another VPN's resolver: %v", err)
		}
		b.maps <- s.build(t, 2)
		b.applied(t, 2)
		b.events.are(t, Event{EventTunnelRunning, 1})
	})
}
