package agent

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Only a worker's data plane has no Device.
func (dp *DataPlane) inWorker() bool { return dp.Device == nil }

// newResolver reads the OS's resolvers when nobody set a device's upstreams,
// so it must run before the OS is pointed at the resolver; own keeps out what the
// node itself wrote there. A worker never falls back to those
// (docs/design/routing.md "Upstreams").
func (r *runner) newResolver() *dns.Server {
	upstreams := r.dp.DNSUpstreams
	if !r.dp.inWorker() {
		upstreams = r.settings.DNSUpstreams
	}
	r.asksOSResolvers = len(upstreams) == 0 && !r.dp.inWorker()
	if r.asksOSResolvers {
		own := []netip.Addr{r.membership.Section().Node.IPv4, r.membership.Section().Node.IPv6}
		host, err := r.dp.Device.SystemUpstreams(own)
		r.upstreamsUnknown.Store(err != nil)
		if err != nil {
			r.dp.Log.Warn("DNS: the system's resolvers are unknown; direct names won't resolve until a read of them works", "err", err)
		}
		for _, a := range host {
			upstreams = append(upstreams, netip.AddrPortFrom(a, dns.Port))
		}
	}
	if len(upstreams) == 0 {
		if r.dp.inWorker() {
			// The egress refuses each one. An exit node's are counted and logged by
			// workerUpstreams; no node asks a non-exit's resolver, so it says
			// this at debug.
			say := r.dp.Log.Warn
			if !r.membership.Section().Node.Egress {
				say = r.dp.Log.Debug
			}
			say("DNS: no upstream to ask: the egress refuses every configured one; tunnel-bound names won't resolve")
		} else if !r.upstreamsUnknown.Load() { // a failed read warned already
			r.dp.Log.Warn("DNS: no upstream to ask; set one with dns.upstream in config.json")
		}
	}
	r.upstreams = slices.Clone(upstreams)
	o := dns.Options{Upstreams: upstreams, Port: r.dp.tuning.dnsPort, Log: r.dp.Log}
	if !r.membership.ClosedOff() {
		// Queries to exit nodes leave through the TUN only, never around it.
		o.TunnelControl = dns.BindToInterface(r.tun)
	}
	o.Control = r.upstreamControl()
	return dns.New(o)
}

// upstreamControl marks the direct upstreams' queries as the links' are, so they
// leave around the tunnel whatever the route table holds. On macOS and Windows they
// are bound to the physical interface instead. On macOS that reaches only what a
// route on it reaches: routeTable.SetDirectUpstreams gives each upstream one, and exempts them
// from the leak guard. Mode lan leaves them to the OS's routing: bound,
// they would reach nothing another VPN's routes cover.
func (r *runner) upstreamControl() func(network, address string, c syscall.RawConn) error {
	if !r.dp.egressInterface && (!r.dp.RouteTable || r.mode() == routetable.ModeLAN) {
		return nil
	}
	return routetable.SocketControl()
}

func (r *runner) setUpstreams(ups []netip.AddrPort) {
	r.dp.DNSUpstreams = ups
	if r.resolver == nil {
		return
	}
	r.resolver.SetUpstreams(ups)
	r.upstreams = slices.Clone(ups)
	r.dp.Log.Info("DNS: the resolver's upstreams changed", "upstreams", len(ups))
}

// noUpstream is nil for a worker, which reports its upstreams as
// dns_upstream_refused instead.
func (r *runner) noUpstream() func() bool {
	if r.resolver == nil || r.dp.inWorker() {
		return nil
	}
	srv := r.resolver
	return func() bool { return !srv.HasUpstreams() }
}

// dnsGuard is a device's OS resolver configuration while it should resolve through
// the node, and why it may not. The status reads it from any goroutine.
type dnsGuard struct {
	mu sync.Mutex
	// supplemental: the OS gets the node's resolver for the space's names
	// alone (mode lan), so no other name is unprotected, and a failure
	// leaves those alone unresolved. Only the runner's goroutine writes it.
	supplemental bool

	on  bool // the OS should resolve through the node now
	sys dns.System
	err error // pointing the OS failed
}

func (g *dnsGuard) setMode(m routetable.Mode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.supplemental = m == routetable.ModeLAN
}

func (g *dnsGuard) set(on bool, sys dns.System, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.on, g.sys, g.err = on, sys, err
}

func (g *dnsGuard) system() dns.System {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sys
}

// problem says why the OS may resolve names outside the node while it should not,
// or a dns problem that isn't unprotected (dns.ErrUpstreamsStale and the like).
func (g *dnsGuard) problem() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case !g.on:
		return nil
	case g.supplemental:
		var p error
		if g.sys != nil {
			p = dns.NotUnprotected(g.sys.Problem())
		}
		if g.err != nil && !errors.Is(p, dns.ErrNamesUnresolved) {
			p = errors.Join(fmt.Errorf("%w: %v", dns.ErrNamesUnresolved, g.err), p)
		}
		return p
	case g.err != nil && g.sys != nil:
		// An Update that failed may have failed in part: what the OS
		// configuration says still holds beside it.
		return dns.PointingFailedBeside(g.err, g.sys.Problem())
	case g.err != nil:
		return dns.PointingFailed(g.err)
	case g.sys != nil:
		return g.sys.Problem()
	}
	return nil
}

// systemConfig is how a device's OS should resolve now. Unless somebody set
// its upstreams, the resolver follows the OS's own resolvers when another program
// changes them. A worker (no Device) leaves the OS alone.
func (r *runner) systemConfig() (dns.SystemConfig, bool) {
	if r.dp.Device == nil || r.resolver == nil {
		return dns.SystemConfig{}, false
	}
	c := dns.SystemConfig{Interface: r.tun, Servers: []netip.Addr{r.membership.Section().Node.IPv4}, Log: r.dp.Log}
	if r.engine.Status().IPv6 {
		c.Servers = append(c.Servers, r.membership.Section().Node.IPv6)
	}
	if netmap.CheckLabel(r.membership.Section().SpaceName) == nil {
		c.Search = netmap.Zones(r.membership.Section().SpaceName)
	}
	if r.guard.supplemental {
		if len(c.Search) == 0 {
			return dns.SystemConfig{}, false
		}
		c.Supplemental = true
	} else if len(c.Search) > 0 {
		c.Search, c.Routed = c.Search[:1], c.Search[1:]
	}
	if r.asksOSResolvers {
		srv, own, log := r.resolver, []netip.Addr{r.membership.Section().Node.IPv4, r.membership.Section().Node.IPv6}, r.dp.Log
		routes, unknown := r.routes, &r.upstreamsUnknown
		c.UpstreamsUnknown = unknown.Load()
		c.Upstreams = func(host []netip.Addr) {
			unknown.Store(false)
			var ups []netip.AddrPort
			for _, a := range host {
				if !slices.Contains(own, a) && !a.IsUnspecified() {
					ups = append(ups, netip.AddrPortFrom(a, dns.Port))
				}
			}
			srv.SetUpstreams(ups)
			if routes != nil {
				if err := routes.SetDirectUpstreams(context.Background(), ups); err != nil {
					log.Warn("DNS: keeping the direct upstreams reachable failed", "err", path.RedactError(err))
				}
			}
			log.Info("DNS: the system's own resolvers changed", "upstreams", len(ups))
		}
	}
	return c, true
}

// pointSystem points a device's OS resolver at the node's, or updates it. A
// failure is retried on the retry timer.
func (r *runner) pointSystem() {
	want, ok := r.systemConfig()
	if !ok {
		return
	}
	sys := r.guard.system()
	if sys != nil && sameSystem(want, r.systemCfg) {
		return
	}
	var err error
	if sys != nil {
		err = sys.Update(want)
	} else if sys, err = r.dp.Device.SetSystemDNS(want); err != nil {
		// Nothing was pointed, so there is nothing to update, check or
		// restore; and a failed set may hand back a typed nil.
		sys = nil
	}
	if err != nil {
		r.guard.set(true, sys, err)
		r.dnsRetryAt = time.Now().Add(r.dp.tuning.retryAfter)
		if want.Supplemental {
			r.dp.Log.Warn("DNS: publishing the node's resolver for the space's names failed: they may not resolve; retrying",
				"in", r.dp.tuning.retryAfter, "err", err)
			return
		}
		r.dp.Log.Error("DNS: the system doesn't resolve through the node: names may leave outside the tunnel; retrying",
			"in", r.dp.tuning.retryAfter, "err", err)
		return
	}
	r.guard.set(true, sys, nil)
	r.systemCfg, r.dnsRetryAt = want, time.Time{}
	if want.Supplemental {
		r.dp.Log.Info("DNS: the system asks the node for the space's names alone", "domains", want.Search, "servers", want.Servers)
		if p := r.guard.problem(); p != nil {
			r.dp.Log.Info("DNS: not everything works", "err", p)
		}
		return
	}
	if p := sys.Problem(); p != nil {
		switch {
		case dns.Deferred(sys):
			r.dp.Log.Error("DNS: the system's new configuration waits for another program's write of it to settle: names may leave outside the tunnel meanwhile", "servers", want.Servers, "err", p)
		case dns.Unprotected(p):
			r.dp.Log.Error("DNS: the system resolves through the node, but not only: names may leave outside the tunnel", "err", p)
		default:
			// The OS configuration warned when the read failed: one
			// warning an episode.
			r.dp.Log.Info("DNS: the system resolves through the node; the direct upstreams may be stale", "err", p)
		}
		return
	}
	r.dp.Log.Info("DNS: the system resolves through the node", "servers", want.Servers)
}

func (r *runner) restoreSystem() {
	sys := r.guard.system()
	r.guard.set(false, nil, nil)
	r.systemCfg, r.dnsRetryAt = dns.SystemConfig{}, time.Time{}
	if sys == nil {
		return
	}
	if err := sys.Restore(); err != nil {
		r.dp.Log.Warn("DNS: restoring the system's resolver configuration", "err", err)
	}
}

func sameSystem(a, b dns.SystemConfig) bool {
	return a.Interface == b.Interface && slices.Equal(a.Servers, b.Servers) && slices.Equal(a.Search, b.Search) && slices.Equal(a.Routed, b.Routed) &&
		a.Supplemental == b.Supplemental
}

// defaultWorkerUpstreams are Quad9 then Cloudflare over IPv4, then both over IPv6
// (docs/design/routing.md "Upstreams").
var defaultWorkerUpstreams = []netip.AddrPort{
	netip.AddrPortFrom(netip.MustParseAddr("9.9.9.9"), dns.Port),
	netip.AddrPortFrom(netip.MustParseAddr("1.1.1.1"), dns.Port),
	netip.AddrPortFrom(netip.MustParseAddr("2620:fe::fe"), dns.Port),
	netip.AddrPortFrom(netip.MustParseAddr("2606:4700:4700::1111"), dns.Port),
}

// orderForUplink puts the family the uplink carries first when it carries exactly
// one, so a single-family exit doesn't wait out a dead family's timeout.
func orderForUplink(ups []netip.AddrPort, e supervisor.EgressInfo) []netip.AddrPort {
	out := slices.Clone(ups)
	if e.IPv4 == e.IPv6 {
		return out
	}
	slices.SortStableFunc(out, func(a, b netip.AddrPort) int {
		afirst, bfirst := a.Addr().Is4() == e.IPv4, b.Addr().Is4() == e.IPv4
		switch {
		case afirst && !bfirst:
			return -1
		case !afirst && bfirst:
			return 1
		}
		return 0
	})
	return out
}

// workerUpstreams leaves out the upstreams the worker's egress refuses. Only an
// exit's are counted and logged, since no device asks another server's resolver.
// e is the uplink snapshot the caller's config is built from.
func (s *serverSpaces) workerUpstreams(e supervisor.EgressInfo) []netip.AddrPort {
	if !s.dns {
		return nil
	}
	ups := s.dnsUpstreams
	if len(ups) == 0 {
		ups = orderForUplink(defaultWorkerUpstreams, e)
	}
	var out, refused []netip.AddrPort
	for _, a := range ups {
		if supervisor.EgressRefused(a.Addr(), s.egressAllowed) {
			refused = append(refused, a)
			continue
		}
		out = append(out, a)
	}
	if !s.maps.Member.Section().Node.Egress {
		// Forgotten, so a map that makes the node an exit node reports from
		// scratch.
		s.refusedLogged = nil
		s.report.set(func(p *report) { p.dnsUpstreamsRefused = 0 })
		return out
	}
	if !slices.Equal(refused, s.refusedLogged) {
		for _, a := range refused {
			hint := "egress.dns_upstream or egress.private_prefixes"
			if supervisor.EgressNotWorthAllowing(a.Addr()) {
				hint = "egress.dns_upstream"
			}
			s.log.Warn("DNS: the worker's egress refuses the upstream; not configured for the resolver",
				"upstream", a, "hint", hint)
		}
		s.refusedLogged = refused
	}
	s.report.set(func(p *report) { p.dnsUpstreamsRefused = len(refused) })
	return out
}
