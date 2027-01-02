package routetable

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// Layout is a Want laid out for this OS's routing: policy routing on Linux,
// split routes in the main table on macOS and Windows.
type Layout struct {
	Config netcfg.Config
	// Ahead counts what may route traffic around the tunnel and the layout
	// can't override: foreign policy rules ahead of the tunnel's on Linux,
	// foreign host routes over tunneled destinations on macOS and Windows.
	Ahead int
	// OverlayAhead counts foreign host routes inside the overlay's networks
	// (macOS, Windows), which take a peer's traffic out of the tunnel in the
	// clear. Linux looks the overlay up in a table of its own: always zero there.
	OverlayAhead int
}

// LayoutOf is for the OS runtime.GOOS names.
func LayoutOf(goos string, w Want, s netcfg.Survey) Layout {
	lan := w.Mode == ModeLAN
	switch {
	case goos == "windows" && lan:
		cfg, overlayAhead := adapterRoutes(w, s)
		cfg.NoMulticast = !w.Broadcasts
		return Layout{Config: cfg, OverlayAhead: overlayAhead}
	case goos == "darwin" && lan:
		cfg, overlayAhead := nodeRoutes(w, s)
		addScoped(&cfg, slices.Concat(w.Bypass, w.Learned), s.Physical, w, s)
		return Layout{Config: cfg, OverlayAhead: overlayAhead}
	case goos == "darwin" || goos == "windows":
		cfg, ahead, overlayAhead := splitRoutes(w, s, goos == "windows")
		cfg.NoMulticast = goos == "windows" && w.LocalNetwork && !w.Broadcasts
		return Layout{Config: cfg, Ahead: ahead, OverlayAhead: overlayAhead}
	case lan:
		return Layout{Config: nodeRouting(w, s), Ahead: rulesAhead(s, PriorityOverlay)}
	}
	return Layout{Config: PolicyRouting(w, s), Ahead: rulesAhead(s, PriorityTunnel)}
}

func rulesAhead(s netcfg.Survey, ours int) int {
	n := 0
	for _, p := range s.ForeignRules {
		if p < ours {
			n++
		}
	}
	return n
}

// SplitRoutes is w as routes in the main table, for an OS without policy
// routing (macOS), where every route competes by prefix length alone:
//
//	0.0.0.0/1, 128.0.0.0/1          -interface <TUN>   (reject while the TUN is down)
//	::/2, 4000::/2, 8000::/2, c000::/2  -interface <TUN>   (while the TUN is up and carries IPv6)
//	::/1, 8000::/1                  reject             (always: behind the TUN's, and alone without IPv6)
//	<direct prefix>, <endpoint>     via <the family's default gateway>
//	<shadow>                        -interface <TUN> (or reject, like its family)
//
// The split routes beat the OS's default routes, which stay as they are. When
// a crash takes the TUN's routes along, IPv6 stays blocked but for direct
// destinations; IPv4 then follows the physical default route.
//
// Nothing outranks a more specific route, so untrusted on-link subnets and
// foreign routes over tunneled destinations are shadowed by more specific
// routes into the TUN, but for the default gateways, which must stay reachable
// on-link. Where another route holds the identity of one of ours, ours is
// split into its halves instead, so the layout never conflicts with what is
// there.
//
// Windows has the same routes without the rejects, whose work the leak guard
// does for IPv6, and without the upstreams' scoped ones: a socket bound to an
// interface looks up that interface's routes alone. There the lowest metric
// wins among routes to one destination, so ours stands beside a foreign one,
// host routes included, and is split only where the other may win.
func SplitRoutes(w Want, s netcfg.Survey) netcfg.Config {
	cfg, _, _ := splitRoutes(w, s, false)
	return cfg
}

// nodeRoutes is a ModeLAN Want as routes in the main table, for
// macOS: one host route per node address, which outranks every foreign route
// that contains it. The kernel holds one route per destination, so the reject
// can't sit behind the TUN's: the watcher's re-apply changes one into the
// other as the TUN goes down and comes back. A foreign route that holds a node
// address itself is left in place and counted (overlayAhead).
func nodeRoutes(w Want, s netcfg.Survey) (cfg netcfg.Config, overlayAhead int) {
	taken := map[netip.Prefix]bool{}
	for _, p := range s.OnLink {
		taken[p] = true
	}
	for _, r := range s.Routes {
		taken[r.Dst] = true
	}
	for _, p := range s.Held {
		taken[p] = true
	}
	up := TUNUp(w, s)
	for _, a := range bypass(w.Nodes) {
		p := netip.PrefixFrom(a, a.BitLen())
		switch {
		case taken[p]:
			overlayAhead++
		case up && (a.Is4() || w.IPv6):
			cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Interface: w.TUN})
		default:
			cfg.Routes = append(cfg.Routes, reject(p))
		}
	}
	return cfg, overlayAhead
}

// adapterRoutes is a ModeLAN Want for Windows: nodeRoutes without its
// rejects, which Windows has none of. A foreign route to a node's own address
// can stand beside ours, so ours goes in all the same, and one that may win is
// counted.
func adapterRoutes(w Want, s netcfg.Survey) (cfg netcfg.Config, overlayAhead int) {
	up := TUNUp(w, s)
	for _, a := range bypass(w.Nodes) {
		p := netip.PrefixFrom(a, a.BitLen())
		if slices.Contains(s.Held, p) {
			overlayAhead++
		}
		if up && (a.Is4() || w.IPv6) {
			cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Interface: w.TUN})
		}
	}
	return cfg, overlayAhead
}

// The ranges direct routes are never added for: the OS routes them on its own
// interfaces, and through a gateway they mean nothing.
var osScoped = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("ff00::/8"),
}

func within(p netip.Prefix, among []netip.Prefix) bool {
	for _, q := range among {
		if q.Bits() <= p.Bits() && q.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

func halves(p netip.Prefix) [2]netip.Prefix {
	lo := netip.PrefixFrom(p.Addr(), p.Bits()+1)
	b := p.Addr().AsSlice()
	b[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
	hi, _ := netip.AddrFromSlice(b)
	return [2]netip.Prefix{lo, netip.PrefixFrom(hi, p.Bits()+1)}
}

func family(p netip.Prefix) netcfg.Family { return netcfg.FamilyOf(p.Addr()) }

func splitRoutes(w Want, s netcfg.Survey, windows bool) (cfg netcfg.Config, ahead, overlayAhead int) {
	l := newSplitLayout(w, s, windows)
	l.tunnelRoutes()
	if windows {
		// Thousands of direct routes take Windows seconds: they go in last,
		// their traffic in the tunnel meanwhile.
		l.shadowForeign()
		l.directRoutes()
		return l.cfg, l.ahead, l.overlayAhead
	}
	l.directRoutes()
	ups := slices.DeleteFunc(upstreamAddrs(w.Upstreams), func(a netip.Addr) bool { return insideOnLink(netip.PrefixFrom(a, a.BitLen()), s.OnLink) })
	addScoped(&l.cfg, ups, s.Defaults, w, s)
	addScoped(&l.cfg, slices.Concat(l.bypassElsewhere(), w.Learned), s.Physical, w, s)
	l.shadowForeign()
	slices.SortStableFunc(l.cfg.Routes, func(a, b netcfg.Route) int {
		if fa, fb := family(a.Dst), family(b.Dst); fa != fb {
			return int(fa) - int(fb)
		}
		return 0
	})
	return l.cfg, l.ahead, l.overlayAhead
}

type splitLayout struct {
	w          Want
	s          netcfg.Survey
	windows    bool
	up         bool
	overlay    []netip.Prefix
	overlaySet *lists.Set
	// thrown goes around the tunnel: direct and the endpoints. direct never
	// holds the overlay.
	thrownSet *lists.Set
	thrown    []netip.Prefix
	direct    *lists.Set
	// trusted are the on-link subnets that keep their routes; gatewayHosts the
	// default gateways inside one.
	trusted      []netip.Prefix
	gateways     map[netcfg.Family]netcfg.Route
	gatewayHosts []netip.Prefix
	// taken are the identities other routes hold (on Windows, those of routes
	// that may win over ours), ours those of the routes in cfg.
	taken, ours map[netip.Prefix]bool

	cfg                 netcfg.Config
	ahead, overlayAhead int
}

func newSplitLayout(w Want, s netcfg.Survey, windows bool) *splitLayout {
	l := &splitLayout{w: w, s: s, windows: windows, up: TUNUp(w, s), overlay: prefixes(w.Overlay), ours: map[netip.Prefix]bool{}}
	var ob lists.Builder
	for _, p := range l.overlay {
		_ = ob.AddPrefix(p)
	}
	l.overlaySet, _ = ob.Build()
	l.direct = w.Direct.Minus(l.overlaySet)
	var tb lists.Builder
	tb.AddSet(l.direct)
	for _, a := range bypass(w.Bypass) {
		_ = tb.AddPrefix(netip.PrefixFrom(a, a.BitLen()))
	}
	l.thrownSet, _ = tb.Build()
	l.thrown = l.thrownSet.Prefixes()
	for _, p := range s.OnLink {
		if p.Bits() > 0 && p.Bits() < p.Addr().BitLen() && TrustedOnLink(p, l.direct) && !overlaps(p, l.overlay) {
			l.trusted = append(l.trusted, p)
		}
	}
	l.findGateways()
	l.findTaken()
	return l
}

// findGateways keeps a default gateway reachable on-link only inside a trusted
// subnet: one a hostile network puts in the overlay's range or on a public
// "on-link" subnet would get that address in the clear. The links don't need
// it, as they are bound to the physical interface; direct traffic via such a
// gateway enters the TUN instead (dropped, never leaked).
func (l *splitLayout) findGateways() {
	l.gateways = map[netcfg.Family]netcfg.Route{}
	for _, d := range l.s.Defaults {
		l.gateways[family(d.Dst)] = d
		if d.Gateway.IsValid() && within(netip.PrefixFrom(d.Gateway, d.Gateway.BitLen()), l.trusted) {
			l.gatewayHosts = append(l.gatewayHosts, netip.PrefixFrom(d.Gateway, d.Gateway.BitLen()))
		}
	}
}

func (l *splitLayout) findTaken() {
	l.taken = map[netip.Prefix]bool{}
	if l.windows {
		for _, p := range slices.Concat(l.s.Held, l.overlay) { // the overlay's: Windows' own, of the TUN's addresses
			l.taken[p] = true
		}
		return
	}
	for _, p := range l.s.OnLink {
		l.taken[p] = true
	}
	for _, r := range l.s.Routes {
		l.taken[r.Dst] = true
	}
	for _, p := range l.s.Held {
		l.taken[p] = true
	}
	for _, p := range l.overlay {
		for _, h := range netcfg.ConnectedRoutes(p) {
			l.taken[h] = true
		}
	}
}

func (l *splitLayout) add(r netcfg.Route) {
	if l.windows && r.Type != netcfg.RouteUnicast {
		return
	}
	if !l.ours[r.Dst] {
		l.ours[r.Dst] = true
		l.cfg.Routes = append(l.cfg.Routes, r)
	}
}

func (l *splitLayout) free(p netip.Prefix) bool { return !l.taken[p] && !l.ours[p] }

func (l *splitLayout) carried(p netip.Prefix) bool { return l.up && (p.Addr().Is4() || l.w.IPv6) }

func (l *splitLayout) tunnel(p netip.Prefix) netcfg.Route {
	if l.carried(p) {
		return netcfg.Route{Dst: p, Interface: l.w.TUN}
	}
	return reject(p)
}

func reject(p netip.Prefix) netcfg.Route { return netcfg.Route{Dst: p, Type: netcfg.RouteUnreachable} }

func (l *splitLayout) hostAhead(p netip.Prefix) {
	if overlaps(p, l.overlay) {
		l.overlayAhead++
	} else {
		l.ahead++
	}
}

// cover routes p as route says, or, where another route holds p's identity,
// its halves, and so on: ours are always more specific, so they win without
// touching the other's.
func (l *splitLayout) cover(p netip.Prefix, route func(netip.Prefix) netcfg.Route) {
	switch {
	case within(p, l.thrown):
	case l.free(p):
		l.add(route(p))
	case p.Bits() == p.Addr().BitLen():
		l.hostAhead(p)
	default:
		for _, h := range halves(p) {
			l.cover(h, route)
		}
	}
}

func (l *splitLayout) tunnelRoutes() {
	for _, p := range l.w.Tunnelled {
		l.cover(p, l.tunnel)
	}
	all4, all6 := netip.PrefixFrom(netip.IPv4Unspecified(), 0), netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	for _, h := range halves(all4) {
		l.cover(h, l.tunnel)
	}
	h6 := halves(all6)
	if l.carried(all6) {
		for _, h := range h6 {
			for _, q := range halves(h) {
				l.cover(q, l.tunnel)
			}
		}
	}
	for _, h := range h6 {
		switch {
		case within(h, l.thrown):
		case l.free(h):
			l.add(reject(h))
		case !l.carried(all6):
			l.cover(h, reject)
			// Carried: the TUN's routes are more specific than whoever holds
			// h; only the reject behind them, for a crash, is missing.
		}
	}
	// Behind the overlay configurator's halves into the TUN: when a crash
	// takes those along, overlay traffic, the DNS the OS was pointed at
	// included, is dropped instead of following the physical default route.
	for _, p := range l.overlay {
		if l.free(p) {
			l.add(reject(p))
		}
	}
}

// directRoutes splits a default route's worth into its halves: the OS's own
// default route holds that identity.
func (l *splitLayout) directRoutes() {
	for _, p := range l.thrown {
		ps := []netip.Prefix{p}
		if p.Bits() == 0 {
			h := halves(p)
			ps = h[:]
		}
		for _, p := range ps {
			gw, ok := l.gateways[family(p)]
			if !ok || !gw.Gateway.IsValid() && l.windows || l.taken[p] || l.foreign(p) || within(p, osScoped) || insideOnLink(p, l.s.OnLink) {
				continue
			}
			l.add(netcfg.Route{Dst: p, Gateway: gw.Gateway, Interface: gw.Interface})
		}
	}
}

func (l *splitLayout) foreign(p netip.Prefix) bool {
	return slices.ContainsFunc(l.s.Routes, func(r netcfg.Route) bool { return r.Dst == p })
}

// bypassElsewhere are the endpoints whose links leave by another interface than the
// default route's, which directRoutes has them all by.
func (l *splitLayout) bypassElsewhere() []netip.Addr {
	return slices.DeleteFunc(bypass(l.w.Bypass), func(a netip.Addr) bool {
		i := slices.IndexFunc(l.s.Physical, func(r netcfg.Route) bool { return r.Dst.Contains(a) })
		return i < 0 || l.s.Physical[i].Interface == l.gateways[netcfg.FamilyOf(a)].Interface
	})
}

// addScoped adds routes for the sockets bound to a physical interface, the links', the
// p2p links' and the resolver's: only they use a route scoped to it (RTF_IFSCOPE), so
// nothing else goes around the tunnel, or another VPN, to that address. Each is by the
// first of ways that has it. One that is on-link, by a way without a gateway, needs
// none: its subnet's route is on the interface already.
func addScoped(cfg *netcfg.Config, to []netip.Addr, ways []netcfg.Route, w Want, s netcfg.Survey) {
	heldScoped := map[netcfg.Route]bool{}
	for _, r := range slices.Concat(s.HeldScoped, cfg.Routes) {
		heldScoped[netcfg.Route{Dst: r.Dst, Scope: r.Scope}] = true
	}
	overlay := prefixes(w.Overlay)
	for _, a := range bypass(to) {
		p := netip.PrefixFrom(a, a.BitLen())
		i := slices.IndexFunc(ways, func(d netcfg.Route) bool { return d.Dst.Contains(a) })
		if i < 0 {
			continue
		}
		gw := ways[i]
		switch {
		case !gw.Gateway.IsValid() || gw.Interface == "":
		case within(p, osScoped) || overlaps(p, overlay):
		case heldScoped[netcfg.Route{Dst: p, Scope: gw.Interface}]:
		default:
			cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: p, Gateway: gw.Gateway, Interface: gw.Interface, Scope: gw.Interface})
		}
	}
}

func (l *splitLayout) shadowForeign() {
	for _, p := range l.s.OnLink {
		if p.Bits() == p.Addr().BitLen() || p.Bits() == 0 {
			continue // an address's own entry, a broadcast entry
		}
		if TrustedOnLink(p, l.direct) && !overlaps(p, l.overlay) {
			continue
		}
		l.shadow(p)
	}
	for _, r := range l.s.Routes {
		if ours := r.Interface == l.w.TUN || r.Interface == l.w.SitesTUN; ours && r.Interface != "" || r.Dst.Bits() == 0 || r.Type != netcfg.RouteUnicast {
			continue
		}
		l.shadow(r.Dst)
	}
}

// shadow routes into the TUN, more specifically than c, what of c the rules
// don't send direct, but for the default gateways and what the overlay
// configurator's halves outrank already.
func (l *splitLayout) shadow(c netip.Prefix) {
	exempt := slices.Clone(l.gatewayHosts)
	for _, p := range l.overlay {
		if c.Bits() < p.Bits() || c == p && !l.windows {
			exempt = append(exempt, p)
		}
	}
	rest, ok := uncovered(c, l.thrownSet, exempt)
	if !ok {
		return
	}
	if c.Bits() == c.Addr().BitLen() && (!l.windows || !l.free(c)) {
		l.hostAhead(c) // nothing is more specific
		return
	}
	for _, q := range rest {
		l.place(c, q)
	}
}

func (l *splitLayout) place(c, q netip.Prefix) {
	switch {
	case (q != c || l.windows) && l.free(q):
		l.add(l.tunnel(q))
	case q.Bits() == q.Addr().BitLen():
		l.hostAhead(q)
	default:
		for _, h := range halves(q) {
			l.place(c, h)
		}
	}
}

// insideOnLink: the subnet's own route reaches p already.
func insideOnLink(p netip.Prefix, onLink []netip.Prefix) bool {
	for _, l := range onLink {
		if l.Bits() < p.Bits() && l.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// uncovered is what of c the tunnel must take back from a foreign route. False
// when nothing is left.
func uncovered(c netip.Prefix, thrown *lists.Set, exempt []netip.Prefix) ([]netip.Prefix, bool) {
	var b lists.Builder
	if b.AddPrefix(c) != nil {
		// A range lists can't hold (around IPv4-mapped IPv6): take it whole,
		// without exclusions.
		return []netip.Prefix{c}, true
	}
	var gb lists.Builder
	for _, g := range exempt {
		_ = gb.AddPrefix(g)
	}
	cs, _ := b.Build()
	gs, _ := gb.Build()
	rest := cs.Minus(thrown).Minus(gs)
	if rest.IsEmpty() {
		return nil, false
	}
	return rest.Prefixes(), true
}
