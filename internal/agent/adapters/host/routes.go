package host

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

// overlayInterface, with domain.ModeLAN, makes the TUN's addresses host
// routes (/32, /128): otherwise a network of theirs is routed into it (on macOS
// the utun's halves, on Linux the kernel's prefix route).
type overlayInterface struct {
	c netcfg.Configurator
	n *Network
}

func (o overlayInterface) Apply(ctx context.Context, c dataplane.InterfaceConfig) error {
	addrs := c.Addrs
	if o.n.mode == domain.ModeLAN {
		addrs = make([]netip.Prefix, len(c.Addrs))
		for i, p := range c.Addrs {
			addrs[i] = netip.PrefixFrom(p.Addr(), p.Addr().BitLen())
		}
	}
	cfg := netcfg.Config{Interfaces: []netcfg.Interface{{Name: c.Name, Addrs: addrs, MTU: c.MTU, Up: c.Up}}}
	if own := o.n.sites.Own(); own != nil {
		of := dns.DirectSites()
		cfg.Interfaces = append(cfg.Interfaces, netcfg.Interface{Name: own.Name, Addrs: []netip.Prefix{netip.PrefixFrom(of.Addr().Next(), of.Bits())}, MTU: sites.OwnMTU, Up: c.Up})
		cfg.Routes = tunnelledSites(runtime.GOOS, c)
	}
	return o.c.Apply(ctx, cfg)
}

// tunnelledSites has the TUN get the site addresses that aren't of the direct sites' own, ahead
// of the route table's refusal of them all. Windows' has them by the routes for every address.
func tunnelledSites(goos string, c dataplane.InterfaceConfig) (out []netcfg.Route) {
	for _, p := range dns.SiteRanges() {
		for _, half := range netcfg.ConnectedRoutes(p) {
			carried := slices.ContainsFunc(c.Addrs, func(a netip.Prefix) bool { return a.Addr().Is4() == half.Addr().Is4() })
			if goos == "darwin" && carried && half != dns.DirectSites() {
				out = append(out, netcfg.Route{Dst: half, Interface: c.Name})
			}
		}
	}
	return out
}

func (o overlayInterface) Close() error { return o.c.Close() }

// routeTable adds what the engine doesn't know: the resolver's direct upstreams
// (macOS's scoped routes, and the leak guard's exemption).
type routeTable struct {
	rt       RouteTable
	mode     domain.Mode
	sites    *sites.TUN // Network.sites
	followed func()     // NetworkOptions.Followed

	// mu orders Enforce, SetDirectUpstreams and Close: every Enforce
	// carries the upstreams of its time.
	mu        sync.Mutex
	closed    bool
	want      *dataplane.RouteTableWant // last given; nil before the first
	upstreams []netip.AddrPort
	learned   []netip.Addr
	users     []uint32 // the transports' programs run as
	// exempted caches GuardFor of the last want with its upstreams: a
	// country-sized direct set takes a while.
	exempted *routetable.Exempt
}

var errRouteTableClosed = errors.New("route table closed")

func newRouteTable(rt RouteTable, mode domain.Mode, of *sites.TUN, followed func()) *routeTable {
	return &routeTable{rt: rt, mode: mode, sites: of, followed: followed}
}

func (t *routeTable) Enforce(ctx context.Context, w dataplane.RouteTableWant) error {
	defer t.followed()
	t.mu.Lock()
	defer t.mu.Unlock()
	// Kept for SetDirectUpstreams, whose callers run on other goroutines:
	// a copy of the engine's slices.
	w.Overlay, w.Bypass, w.Nodes = slices.Clone(w.Overlay), slices.Clone(w.Bypass), slices.Clone(w.Nodes)
	t.want, t.exempted = &w, nil // the route table keeps trying it
	if t.sites == nil {
		return t.rt.Enforce(ctx, t.wantOf(w))
	}
	return errors.Join(t.sites.Change(sites.Ways{Direct: w.Direct, Site: w.Sites}), t.rt.Enforce(ctx, t.wantOf(w)))
}

func (t *routeTable) wantOf(w dataplane.RouteTableWant) routetable.Want {
	if t.mode == domain.ModeLAN {
		return routetable.Want{Mode: routetable.ModeLAN, TUN: w.TUN, Nodes: w.Nodes, IPv6: w.IPv6, Bypass: w.Bypass, Learned: t.learned, Apps: w.Apps}
	}
	overlay, sitesTUN := w.Overlay, ""
	if t.sites != nil {
		if own := t.sites.Own(); own != nil {
			sitesTUN = own.Name
		}
		// As the overlay's: the TUN's ahead of every other route, and refused while it is down.
		overlay = slices.Concat(overlay, dns.SiteRanges())
	}
	return routetable.Want{
		TUN: w.TUN, SitesTUN: sitesTUN, Overlay: overlay, Direct: w.Direct, Bypass: w.Bypass, IPv6: w.IPv6,
		Upstreams: t.upstreams, Users: t.users, Learned: t.learned, ListArrived: w.ListArrived, Interim: w.Interim, Apps: w.Apps, Sites: w.Sites,
	}
}

func (t *routeTable) again(ctx context.Context) error {
	if t.want == nil {
		return nil
	}
	if err := t.rt.Enforce(ctx, t.wantOf(*t.want)); err != nil {
		return fmt.Errorf("route table: %w", err)
	}
	return nil
}

// SetUsers has the users' packets go around the tunnel, from the first Enforce on.
func (t *routeTable) SetUsers(ctx context.Context, users []uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.mode == domain.ModeLAN || slices.Equal(users, t.users) {
		return nil
	}
	t.users = users
	return t.again(ctx)
}

// SetLearned has the p2p links' addresses reached by the physical network.
func (t *routeTable) SetLearned(ctx context.Context, addrs []netip.Addr) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || slices.Equal(addrs, t.learned) {
		return nil
	}
	t.learned = addrs
	return t.again(ctx)
}

// SetDirectUpstreams keeps the direct DNS upstreams reachable from the sockets
// bound to the physical interface. Before the first Enforce they are kept for
// it.
func (t *routeTable) SetDirectUpstreams(ctx context.Context, addrs []netip.AddrPort) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errRouteTableClosed
	}
	addrs = slices.Clone(addrs)
	slices.SortFunc(addrs, func(a, b netip.AddrPort) int { return a.Compare(b) })
	addrs = slices.Compact(addrs)
	if slices.Equal(addrs, t.upstreams) {
		return nil
	}
	t.upstreams, t.exempted = addrs, nil
	return t.again(ctx)
}

// exempt is what the leak guard exempts, which is also the kill switch's
// connected shape. False before the first Enforce, and once closed.
func (t *routeTable) exempt() (routetable.Exempt, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.want == nil || t.closed {
		return routetable.Exempt{}, false
	}
	if t.exempted == nil {
		e := routetable.GuardFor(t.wantOf(*t.want))
		t.exempted = &e
	}
	return *t.exempted, true
}

func (t *routeTable) Changed() <-chan struct{} { return t.rt.Changed() }

func (t *routeTable) Status() dataplane.RouteTableStatus {
	s := t.rt.Status()
	if t.sites != nil {
		s.Sites = dataplane.SitesProblem(t.sites.Problem())
	}
	return s
}

func (t *routeTable) Close() error {
	defer t.followed()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	return t.rt.Close()
}

// dnsResolver is the engine's Resolver; a valid listen replaces where it listens
// and whom it answers. With domain.ModeLAN every name outside the space
// resolves direct, whatever the rules say: they route nothing there, so a name
// they send to an exit node or block would only fail.
type dnsResolver struct {
	s      *dns.Server
	at     netip.Addr // Stack.Resolver
	listen netip.Addr
	mode   domain.Mode
}

func (r dnsResolver) Update(c dataplane.ResolverConfig) { r.s.Update(r.config(c)) }
func (r dnsResolver) Unanswered() bool                  { return r.s.Unanswered() }

func (r dnsResolver) config(c dataplane.ResolverConfig) dns.Config {
	if r.mode == domain.ModeLAN {
		c.Route, c.RouteAddr = nil, nil // nil: direct
	}
	d := dnsConfig(c)
	if r.at.IsValid() && len(d.Listen) > 0 {
		d.Listen = []netip.Addr{r.at}
	}
	if r.listen.IsValid() && len(d.Listen) > 0 {
		d.Listen = []netip.Addr{r.listen}
		d.Clients = []netip.Prefix{netip.PrefixFrom(r.listen, r.listen.BitLen())}
	}
	return d
}

func dnsConfig(c dataplane.ResolverConfig) dns.Config {
	d := dns.Config{Listen: c.Listen, Clients: c.Clients, Zones: c.Zones, Names: c.Names, Overlay: c.Overlay}
	if route := c.Route; route != nil {
		d.Route = func(name string) dns.Route { return dnsRoute(route(name)) }
	}
	if route := c.RouteAddr; route != nil {
		d.RouteAddr = func(a netip.Addr) dns.Route { return dnsRoute(route(a)) }
	}
	return d
}

func dnsRoute(r dataplane.NameRoute) dns.Route {
	switch r.Kind {
	case dataplane.ResolveDirect:
		return dns.Route{Kind: dns.RouteDirect, ByName: r.ByName}
	case dataplane.ResolveTunnel:
		return dns.Route{Kind: dns.RouteTunnel, Via: r.Via, ByName: r.ByName}
	}
	return dns.Route{Kind: dns.RouteBlock}
}
