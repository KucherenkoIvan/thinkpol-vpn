package routetable_test

import (
	"maps"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// home is a Mac on a home network: Wi-Fi with a private subnet and both
// families' default routes.
func home(onLink ...string) netcfg.Survey {
	s := netcfg.Survey{
		Links: []netcfg.Link{{Name: "en0", Up: true}, {Name: "lo0", Up: true}, {Name: "utun7", Up: true}},
		Defaults: []netcfg.Route{
			{Dst: pfx("0.0.0.0/0"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0"},
			{Dst: pfx("::/0"), Gateway: netip.MustParseAddr("fe80::1"), Interface: "en0"},
		},
	}
	for _, p := range append([]string{"192.168.1.0/24", "169.254.0.0/16", "224.0.0.0/4", "255.255.255.255/32", "192.168.1.20/32"}, onLink...) {
		s.OnLink = append(s.OnLink, pfx(p))
	}
	s.Physical = append([]netcfg.Route{{Dst: pfx("192.168.1.0/24"), Interface: "en0"}}, s.Defaults...)
	return s
}

func localPlus(t testing.TB, extra ...string) *lists.Set {
	var b lists.Builder
	b.AddSet(lists.Local())
	for _, p := range extra {
		if err := b.AddPrefix(pfx(p)); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := b.Build()
	return s
}

func routes(cfg netcfg.Config) map[string]bool {
	out := map[string]bool{}
	for _, r := range cfg.Routes {
		out[r.String()] = true
	}
	return out
}

// darwinValid checks what the macOS adapter takes: valid, no metrics,
// tables, throws or default routes, no destination twice.
func darwinValid(t *testing.T, cfg netcfg.Config) {
	t.Helper()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) > 0 {
		t.Errorf("rules %v", cfg.Rules)
	}
	type identity struct {
		dst   netip.Prefix
		scope string
	}
	seen := map[identity]bool{}
	for _, r := range cfg.Routes {
		id := identity{r.Dst, r.Scope}
		if r.Metric != 0 || r.Table != 0 || r.Type == netcfg.RouteThrow || r.Dst.Bits() == 0 || seen[id] {
			t.Errorf("route %v", r)
		}
		seen[id] = true
	}
}

func TestSplitRoutesOnAHomeNetwork(t *testing.T) {
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t, "203.0.113.0/24"),
		Bypass: []netip.Addr{netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("2001:db8::7")}, IPv6: true}
	cfg := routetable.SplitRoutes(w, home())
	darwinValid(t, cfg)
	got := routes(cfg)
	for _, want := range []string{
		"0.0.0.0/1 dev utun7", "128.0.0.0/1 dev utun7",
		"::/2 dev utun7", "4000::/2 dev utun7", "8000::/2 dev utun7", "c000::/2 dev utun7",
		"unreachable ::/1", "unreachable 8000::/1",
		"10.0.0.0/8 via 192.168.1.1 dev en0", "192.168.0.0/16 via 192.168.1.1 dev en0",
		"203.0.113.0/24 via 192.168.1.1 dev en0",
		"198.51.100.7/32 via 192.168.1.1 dev en0", "2001:db8::7/128 via fe80::1 dev en0",
		"fc00::/8 via fe80::1 dev en0",
		// Behind the overlay configurator's halves, for a crash.
		"unreachable 100.64.0.0/10", "unreachable fd12:3456:789a::/48",
	} {
		if !got[want] {
			t.Errorf("no %q", want)
		}
	}
	for r := range got {
		if strings.HasPrefix(r, "unreachable ") {
			continue
		}
		dst := netip.MustParsePrefix(strings.Fields(r)[0])
		// The overlay is never direct, and what the OS routes on its own
		// interfaces (link-local, multicast, the local network) gets no route.
		for _, never := range []string{"100.64.0.0/10", "fd12:3456:789a::/48", "169.254.0.0/16", "224.0.0.0/4", "fe80::/10", "ff00::/8", "192.168.1.0/24"} {
			if n := netip.MustParsePrefix(never); n.Overlaps(dst) && dst.Bits() >= n.Bits() {
				t.Errorf("%s: a route inside %s", r, never)
			}
		}
	}
	if n := routetable.Ahead(w, home()); runtime.GOOS == "darwin" && n != 0 {
		t.Errorf("%d ahead", n)
	}
}

// With the local network allowed the Mac's own subnet alone is direct: it keeps its on-link
// route, and any other subnet, private or public, is taken into the TUN.
func TestSplitRoutesWithAllowLocalNetwork(t *testing.T) {
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: set(t, "192.168.1.0/24"), IPv6: true}
	cfg := routetable.SplitRoutes(w, home("192.168.64.0/24", "203.0.113.0/24"))
	darwinValid(t, cfg)
	into := map[string]bool{}
	for _, r := range cfg.Routes {
		if r.Dst.Overlaps(pfx("192.168.1.0/24")) && r.Dst.Bits() >= 24 {
			t.Errorf("a route over the local network: %v", r)
		}
		if r.Interface == "utun7" {
			into[r.Dst.String()] = true
		} else if r.Gateway.IsValid() {
			t.Errorf("a route around the tunnel: %v", r)
		}
	}
	for _, half := range []string{"192.168.64.0/25", "192.168.64.128/25", "203.0.113.0/25", "203.0.113.128/25"} {
		if !into[half] {
			t.Errorf("%s isn't routed into the TUN: %v", half, cfg.Routes)
		}
	}
}

// What the TUN can't take is rejected, never sent around the tunnel.
func TestSplitRoutesWithoutIPv6OrTheTUN(t *testing.T) {
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t), IPv6: false}
	got := routes(routetable.SplitRoutes(w, home()))
	for _, r := range []string{"0.0.0.0/1 dev utun7", "128.0.0.0/1 dev utun7", "unreachable ::/1", "unreachable 8000::/1"} {
		if !got[r] {
			t.Errorf("IPv6 off: no %q", r)
		}
	}
	if got["::/2 dev utun7"] {
		t.Error("IPv6 off: IPv6 into the TUN")
	}
	down := home()
	down.Links[2].Up = false
	w.IPv6 = true
	got = routes(routetable.SplitRoutes(w, down))
	for _, r := range []string{"unreachable 0.0.0.0/1", "unreachable 128.0.0.0/1", "unreachable ::/1", "unreachable 8000::/1"} {
		if !got[r] {
			t.Errorf("TUN down: no %q", r)
		}
	}
	for r := range got {
		if strings.Contains(r, "utun7") {
			t.Errorf("TUN down: %s", r)
		}
	}
}

// All of IPv4 direct: the halves go via the gateway (the OS's default
// route can't be replaced), but for the overlay, which stays in the TUN.
func TestSplitRoutesWithEverythingDirect(t *testing.T) {
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: set(t, "0.0.0.0/0")}
	cfg := routetable.SplitRoutes(w, home())
	darwinValid(t, cfg)
	got := routes(cfg)
	for _, r := range []string{"128.0.0.0/1 via 192.168.1.1 dev en0", "0.0.0.0/2 via 192.168.1.1 dev en0",
		"100.0.0.0/10 via 192.168.1.1 dev en0", "100.128.0.0/9 via 192.168.1.1 dev en0", "0.0.0.0/1 dev utun7", "unreachable ::/1"} {
		if !got[r] {
			t.Errorf("no %q in %v", r, got)
		}
	}
	if got["128.0.0.0/1 dev utun7"] {
		t.Error("a direct half into the TUN")
	}
	// No default route for a family: its direct prefixes have nowhere to go
	// but the tunnel.
	s := home()
	s.Defaults = s.Defaults[1:]
	if got := routes(routetable.SplitRoutes(w, s)); !got["0.0.0.0/1 dev utun7"] || got["0.0.0.0/1 via 192.168.1.1 dev en0"] {
		t.Errorf("no IPv4 default route: %v", got)
	}
}

// A hostile network's routes (TunnelVision, LocalNet): a public "on-link"
// subnet, DHCP classless routes over foreign and overlay destinations, a
// router advertisement's prefix. Each is outranked by more specific
// routes into the TUN, but for the gateway; a host route can't be, and
// counts as ahead.
func TestSplitRoutesShadowAHostileNetwork(t *testing.T) {
	s := home("198.51.100.0/24", "2001:db8:ab::/64", "100.64.7.0/24")
	s.Defaults[0].Gateway = netip.MustParseAddr("198.51.100.1")
	s.Routes = []netcfg.Route{
		{Dst: pfx("8.8.8.0/24"), Gateway: netip.MustParseAddr("198.51.100.1"), Interface: "en0"},
		{Dst: pfx("100.64.0.0/24"), Gateway: netip.MustParseAddr("198.51.100.1"), Interface: "en0"},
		{Dst: pfx("100.0.0.0/9"), Gateway: netip.MustParseAddr("198.51.100.1"), Interface: "en0"},
		{Dst: pfx("9.9.9.9/32"), Gateway: netip.MustParseAddr("198.51.100.1"), Interface: "en0"},
		{Dst: pfx("10.8.0.0/16"), Interface: "utun100"}, // another VPN's, inside direct
		{Dst: pfx("100.64.0.0/16"), Interface: "utun7"}, // on our TUN: ours already
		{Dst: pfx("2001:db8:ab:1::/64"), Gateway: netip.MustParseAddr("fe80::1"), Interface: "en0"},
	}
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t), IPv6: true}
	cfg := routetable.SplitRoutes(w, s)
	darwinValid(t, cfg)
	got := routes(cfg)
	for _, r := range []string{
		"8.8.8.0/25 dev utun7", "8.8.8.128/25 dev utun7",
		"100.64.0.0/25 dev utun7", "100.64.0.128/25 dev utun7",
		"100.64.7.0/25 dev utun7", "100.64.7.128/25 dev utun7",
		// 100.0.0.0/9 but the overlay, whose own halves outrank it.
		"100.0.0.0/10 dev utun7",
		// The public subnet, its gateway included: a hostile network's
		// gateway gets nothing in the clear.
		"198.51.100.0/25 dev utun7", "198.51.100.128/25 dev utun7",
		"unreachable 100.64.0.0/10",
		"2001:db8:ab::/65 dev utun7", "2001:db8:ab:0:8000::/65 dev utun7",
		"2001:db8:ab:1::/65 dev utun7",
	} {
		if !got[r] {
			t.Errorf("no %q", r)
		}
	}
	for r := range got {
		if strings.HasPrefix(r, "10.8.") || strings.HasPrefix(r, "192.168.1.") || strings.HasPrefix(r, "100.64.0.0/11") || strings.HasPrefix(r, "100.96.0.0/11") {
			t.Errorf("%s: direct destinations, trusted subnets and the overlay configurator's routes stay as they are", r)
		}
	}
	if runtime.GOOS == "darwin" {
		if n := routetable.Ahead(w, s); n != 1 {
			t.Errorf("%d ahead, want 1 (9.9.9.9/32)", n)
		}
	}
	// Without IPv6 in the TUN, the advertised prefix is rejected instead.
	w.IPv6 = false
	if got := routes(routetable.SplitRoutes(w, s)); !got["unreachable 2001:db8:ab::/65"] {
		t.Error("IPv6 off: the advertised prefix isn't rejected")
	}
}

// Another VPN's own split routes (and IPv6 halves), someone's reject
// route on an endpoint: the layout never takes an identity they hold, it
// goes more specific, so applying it can't conflict.
func TestSplitRoutesNeverTakeAnIdentityAnotherRouteHolds(t *testing.T) {
	s := home()
	s.Routes = []netcfg.Route{
		{Dst: pfx("0.0.0.0/1"), Interface: "utun100"},
		{Dst: pfx("128.0.0.0/1"), Interface: "utun100"},
		{Dst: pfx("::/1"), Interface: "utun100"},
	}
	s.Held = []netip.Prefix{pfx("0.0.0.0/1"), pfx("128.0.0.0/1"), pfx("::/1"), pfx("198.51.100.7/32"), pfx("127.0.0.0/8")}
	held := map[netip.Prefix]bool{}
	for _, p := range s.Held {
		held[p] = true
	}
	for _, ipv6 := range []bool{true, false} {
		w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t),
			Bypass: []netip.Addr{netip.MustParseAddr("198.51.100.7")}, IPv6: ipv6}
		cfg := routetable.SplitRoutes(w, s)
		darwinValid(t, cfg)
		for _, r := range cfg.Routes {
			if held[r.Dst] {
				t.Errorf("IPv6 %v: %v takes another route's identity", ipv6, r)
			}
		}
		got := routes(cfg)
		for _, r := range []string{"0.0.0.0/2 dev utun7", "64.0.0.0/2 dev utun7", "128.0.0.0/2 dev utun7", "192.0.0.0/2 dev utun7", "unreachable 8000::/1"} {
			if !got[r] {
				t.Errorf("IPv6 %v: no %q", ipv6, r)
			}
		}
		if ipv6 && !got["::/2 dev utun7"] {
			t.Error("IPv6 into the TUN beneath the other VPN's ::/1")
		}
		if !ipv6 && (!got["unreachable ::/2"] || !got["unreachable 4000::/2"]) {
			t.Errorf("IPv6 off: the other VPN's ::/1 isn't rejected beneath: %v", got)
		}
	}
}

// A hostile network's DHCP puts the Mac and its gateway inside the
// overlay's range (100.64.0.77/24 via 100.64.0.1), and a classless host
// route on a peer's overlay address: the gateway gets no on-link route in
// the clear, and the host route, which nothing outranks, is an overlay
// hijack the status reports.
func TestAGatewayInsideTheOverlayIsNotExempt(t *testing.T) {
	s := home("100.64.0.0/24")
	s.Defaults[0].Gateway = netip.MustParseAddr("100.64.0.1")
	s.Routes = []netcfg.Route{{Dst: pfx("100.64.0.9/32"), Gateway: netip.MustParseAddr("100.64.0.1"), Interface: "en0"}}
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t), IPv6: true}
	cfg := routetable.SplitRoutes(w, s)
	darwinValid(t, cfg)
	got := routes(cfg)
	for _, r := range []string{"100.64.0.0/25 dev utun7", "100.64.0.128/25 dev utun7", "unreachable 100.64.0.0/10"} {
		if !got[r] {
			t.Errorf("no %q", r)
		}
	}
	if runtime.GOOS == "darwin" {
		if n := routetable.OverlayAhead(w, s); n != 1 {
			t.Errorf("%d overlay routes ahead, want 1", n)
		}
		if n := routetable.Ahead(w, s); n != 0 {
			t.Errorf("%d other routes ahead", n)
		}
	}
}

// The resolver's direct upstreams get routes scoped to the physical
// interface, for its sockets bound there (only they use such a route):
// not one on-link, on loopback or in the overlay, IPv6 only with an IPv6
// default route, and not where someone else's scoped route is.
func TestDirectUpstreamsGetScopedRoutes(t *testing.T) {
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t), IPv6: true, Upstreams: []netip.AddrPort{
		netip.MustParseAddrPort("1.1.1.1:53"), netip.MustParseAddrPort("192.168.1.1:53"), netip.MustParseAddrPort("[2001:db8::53]:53"),
		netip.MustParseAddrPort("100.64.0.53:53"), netip.MustParseAddrPort("127.0.0.1:53"), netip.MustParseAddrPort("1.1.1.1:5353"),
	}}
	scoped := func(s netcfg.Survey) []string {
		cfg := routetable.SplitRoutes(w, s)
		darwinValid(t, cfg)
		var out []string
		for _, r := range cfg.Routes {
			if r.Scope != "" {
				out = append(out, r.String())
			}
		}
		return out
	}
	if got := strings.Join(scoped(home()), ", "); got != "1.1.1.1/32 via 192.168.1.1 dev en0 scope en0, 2001:db8::53/128 via fe80::1 dev en0 scope en0" {
		t.Errorf("scoped routes: %s", got)
	}
	noV6 := home()
	noV6.Defaults = noV6.Defaults[:1]
	if got := strings.Join(scoped(noV6), ", "); got != "1.1.1.1/32 via 192.168.1.1 dev en0 scope en0" {
		t.Errorf("without an IPv6 default: %s", got)
	}
	held := home()
	held.HeldScoped = []netcfg.Route{{Dst: pfx("1.1.1.1/32"), Scope: "en0"}}
	if got := strings.Join(scoped(held), ", "); got != "2001:db8::53/128 via fe80::1 dev en0 scope en0" {
		t.Errorf("with another's scoped route: %s", got)
	}
	// The upstreams are part of what a Want puts in place.
	if o := w; !w.Equal(o) {
		t.Error("equal Wants differ")
	}
	o := w
	o.Upstreams = nil
	if w.Equal(o) {
		t.Error("Wants with different upstreams are equal")
	}
}

// A p2p link's address gets a route for the physical interface's sockets alone, with
// each mode, and nothing at all elsewhere.
func TestLearnedAddressesGetScopedRoutes(t *testing.T) {
	for _, scope := range []routetable.Mode{routetable.ModeTunnel, routetable.ModeLAN} {
		w := routetable.Want{Mode: scope, TUN: "utun7", Overlay: overlay, Nodes: []netip.Addr{netip.MustParseAddr("100.64.0.9")}, IPv6: true}
		with := w
		with.Learned = []netip.Addr{netip.MustParseAddr("203.0.113.77"), netip.MustParseAddr("192.168.1.30")}
		if w.Equal(with) {
			t.Error("Wants with different learned addresses are equal")
		}
		for _, goos := range []string{"darwin", "linux", "windows"} {
			var added []string
			before := routetable.LayoutOf(goos, w, home()).Config
			for _, r := range routetable.LayoutOf(goos, with, home()).Config.Routes {
				if !slices.Contains(before.Routes, r) {
					added = append(added, r.String())
				}
			}
			want := ""
			if goos == "darwin" {
				want = "203.0.113.77/32 via 192.168.1.1 dev en0 scope en0"
			}
			if got := strings.Join(added, ", "); got != want {
				t.Errorf("%s, scope %v: added %q, want %q", goos, scope, got, want)
			}
		}
	}
}

// The links' sockets are bound to the interface that reaches the server. In mode
// network each server gets a route for them alone; in mode tunnel the endpoints' own
// routes are enough, but for a server that another interface than the default route's
// reaches, or beside a VPN that has the default route. The resolver's upstream is a
// server here, and so is a p2p link's far end.
func TestEndpointsGetScopedRoutes(t *testing.T) {
	en1, vpn := home(), home()
	en1.Physical = append([]netcfg.Route{{Dst: pfx("198.51.100.0/24"), Gateway: netip.MustParseAddr("10.0.0.1"), Interface: "en1"}}, en1.Physical...)
	vpn.Defaults = []netcfg.Route{{Dst: pfx("0.0.0.0/0"), Interface: "utun3"}}
	both := netip.MustParseAddr("198.51.100.7")
	const (
		web    = "203.0.113.9/32 via 192.168.1.1 dev en0 scope en0"
		web6   = "2001:db8::9/128 via fe80::1 dev en0 scope en0"
		by0    = "198.51.100.7/32 via 192.168.1.1 dev en0 scope en0"
		by1    = "198.51.100.7/32 via 10.0.0.1 dev en1 scope en1"
		tunnel = routetable.ModeTunnel
		lan    = routetable.ModeLAN
	)
	for _, c := range []struct {
		name  string
		s     netcfg.Survey
		scope routetable.Mode
		want  []string
	}{
		{"lan", home(), lan, []string{by0, web, web6}},
		{"network, two interfaces", en1, lan, []string{by1, web, web6}},
		{"tunnel", home(), tunnel, []string{by0}},
		{"tunnel, two interfaces", en1, tunnel, []string{by1, by0}},
		{"tunnel, beside a VPN with the default route", vpn, tunnel, []string{by0, web, web6}},
	} {
		w := routetable.Want{Mode: c.scope, TUN: "utun7", Overlay: overlay, IPv6: true, Learned: []netip.Addr{both},
			Bypass:    []netip.Addr{both, netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("2001:db8::9"), netip.MustParseAddr("192.168.1.30")},
			Upstreams: []netip.AddrPort{netip.AddrPortFrom(both, 53)}}
		cfg := routetable.LayoutOf("darwin", w, c.s).Config
		darwinValid(t, cfg)
		var got []string
		for _, r := range cfg.Routes {
			if r.Scope != "" {
				got = append(got, r.String())
			}
		}
		slices.Sort(got)
		if slices.Sort(c.want); !slices.Equal(got, c.want) {
			t.Errorf("%s: scoped routes %q, want %q", c.name, got, c.want)
		}
	}
}

// A running overlay whose route record is corrupted in place: to the
// route table its routes (the overlay's halves into the TUN) are foreign
// ones it may not take. They are no host routes, so nothing counts as
// ahead (no policy_rules_ahead, no overlay_routes_ahead): only the corrupt
// record shows in health.
func TestAnOverlaysRoutesSeenAsForeignAreNothingAhead(t *testing.T) {
	s := home()
	for _, p := range overlay {
		for _, h := range netcfg.ConnectedRoutes(p) {
			s.Routes = append(s.Routes, netcfg.Route{Dst: h, Interface: "utun7"})
			s.Held = append(s.Held, h)
		}
	}
	// As the agent wants it: the overlay goes through the TUN.
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t).Minus(set(t, "100.64.0.0/10", "fd12:3456:789a::/48")), IPv6: true}
	cfg := routetable.SplitRoutes(w, s)
	darwinValid(t, cfg)
	for _, r := range s.Routes {
		if routes(cfg)[r.String()] {
			t.Errorf("takes the overlay's %v", r)
		}
	}
	// With the record valid, the halves are the overlay's own (no owner's
	// routes are in a survey), already left to it: the layout is the same.
	if valid := routes(routetable.SplitRoutes(w, home())); !maps.Equal(routes(cfg), valid) {
		t.Errorf("the layout changes when the overlay's routes turn foreign:\n%v\nwant %v", routes(cfg), valid)
	}
	if runtime.GOOS == "darwin" {
		if n, m := routetable.Ahead(w, s), routetable.OverlayAhead(w, s); n != 0 || m != 0 {
			t.Errorf("%d routes ahead, %d overlay routes ahead, want none", n, m)
		}
	}
}

// The site addresses that aren't the direct sites' own go into the TUN, whatever wider route
// another program has, and while it is down nowhere.
func TestTunnelledSites(t *testing.T) {
	six := pfx("2001:2::/48")
	for goos, tc := range map[string]struct {
		all, tunnelled netip.Prefix
		want, down     []string
	}{
		"windows": {pfx("198.18.0.0/15"), pfx("198.18.0.0/16"), []string{"198.18.0.0/16 dev utun7", "2001:2::/49 dev utun7", "2001:2:0:8000::/49 dev utun7"}, nil},
		"darwin":  {pfx("240.0.0.0/5"), pfx("240.0.0.0/6"), []string{"240.0.0.0/7 dev utun7", "242.0.0.0/7 dev utun7", "2001:2::/48 dev utun7", "unreachable 240.0.0.0/5"}, []string{"unreachable 240.0.0.0/7", "unreachable 242.0.0.0/7", "unreachable 2001:2::/48"}},
	} {
		s := home()
		s.Routes = append(s.Routes, netcfg.Route{Dst: pfx("198.16.0.0/12"), Interface: "other"}, netcfg.Route{Dst: pfx("240.0.0.0/4"), Interface: "other"})
		s.Held = append(s.Held, pfx("198.16.0.0/12"), pfx("240.0.0.0/4"))
		w := routetable.Want{TUN: "utun7", SitesTUN: "utun9", Tunnelled: []netip.Prefix{tc.tunnelled, six}, Overlay: append(slices.Clone(overlay), tc.all, six),
			Direct: localPlus(t, tc.all.String()), IPv6: true}
		got := routes(routetable.LayoutOf(goos, w, s).Config)
		for _, r := range tc.want {
			if !got[r] {
				t.Errorf("%s: no %q", goos, r)
			}
		}
		for r := range got {
			if p, err := netip.ParsePrefix(strings.Fields(r)[0]); err == nil && p.Bits() > tc.all.Bits() && tc.all.Contains(p.Addr()) && !tc.tunnelled.Contains(p.Addr()) {
				t.Errorf("%s: %q for a direct site", goos, r)
			}
		}
		s.Links = slices.DeleteFunc(slices.Clone(s.Links), func(l netcfg.Link) bool { return l.Name == "utun7" })
		got = routes(routetable.LayoutOf(goos, w, s).Config)
		for _, r := range tc.down {
			if !got[r] {
				t.Errorf("%s: no %q without the TUN", goos, r)
			}
		}
	}
}

// The direct sites' own TUN has addresses of the overlay's networks: its routes are none of
// another program's.
func TestTheDirectSitesTUNIsNothingAhead(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS alone lists the TUN's own address so")
	}
	s := home()
	s.Routes = append(s.Routes, netcfg.Route{Dst: pfx("100.64.0.1/32"), Interface: "utun9"})
	w := routetable.Want{TUN: "utun7", SitesTUN: "utun9", Overlay: overlay, Direct: localPlus(t), IPv6: true}
	if n := routetable.OverlayAhead(w, s); n != 0 {
		t.Errorf("%d overlay routes ahead", n)
	}
	if w.SitesTUN = ""; routetable.OverlayAhead(w, s) != 1 {
		t.Error("another program's isn't counted")
	}
}

// A direct site's route is for bound sockets alone, by the default gateway, and left to whoever
// has one there already.
func TestSiteRoutes(t *testing.T) {
	c := &fakeConfigurator{survey: home()}
	c.survey.HeldScoped = []netcfg.Route{{Dst: pfx("203.0.113.9/32"), Scope: "en0"}}
	to := []netip.Addr{netip.MustParseAddr("203.0.113.9"), netip.MustParseAddr("203.0.113.80")}
	for _, to := range [][]netip.Addr{to, nil} {
		if err := (routetable.SiteRoutes{Configurator: c}).Set(t.Context(), to); err != nil {
			t.Fatal(err)
		}
	}
	want := netcfg.Route{Dst: pfx("203.0.113.80/32"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0", Scope: "en0"}
	if got := c.applies[0].Routes; !slices.Equal(got, []netcfg.Route{want}) || len(c.applies[1].Routes) != 0 {
		t.Errorf("routes %v, then %v", got, c.applies[1].Routes)
	}
}

// windowsLayout checks what the Windows adapter takes: no rejects, no scoped
// routes, no destination twice.
func windowsLayout(t *testing.T, w routetable.Want, s netcfg.Survey) (routetable.Layout, map[string]bool) {
	t.Helper()
	l := routetable.LayoutOf("windows", w, s)
	darwinValid(t, l.Config)
	for _, r := range l.Config.Routes {
		if r.Type != netcfg.RouteUnicast || r.Scope != "" {
			t.Errorf("route %v", r)
		}
	}
	return l, routes(l.Config)
}

// On Windows everything but the direct destinations and the links' endpoints
// goes into the TUN, whatever foreign route is there: ours stands beside one
// with a higher metric, and goes in more specific halves where the other may win.
// Only a host route that may win can't be outranked, and is counted.
func TestWindowsTunnelRoutes(t *testing.T) {
	s := home("198.51.100.0/24")
	gw := netip.MustParseAddr("192.168.1.1")
	s.Routes = []netcfg.Route{
		{Dst: pfx("0.0.0.0/1"), Interface: "other"}, {Dst: pfx("8.8.8.0/24"), Gateway: gw, Interface: "en0"},
		{Dst: pfx("9.9.9.9/32"), Gateway: gw, Interface: "en0"}, {Dst: pfx("9.9.9.10/32"), Interface: "other"},
		{Dst: pfx("100.64.0.9/32"), Interface: "other"}, {Dst: pfx("100.64.0.0/10"), Gateway: gw, Interface: "en0"},
		{Dst: pfx("203.0.113.0/24"), Gateway: gw, Interface: "en0"},
	}
	s.Held = []netip.Prefix{pfx("0.0.0.0/1"), pfx("9.9.9.10/32"), pfx("100.64.0.9/32")}
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t, "203.0.113.0/24", "192.0.2.0/24"),
		Bypass: []netip.Addr{netip.MustParseAddr("198.18.0.7")}, IPv6: true, Upstreams: []netip.AddrPort{netip.MustParseAddrPort("1.1.1.1:53")}}
	l, got := windowsLayout(t, w, s)
	for _, r := range []string{
		"0.0.0.0/2 dev utun7", "64.0.0.0/2 dev utun7", "128.0.0.0/1 dev utun7", "::/2 dev utun7", "c000::/2 dev utun7",
		"8.8.8.0/24 dev utun7", "9.9.9.9/32 dev utun7", "198.51.100.0/24 dev utun7",
		// Beside Windows' own route of the TUN's network, which would conflict.
		"100.64.0.0/11 dev utun7", "100.96.0.0/11 dev utun7",
		"192.0.2.0/24 via 192.168.1.1 dev en0", "198.18.0.7/32 via 192.168.1.1 dev en0",
	} {
		if !got[r] {
			t.Errorf("no %q", r)
		}
	}
	for _, r := range l.Config.Routes {
		switch r.Dst {
		case pfx("0.0.0.0/1"), pfx("100.64.0.0/10"), pfx("203.0.113.0/24"), pfx("192.168.1.0/24"), pfx("1.1.1.1/32"):
			t.Errorf("%v: taken by another's route, or not needed", r)
		}
	}
	if l.Ahead != 1 || l.OverlayAhead != 1 {
		t.Errorf("%d ahead and %d over the overlay, want 1 and 1", l.Ahead, l.OverlayAhead)
	}
	// Thousands of direct routes mustn't delay the tunnel's own.
	direct := false
	for _, r := range l.Config.Routes {
		if r.Gateway.IsValid() {
			direct = true
		} else if direct {
			t.Fatalf("%v comes after a direct route", r)
		}
	}
	w.IPv6 = false
	if _, got := windowsLayout(t, w, s); got["::/2 dev utun7"] {
		t.Error("IPv6 routed into a TUN that carries none")
	}
}

// Multicast goes into the TUN only where the member keeps that network
// out, whatever the space's rules send direct, or where the node carries broadcasts.
func TestMulticastGoesIntoTheTUNWithoutTheLocalNetwork(t *testing.T) {
	w := routetable.Want{TUN: "utun7", Overlay: overlay, Direct: localPlus(t)}
	allowed, lan := w, w
	allowed.LocalNetwork, lan.Mode = true, routetable.ModeLAN
	if w.Equal(allowed) {
		t.Error("allowing the local network is no change")
	}
	allowedHeard, lanHeard := allowed, lan
	allowedHeard.Broadcasts, lanHeard.Broadcasts = true, true
	for _, goos := range []string{"windows", "darwin", "linux"} {
		for _, c := range []struct {
			name string
			w    routetable.Want
			want bool
		}{{"tunnel", w, false}, {"tunnel, local network allowed", allowed, goos == "windows"}, {"lan", lan, goos == "windows"},
			{"tunnel, local network allowed, with broadcasts", allowedHeard, false}, {"lan, with broadcasts", lanHeard, false}} {
			if got := routetable.LayoutOf(goos, c.w, home()).Config.NoMulticast; got != c.want {
				t.Errorf("%s, %s: NoMulticast %v, want %v", goos, c.name, got, c.want)
			}
		}
	}
}
