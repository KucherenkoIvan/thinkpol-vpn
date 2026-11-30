package routetable_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// spaceNet is a space's overlay inside 100.64.0.0/10, beside another
// VPN's own /16 in the same range.
var spaceNet = []netip.Prefix{pfx("100.64.5.0/24"), pfx("fd12:3456:789a::/48")}

// overlayOnly is an overlay-only Want that still carries what the engine
// hands every Want (direct prefixes, endpoints, upstreams): none of it is
// laid out.
func overlayOnly(t testing.TB, tun string) routetable.Want {
	return routetable.Want{TUN: tun, Overlay: spaceNet, Direct: localPlus(t, "203.0.113.0/24"),
		Bypass:    []netip.Addr{netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("2001:db8::7")},
		Upstreams: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")},
		IPv6:      true, OverlayOnly: true}
}

// otherVPN is a Mac on a home network with another VPN's full tunnel up
// (an exit node): its split defaults, both families, and its own /16
// inside 100.64.0.0/10, all through its utun.
func otherVPN() netcfg.Survey {
	s := home()
	s.Links = append(s.Links, netcfg.Link{Name: "utun3", Up: true})
	for _, p := range []string{"0.0.0.0/1", "128.0.0.0/1", "100.100.0.0/16", "::/1", "8000::/1"} {
		s.Routes = append(s.Routes, netcfg.Route{Dst: pfx(p), Interface: "utun3"})
		s.Held = append(s.Held, pfx(p))
	}
	return s
}

// via is the interface (or "reject") the most specific route to a takes
// among the OS's routes in s, the overlay configurator's halves into tun
// (none for ""), and cfg's.
func via(s netcfg.Survey, cfg netcfg.Config, tun string, a netip.Addr) string {
	type cand struct {
		dst netip.Prefix
		to  string
	}
	var all []cand
	for _, r := range s.Defaults {
		all = append(all, cand{r.Dst, r.Interface})
	}
	for _, r := range s.Routes {
		all = append(all, cand{r.Dst, r.Interface})
	}
	for _, p := range spaceNet {
		if tun == "" {
			break // the TUN is gone, its routes with it
		}
		for _, h := range netcfg.ConnectedRoutes(p) {
			all = append(all, cand{h, tun})
		}
	}
	for _, r := range cfg.Routes {
		to := r.Interface
		if r.Type == netcfg.RouteUnreachable {
			to = "reject"
		}
		all = append(all, cand{r.Dst, to})
	}
	best, bits := "none", -1
	for _, c := range all {
		if c.dst.Contains(a) && c.dst.Bits() > bits {
			best, bits = c.to, c.dst.Bits()
		}
	}
	return best
}

// Overlay-only on macOS: beside another VPN's full tunnel, only the
// overlay goes into the utun; everything else, its links' endpoints and
// global IPv6 included, stays the other VPN's.
func TestOverlayOnlySplitRoutesLeaveAnotherVPNAlone(t *testing.T) {
	s := otherVPN()
	w := overlayOnly(t, "utun7")
	cfg := routetable.SplitRoutes(w, s)
	darwinValid(t, cfg)
	want := []string{"unreachable 100.64.5.0/24", "unreachable fd12:3456:789a::/48"}
	if got := routeStrings(cfg); !slices.Equal(got, want) {
		t.Errorf("routes %q, want only the overlay's rejects %q", got, want)
	}
	for addr, to := range map[string]string{
		"100.64.5.9": "utun7", "fd12:3456:789a::9": "utun7", // the overlay
		"8.8.8.8": "utun3", "200.1.2.3": "utun3", "2001:4860::8888": "utun3", // the other VPN's exit
		"100.100.1.1":  "utun3",                         // its own subnet
		"198.51.100.7": "utun3", "203.0.113.9": "utun3", // an endpoint, a direct prefix: the OS's routing
	} {
		if got := via(s, cfg, "utun7", netip.MustParseAddr(addr)); got != to {
			t.Errorf("%s goes to %s, want %s", addr, got, to)
		}
	}
	// A dead TUN takes its halves along: overlay traffic is dropped, not
	// sent to the other VPN or the physical interface.
	if got := via(s, cfg, "", netip.MustParseAddr("100.64.5.9")); got != "reject" {
		t.Errorf("with the TUN gone overlay traffic goes to %s, want reject", got)
	}
	if runtime.GOOS == "darwin" {
		if n, m := routetable.Ahead(w, s), routetable.OverlayAhead(w, s); n != 0 || m != 0 {
			t.Errorf("%d ahead, %d overlay ahead, want none", n, m)
		}
	}
}

// The overlay itself stays protected in overlay-only mode: a foreign
// route or on-link subnet inside it is shadowed into the TUN (rejected
// while the TUN is down), a foreign host route inside it counts as
// overlay ahead, and nothing outside it is shadowed.
func TestOverlayOnlySplitRoutesStillShadowTheOverlay(t *testing.T) {
	s := otherVPN()
	s.Routes = append(s.Routes,
		netcfg.Route{Dst: pfx("100.64.5.0/26"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0"}, // a DHCP classless route
		netcfg.Route{Dst: pfx("100.64.5.77/32"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0"},
		netcfg.Route{Dst: pfx("192.0.2.0/24"), Gateway: netip.MustParseAddr("192.168.1.1"), Interface: "en0"}, // outside: left alone
	)
	s.OnLink = append(s.OnLink, pfx("100.64.5.128/28"), pfx("203.0.113.0/24"))
	w := overlayOnly(t, "utun7")
	cfg := routetable.SplitRoutes(w, s)
	darwinValid(t, cfg)
	got := routes(cfg)
	for _, r := range []string{"100.64.5.0/27 dev utun7", "100.64.5.32/27 dev utun7", "100.64.5.128/29 dev utun7", "100.64.5.136/29 dev utun7"} {
		if !got[r] {
			t.Errorf("no %q", r)
		}
	}
	for _, a := range []string{"100.64.5.9", "100.64.5.130"} {
		if to := via(s, cfg, "utun7", netip.MustParseAddr(a)); to != "utun7" {
			t.Errorf("%s goes to %s, want utun7", a, to)
		}
	}
	for _, a := range []string{"192.0.2.1", "203.0.113.9"} {
		if to := via(s, cfg, "utun7", netip.MustParseAddr(a)); to == "utun7" {
			t.Errorf("%s, outside the overlay, goes into the TUN", a)
		}
	}
	down := s
	down.Links = slices.Clone(s.Links)
	for i := range down.Links {
		if down.Links[i].Name == "utun7" {
			down.Links[i].Up = false
		}
	}
	got = routes(routetable.SplitRoutes(w, down))
	if !got["unreachable 100.64.5.0/27"] || got["100.64.5.0/27 dev utun7"] {
		t.Errorf("TUN down: %v, want the shadows rejected", got)
	}
	if runtime.GOOS == "darwin" {
		if n, m := routetable.Ahead(w, s), routetable.OverlayAhead(w, s); n != 0 || m != 1 {
			t.Errorf("%d ahead, %d overlay ahead, want 0 and 1", n, m)
		}
	}
}

// Overlay-only on Linux: the overlay's lookup alone. No rule 5300 or
// 5301 and no defaults or throws in the table, so everything else
// follows main, another VPN's routes in it included.
func TestOverlayRoutingIsTheOverlaysLookupAlone(t *testing.T) {
	w := overlayOnly(t, "thinkpol0")
	s := up("192.168.1.0/24", "fe80::/64")
	cfg := routetable.PolicyRouting(w, s)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantRoutes := []string{
		"100.64.5.0/24 dev thinkpol0 table 29808",
		"unreachable 100.64.5.0/24 metric 2048 table 29808",
		"fd12:3456:789a::/48 dev thinkpol0 table 29808",
		"unreachable fd12:3456:789a::/48 metric 2048 table 29808",
	}
	if got := routeStrings(cfg); !slices.Equal(got, wantRoutes) {
		t.Errorf("routes:\n got %q\nwant %q", got, wantRoutes)
	}
	wantRules := []string{
		"IPv4 rule 5298 oif eth0 table 0 suppress_prefixlength 0",
		"IPv4 rule 5298 oif wlan0 table 0 suppress_prefixlength 0",
		"IPv4 rule 5299 to 100.64.5.0/24 table 29808",
		"IPv6 rule 5298 oif eth0 table 0 suppress_prefixlength 0",
		"IPv6 rule 5298 oif wlan0 table 0 suppress_prefixlength 0",
		"IPv6 rule 5299 to fd12:3456:789a::/48 table 29808",
	}
	if got := ruleStrings(cfg); !slices.Equal(got, wantRules) {
		t.Errorf("rules:\n got %q\nwant %q", got, wantRules)
	}
	// Without IPv6 in the TUN, or with the TUN down, the overlay is
	// rejected rather than left to main.
	w.IPv6 = false
	if got := routeStrings(routetable.PolicyRouting(w, s)); slices.Contains(got, "fd12:3456:789a::/48 dev thinkpol0 table 29808") ||
		!slices.Contains(got, "unreachable fd12:3456:789a::/48 metric 2048 table 29808") {
		t.Errorf("IPv6 off: %q", got)
	}
	down := up()
	down.Links[2].Up = false
	want := []string{"unreachable 100.64.5.0/24 metric 2048 table 29808", "unreachable fd12:3456:789a::/48 metric 2048 table 29808"}
	if got := routeStrings(routetable.PolicyRouting(overlayOnly(t, "thinkpol0"), down)); !slices.Equal(got, want) {
		t.Errorf("TUN down: %q, want %q", got, want)
	}
}

// What counts as ahead follows what is laid out: on Linux, overlay-only
// counts the foreign rules ahead of the overlay's lookup (5299), not
// those between it and the catch-all it doesn't lay; on macOS a foreign
// host route outside the overlay is none of its business.
func TestOverlayOnlyCountsOnlyWhatComesBeforeTheOverlay(t *testing.T) {
	all := overlayOnly(t, "")
	all.OverlayOnly = false
	if runtime.GOOS == "darwin" {
		s := otherVPN()
		s.Routes = append(s.Routes, netcfg.Route{Dst: pfx("8.8.4.4/32"), Interface: "utun3"})
		all.TUN = "utun7"
		if n := routetable.Ahead(all, s); n != 1 {
			t.Fatalf("all routes: %d ahead, want the host route", n)
		}
		if n := routetable.Ahead(overlayOnly(t, "utun7"), s); n != 0 {
			t.Errorf("overlay only: %d ahead, want none", n)
		}
		return
	}
	s := up()
	s.ForeignRules = []int{100, 110, 5300, 32766}
	all.TUN = "thinkpol0"
	if n := routetable.Ahead(all, s); n != 3 {
		t.Errorf("all routes: %d rules ahead, want 3", n)
	}
	if n := routetable.Ahead(overlayOnly(t, "thinkpol0"), s); n != 2 {
		t.Errorf("overlay only: %d rules ahead, want those before 5299 (2)", n)
	}
}

// An overlay-only Want lays out nothing of Direct, Bypass or Upstreams,
// so changes to them aren't changes; the mode itself is.
func TestOverlayOnlyWantsEqualWhatever(t *testing.T) {
	a, b := overlayOnly(t, "utun7"), overlayOnly(t, "utun7")
	b.Direct, b.Bypass, b.Upstreams = nil, nil, nil
	if !a.Equal(b) {
		t.Error("overlay-only wants differing only in what they don't lay out compare unequal")
	}
	c := b
	c.OverlayOnly = false
	if b.Equal(c) || c.Equal(b) {
		t.Error("an overlay-only want equals an all-routes one")
	}
	b.Overlay = spaceNet[:1]
	if a.Equal(b) {
		t.Error("overlay-only wants with different overlays compare equal")
	}
}

// Overlay-only routes carry no leak guard: the Enforcer removes the guard
// (a crashed run's included) once the routes are in, and never applies
// one; a removal that fails is reported and retried.
func TestOverlayOnlyRoutesRemoveTheGuard(t *testing.T) {
	t.Parallel()
	f := &fakeConfigurator{events: make(chan struct{}), survey: up()}
	g := newFakeGuard(f)
	g.closeErr = errors.New("pfctl said no")
	e := routetable.OpenWithGuard(f, g, nil)
	defer func() { _ = e.Close() }()
	ctx := context.Background()
	if err := e.Enforce(ctx, overlayOnly(t, "thinkpol0")); err != nil {
		t.Fatal(err)
	}
	closes := func() int {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.closes
	}
	if st := e.Status(); !st.Enforced || st.GuardEnforced || st.GuardError != routetable.ErrorGuard || closes() != 1 {
		t.Errorf("a failed removal: status %+v after %d closes, want guard_failed after one", st, closes())
	}
	g.mu.Lock()
	g.closeErr = nil
	g.mu.Unlock()
	eventually(t, "the removal retried", func() bool { return e.Status().GuardError == "" })
	n := closes()
	// Once removed, re-applies and the guard's own events leave it be.
	f.events <- struct{}{}
	eventually(t, "a re-apply after the event", func() bool { return e.Status().Reapplies >= 2 })
	if st := e.Status(); st.GuardEnforced || st.GuardError != "" || closes() != n || g.count() != 0 {
		t.Errorf("after the removal: status %+v, %d closes (want %d), %d guard applies (want none)", st, closes(), n, g.count())
	}
	// Nor is the removed guard watched again: a watcher started after it
	// (each Enforce restarts it) doesn't subscribe to it.
	subscriptions := func() int {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.subscribed)
	}
	before := subscriptions()
	w := overlayOnly(t, "thinkpol0")
	w.Overlay = spaceNet[:1]
	if err := e.Enforce(ctx, w); err != nil {
		t.Fatal(err)
	}
	reapplies := e.Status().Reapplies
	eventually(t, "the check after the Enforce", func() bool { return e.Status().Reapplies > reapplies })
	if n := subscriptions(); n != before {
		t.Errorf("the removed guard was watched %d more times", n-before)
	}
}

// An OS that can't hold the guard has none to remove: that is no failure.
func TestOverlayOnlyWithAnUnsupportedGuardIsNoFailure(t *testing.T) {
	f := &fakeConfigurator{events: make(chan struct{}), survey: up()}
	g := newFakeGuard(f)
	g.closeErr = fmt.Errorf("%w: no pfctl", routetable.ErrGuardUnsupported)
	e := routetable.OpenWithGuard(f, g, nil)
	defer func() { _ = e.Close() }()
	if err := e.Enforce(context.Background(), overlayOnly(t, "thinkpol0")); err != nil {
		t.Fatal(err)
	}
	if st := e.Status(); st.GuardEnforced || st.GuardError != "" {
		t.Errorf("status %+v, want no guard and no guard error", st)
	}
}
