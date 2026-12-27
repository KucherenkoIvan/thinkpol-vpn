package routetable_test

import (
	"context"
	"net/netip"
	"runtime"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// The space's network is the map's default, 100.64.0.0/10, with its /48;
// its other nodes sit inside another VPN's own /16 (a mesh VPN's).
var (
	spaceNet  = []netip.Prefix{pfx("100.64.0.0/10"), pfx("fd12:3456:789a::/48")}
	nodeAddrs = []netip.Addr{netip.MustParseAddr("100.64.5.9"), netip.MustParseAddr("100.64.5.10"), netip.MustParseAddr("fd12:3456:789a::9")}
)

// overlayScope is a RouteScopeOverlay Want that also carries what an
// all-routes Want would (the space's networks, direct prefixes,
// endpoints, upstreams): none of it may be laid out, but the endpoints'
// scoped routes on macOS.
func overlayScope(t testing.TB, tun string) routetable.Want {
	t.Helper()
	return routetable.Want{RouteScope: routetable.RouteScopeOverlay, TUN: tun, Nodes: slices.Clone(nodeAddrs), IPv6: true,
		Overlay: spaceNet, Direct: localPlus(t, "203.0.113.0/24"),
		Bypass:    []netip.Addr{netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("2001:db8::7")},
		Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}}
}

// otherVPN is a Mac on a home network with another VPN's full tunnel up
// (an exit node) through utun3: its split defaults, both families; its
// own /16 inside 100.64.0.0/10, which holds the space's node addresses
// and their neighbours; another /16 of it; and its utun's host route for
// its own address.
func otherVPN() netcfg.Survey {
	s := home()
	s.Links = append(s.Links, netcfg.Link{Name: "utun3", Up: true})
	for _, p := range []string{"0.0.0.0/1", "128.0.0.0/1", "100.64.0.0/16", "100.100.0.0/16", "100.100.3.4/32", "::/1", "8000::/1"} {
		s.Routes = append(s.Routes, netcfg.Route{Dst: pfx(p), Interface: "utun3"})
		s.Held = append(s.Held, pfx(p))
	}
	return s
}

// tunDown is s with tun down.
func tunDown(s netcfg.Survey, tun string) netcfg.Survey {
	s.Links = slices.Clone(s.Links)
	for i := range s.Links {
		if s.Links[i].Name == tun {
			s.Links[i].Up = false
		}
	}
	return s
}

// via is the interface (or "reject") the most specific route to a takes
// among the OS's routes in s and cfg's (macOS: one table, longest prefix
// wins).
func via(s netcfg.Survey, cfg netcfg.Config, a netip.Addr) string {
	best, bits := "none", -1
	consider := func(dst netip.Prefix, to string) {
		if dst.Contains(a) && dst.Bits() > bits {
			best, bits = to, dst.Bits()
		}
	}
	for _, r := range s.Defaults {
		consider(r.Dst, r.Interface)
	}
	for _, r := range s.Routes {
		consider(r.Dst, r.Interface)
	}
	for _, r := range cfg.Routes {
		to := r.Interface
		if r.Type == netcfg.RouteUnreachable {
			to = "reject"
		}
		consider(r.Dst, to)
	}
	return best
}

// Overlay scope on macOS: beside another VPN's full tunnel, only the
// space's node addresses go into the utun. The other VPN's subnet around
// them, its exit and everything else stay its own.
func TestOverlayScopeOnMacOSRoutesTheNodeAddressesAlone(t *testing.T) {
	s := otherVPN()
	w := overlayScope(t, "utun7")
	cfg, overlayAhead := routetable.NodeRoutes(w, s)
	darwinValid(t, cfg)
	want := []string{"100.64.5.9/32 dev utun7", "100.64.5.10/32 dev utun7", "fd12:3456:789a::9/128 dev utun7"}
	if got := routeStrings(cfg); !slices.Equal(got, want) {
		t.Errorf("routes %q, want the node addresses alone %q", got, want)
	}
	for addr, to := range map[string]string{
		"100.64.5.9": "utun7", "100.64.5.10": "utun7", "fd12:3456:789a::9": "utun7", // the nodes
		"100.64.5.11": "utun3", "100.64.200.1": "utun3", "100.100.1.1": "utun3", // the other VPN's subnets, inside the space's network
		"100.80.0.1": "utun3", "fd12:3456:789a::77": "utun3", // the space's network, no node: the OS's routing
		"8.8.8.8": "utun3", "2001:4860::8888": "utun3", // the other VPN's exit
		"198.51.100.7": "utun3", "203.0.113.9": "utun3", "192.0.2.53": "utun3", // an endpoint, a direct prefix, an upstream
	} {
		if got := via(s, cfg, netip.MustParseAddr(addr)); got != to {
			t.Errorf("%s goes to %s, want %s", addr, got, to)
		}
	}
	// The other VPN's host route for its own address lies inside the
	// space's network, but on no node address: nothing ahead.
	if overlayAhead != 0 {
		t.Errorf("%d overlay ahead, want none", overlayAhead)
	}
	if runtime.GOOS == "darwin" {
		all := append(want, "198.51.100.7/32 via 192.168.1.1 dev en0 scope en0", "2001:db8::7/128 via fe80::1 dev en0 scope en0")
		if got := routeStrings(routetable.Config(w, s)); !slices.Equal(got, all) {
			t.Errorf("LayoutOf: %q", got)
		}
		if n, m := routetable.Ahead(w, s), routetable.OverlayAhead(w, s); n != 0 || m != 0 {
			t.Errorf("LayoutOf: %d ahead, %d overlay ahead, want none", n, m)
		}
	}
}

// A dead utun never sends a node address to a foreign route: each gets
// its reject, also under a foreign route that contains it. One a foreign
// route holds exactly can't be taken: it is left alone and counted.
func TestOverlayScopeOnMacOSRejectsTheNodesWhileTheTUNIsDown(t *testing.T) {
	s := otherVPN()
	s.Routes = append(s.Routes,
		netcfg.Route{Dst: pfx("100.64.5.0/24"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0"},  // a DHCP classless route
		netcfg.Route{Dst: pfx("100.64.5.10/32"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0"}, // on a node address
	)
	s.Held = append(s.Held, pfx("100.64.5.0/24"), pfx("100.64.5.10/32"))
	w := overlayScope(t, "utun7")
	for name, s := range map[string]netcfg.Survey{"up": s, "down": tunDown(s, "utun7")} {
		cfg, overlayAhead := routetable.NodeRoutes(w, s)
		darwinValid(t, cfg)
		if overlayAhead != 1 || slices.ContainsFunc(cfg.Routes, func(r netcfg.Route) bool { return r.Dst == pfx("100.64.5.10/32") }) {
			t.Errorf("%s: %d overlay ahead, routes %q: want the foreign host route left alone and counted", name, overlayAhead, routeStrings(cfg))
		}
		to := "utun7"
		if name == "down" {
			to = "reject"
		}
		for _, a := range []string{"100.64.5.9", "fd12:3456:789a::9"} {
			if got := via(s, cfg, netip.MustParseAddr(a)); got != to {
				t.Errorf("TUN %s: %s goes to %s, want %s", name, a, got, to)
			}
		}
		if got := via(s, cfg, netip.MustParseAddr("100.64.5.11")); got != "en0" {
			t.Errorf("TUN %s: a neighbour goes to %s, want the classless route's en0", name, got)
		}
	}
	// A TUN without IPv6 rejects the IPv6 node addresses alone.
	w.IPv6 = false
	cfg, _ := routetable.NodeRoutes(w, otherVPN())
	if got := via(otherVPN(), cfg, nodeAddrs[2]); got != "reject" {
		t.Errorf("no IPv6 in the TUN: %s goes to %s, want reject", nodeAddrs[2], got)
	}
	if got := via(otherVPN(), cfg, nodeAddrs[0]); got != "utun7" {
		t.Errorf("no IPv6 in the TUN: %s goes to %s, want utun7", nodeAddrs[0], got)
	}
}

// Overlay scope on Windows: a route per node address into the TUN, none that
// rejects, and none while it is down. A foreign route to a node's own address
// stands beside ours, so ours goes in all the same; the survey names it only
// where it may win, and then it is counted.
func TestOverlayScopeOnWindowsRoutesTheNodeAddressesAlone(t *testing.T) {
	s := netcfg.Survey{Links: []netcfg.Link{{Name: "Ethernet", Up: true}, {Name: "thinkpol", Up: true}, {Name: "other", Up: true}}}
	ahead := s
	ahead.Held = []netip.Prefix{pfx("100.64.5.10/32"), pfx("100.64.5.77/32")}
	w := overlayScope(t, "thinkpol")
	noIPv6 := w
	noIPv6.IPv6 = false
	v4 := []string{"100.64.5.9/32 dev thinkpol", "100.64.5.10/32 dev thinkpol"}
	all := append(slices.Clone(v4), "fd12:3456:789a::9/128 dev thinkpol")
	for _, c := range []struct {
		name  string
		w     routetable.Want
		s     netcfg.Survey
		want  []string
		ahead int
	}{
		{"up", w, s, all, 0},
		{"a foreign route on a node's address", w, ahead, all, 1},
		{"no IPv6 in the TUN", noIPv6, s, v4, 0},
		{"down", w, tunDown(s, "thinkpol"), nil, 0},
	} {
		l := routetable.LayoutOf("windows", c.w, c.s)
		if err := l.Config.Validate(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if got := routeStrings(l.Config); !slices.Equal(got, c.want) || len(l.Config.Rules) != 0 {
			t.Errorf("%s: routes %q and %d rules, want %q", c.name, got, len(l.Config.Rules), c.want)
		}
		if l.OverlayAhead != c.ahead || l.Ahead != 0 {
			t.Errorf("%s: %d overlay ahead and %d ahead, want %d and none", c.name, l.OverlayAhead, l.Ahead, c.ahead)
		}
	}
}

// Overlay scope on Linux: one lookup of the tunnel's table, which holds
// the node addresses alone, each with its unreachable route behind, and
// the same two routes per node address in main. No other rule:
// everything else, the other VPN's subnet around the nodes included,
// goes on to main.
func TestOverlayScopeOnLinuxLooksUpTheNodeAddressesAlone(t *testing.T) {
	w := overlayScope(t, "thinkpol0")
	s := up("192.168.1.0/24", "fe80::/64")
	cfg := routetable.NodeRouting(w, s)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantRoutes := []string{
		"100.64.5.9/32 dev thinkpol0 table 29808", "unreachable 100.64.5.9/32 metric 2048 table 29808",
		"100.64.5.9/32 dev thinkpol0", "unreachable 100.64.5.9/32 metric 2048",
		"100.64.5.10/32 dev thinkpol0 table 29808", "unreachable 100.64.5.10/32 metric 2048 table 29808",
		"100.64.5.10/32 dev thinkpol0", "unreachable 100.64.5.10/32 metric 2048",
		"fd12:3456:789a::9/128 dev thinkpol0 table 29808", "unreachable fd12:3456:789a::9/128 metric 2048 table 29808",
		"fd12:3456:789a::9/128 dev thinkpol0", "unreachable fd12:3456:789a::9/128 metric 2048",
	}
	if got := routeStrings(cfg); !slices.Equal(got, wantRoutes) {
		t.Errorf("routes:\n got %q\nwant %q", got, wantRoutes)
	}
	wantRules := []string{"IPv4 rule 5299 all table 29808", "IPv6 rule 5299 all table 29808"}
	if got := ruleStrings(cfg); !slices.Equal(got, wantRules) {
		t.Errorf("rules:\n got %q\nwant %q", got, wantRules)
	}
	if runtime.GOOS == "linux" {
		if got := routeStrings(routetable.Config(w, s)); !slices.Equal(got, wantRoutes) {
			t.Errorf("LayoutOf: %q", got)
		}
	}
	// A dead TUN leaves every node address its unreachable routes. A
	// node address a foreign route in main holds exactly gets none there
	// (the kernel would refuse it), only the tunnel table's; without IPv6
	// in the TUN, the IPv6 ones.
	down := tunDown(s, "thinkpol0")
	down.Held = []netip.Prefix{pfx("100.64.5.10/32")}
	want := []string{
		"unreachable 100.64.5.9/32 metric 2048 table 29808", "unreachable 100.64.5.9/32 metric 2048",
		"unreachable 100.64.5.10/32 metric 2048 table 29808",
		"unreachable fd12:3456:789a::9/128 metric 2048 table 29808", "unreachable fd12:3456:789a::9/128 metric 2048",
	}
	if got := routeStrings(routetable.NodeRouting(w, down)); !slices.Equal(got, want) {
		t.Errorf("TUN down: %q, want %q", got, want)
	}
	w.IPv6 = false
	got := routeStrings(routetable.NodeRouting(w, s))
	for _, r := range []string{"fd12:3456:789a::9/128 dev thinkpol0 table 29808", "fd12:3456:789a::9/128 dev thinkpol0"} {
		if slices.Contains(got, r) {
			t.Errorf("IPv6 off: %q has %s", got, r)
		}
	}
	for _, r := range []string{"unreachable fd12:3456:789a::9/128 metric 2048 table 29808", "unreachable fd12:3456:789a::9/128 metric 2048"} {
		if !slices.Contains(got, r) {
			t.Errorf("IPv6 off: %q lacks %s", got, r)
		}
	}
}

// mainFirst is where a looks up under another VPN's rules ahead of 5299,
// NetBird's: `lookup main suppress_prefixlength 0`, then its own table,
// whose default goes into its TUN (othervpn0). main holds that VPN's /16
// around the node addresses and cfg's routes in main; the most specific
// route there, the lowest metric among equals, answers unless it is a
// default.
func mainFirst(cfg netcfg.Config, a netip.Addr) string {
	best, bits, metric := "", 0, 0
	consider := func(dst netip.Prefix, to string, m int) {
		if !dst.Contains(a) || dst.Bits() == 0 {
			return
		}
		if dst.Bits() > bits || dst.Bits() == bits && m < metric {
			best, bits, metric = to, dst.Bits(), m
		}
	}
	consider(pfx("100.64.0.0/16"), "othervpn0", 0)
	for _, r := range cfg.Routes {
		if r.Table != 0 {
			continue
		}
		to := r.Interface
		if r.Type == netcfg.RouteUnreachable {
			to = "unreachable"
		}
		consider(r.Dst, to, r.Metric)
	}
	if best == "" {
		return "othervpn0" // its table's default
	}
	return best
}

// Beside another VPN whose rules look main up before 5299 and then its
// own table with a default in it (NetBird with an exit node), the node
// addresses still go into the TUN, or are dropped while it is down; its
// subnet around them and everything else stay its own.
func TestOverlayScopeOnLinuxAnswersAheadOfAnotherVPNsRules(t *testing.T) {
	w := overlayScope(t, "thinkpol0")
	s := up("192.168.1.0/24")
	s.ForeignRules = []int{105, 110}
	for name, c := range map[string]struct {
		s    netcfg.Survey
		node string
	}{"up": {s, "thinkpol0"}, "down": {tunDown(s, "thinkpol0"), "unreachable"}} {
		cfg := routetable.NodeRouting(w, c.s)
		for _, a := range nodeAddrs {
			if got := mainFirst(cfg, a); got != c.node {
				t.Errorf("TUN %s: %s goes to %s, want %s", name, a, got, c.node)
			}
		}
		for _, a := range []string{"100.64.0.9", "100.64.200.1", "100.80.0.1", "192.0.2.1", "2001:db8::1"} {
			if got := mainFirst(cfg, netip.MustParseAddr(a)); got != "othervpn0" {
				t.Errorf("TUN %s: %s goes to %s, want othervpn0", name, a, got)
			}
		}
	}
}

// What counts as ahead follows what is laid out: on Linux the foreign
// rules ahead of the node addresses' lookup (5299), not those between it
// and the catch-all it doesn't lay; on macOS nothing but a foreign route
// on a node address.
func TestOverlayScopeCountsOnlyWhatComesBeforeTheNodes(t *testing.T) {
	all := overlayScope(t, "")
	all.RouteScope, all.Nodes = routetable.RouteScopeAll, nil
	if runtime.GOOS == "darwin" {
		s := otherVPN()
		s.Routes = append(s.Routes, netcfg.Route{Dst: pfx("8.8.4.4/32"), Interface: "utun3"})
		all.TUN = "utun7"
		if n := routetable.Ahead(all, s); n == 0 {
			t.Fatalf("all routes: nothing ahead, want the host routes")
		}
		if n := routetable.Ahead(overlayScope(t, "utun7"), s); n != 0 {
			t.Errorf("overlay scope: %d ahead, want none", n)
		}
		return
	}
	s := up()
	s.ForeignRules = []int{100, 5297, 5300, 32766}
	all.TUN = "thinkpol0"
	if n := routetable.Ahead(all, s); n != 3 {
		t.Errorf("all routes: %d rules ahead, want 3", n)
	}
	if n := routetable.Ahead(overlayScope(t, "thinkpol0"), s); n != 2 {
		t.Errorf("overlay scope: %d rules ahead, want those before 5299 (2)", n)
	}
}

// A map update that adds a node adds its route: Wants differing in their
// nodes or scope differ, and the Enforcer applies the new one.
func TestOverlayScopeFollowsTheNodes(t *testing.T) {
	a := overlayScope(t, "thinkpol0")
	b := a
	b.Nodes = append(slices.Clone(a.Nodes), netip.MustParseAddr("100.64.5.11"))
	if a.Equal(b) || b.Equal(a) {
		t.Error("Wants with different nodes compare equal")
	}
	c := a
	c.RouteScope = routetable.RouteScopeAll
	if a.Equal(c) {
		t.Error("an overlay-scope Want equals an all-routes one")
	}
	f := &fakeConfigurator{events: make(chan struct{}), survey: up()}
	e := routetable.Open(f, nil)
	defer func() { _ = e.Close() }()
	ctx := context.Background()
	for _, w := range []routetable.Want{a, b} {
		if err := e.Enforce(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	last := f.applies[len(f.applies)-1]
	f.mu.Unlock()
	if runtime.GOOS == "darwin" {
		if !routes(last)["100.64.5.11/32 dev thinkpol0"] {
			t.Errorf("after the update: %q, want the new node's route", routeStrings(last))
		}
		return
	}
	if !routes(last)["100.64.5.11/32 dev thinkpol0 table 29808"] {
		t.Errorf("after the update: %q, want the new node's route", routeStrings(last))
	}
}
