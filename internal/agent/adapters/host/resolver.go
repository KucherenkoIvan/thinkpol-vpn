package host

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// OpenResolver reads the OS's resolvers when a device is given no upstreams,
// so it must run before the OS is pointed at the resolver; own keeps out what the
// node itself wrote there. A worker never falls back to those
// (docs/design/routing.md "Upstreams").
func (n *Network) OpenResolver(s netmap.Section, upstreams []netip.AddrPort) dataplane.Resolver {
	n.asksOSResolvers = len(upstreams) == 0 && !n.inWorker()
	if n.asksOSResolvers {
		own := []netip.Addr{s.Node.IPv4, s.Node.IPv6}
		host, err := n.o.Device.SystemUpstreams(own)
		n.upstreamsUnknown.Store(err != nil)
		if err != nil {
			n.o.Log.Warn("DNS: the system's resolvers are unknown; direct names won't resolve until a read of them works", "err", err)
		}
		for _, a := range host {
			upstreams = append(upstreams, netip.AddrPortFrom(a, dns.Port))
		}
	}
	if len(upstreams) == 0 {
		if n.inWorker() {
			// The egress refuses each one. An exit node's are counted and logged by
			// workerUpstreams; no node asks a non-exit's resolver, so it says
			// this at debug.
			say := n.o.Log.Warn
			if !s.Node.Egress {
				say = n.o.Log.Debug
			}
			say("DNS: no upstream to ask: the egress refuses every configured one; tunnel-bound names won't resolve")
		} else if !n.upstreamsUnknown.Load() { // a failed read warned already
			n.o.Log.Warn("DNS: no upstream to ask; set one with dns.upstream in config.json")
		}
	}
	n.upstreams = slices.Clone(upstreams)
	o := dns.Options{Upstreams: upstreams, Port: n.o.DNSPort, Log: n.o.Log}
	r := dnsResolver{listen: n.o.DNSListen, mode: n.mode}
	switch over := n.stack(); {
	case over != nil:
		o.Net, o.Sites = over.Net, over.Sites
		r.at, r.sitesChanged = over.Resolver, over.SitesChanged
		over.Search(zonesOf(s))
	case !n.inWorker():
		// Queries to exit nodes leave through the TUN only, never around it.
		o.TunnelControl = dns.BindToInterface(n.tun)
		if n.sites != nil {
			o.Sites = n.sites
		}
	}
	o.Control = n.upstreamControl()
	n.resolver = dns.New(o)
	r.s = n.resolver
	return r
}

// upstreamControl marks the direct upstreams' queries as the links' are, so they
// leave around the tunnel whatever the route table holds. On macOS and Windows they
// are bound to the physical interface instead. On macOS that reaches only what a
// route on it reaches: routeTable.SetDirectUpstreams gives each upstream one, and exempts them
// from the leak guard. Mode lan leaves them to the OS's routing: bound,
// they would reach nothing another VPN's routes cover.
func (n *Network) upstreamControl() func(network, address string, c syscall.RawConn) error {
	if !n.o.EgressInterface && (n.inWorker() || n.mode == domain.ModeLAN || n.stack() != nil) {
		return nil
	}
	return routetable.SocketControl()
}

// KeepUpstreams keeps the direct upstreams reachable, once the route table has something to
// enforce.
func (n *Network) KeepUpstreams(ctx context.Context) {
	if n.resolver == nil || n.routes == nil {
		return
	}
	if err := n.routes.SetDirectUpstreams(ctx, n.upstreams); err != nil {
		n.o.Log.Warn("DNS: keeping the direct upstreams reachable failed", "err", redact.Error(err))
	}
}

// SetUpstreams is a worker's.
func (n *Network) SetUpstreams(ups []netip.AddrPort) {
	if n.resolver == nil {
		return
	}
	n.resolver.SetUpstreams(ups)
	n.upstreams = slices.Clone(ups)
	n.o.Log.Info("DNS: the resolver's upstreams changed", "upstreams", len(ups))
}

func (n *Network) CloseResolver() {
	if n.resolver != nil {
		_ = n.resolver.Close()
	}
	n.resolver = nil
}

// Names says how names resolve from here on, on any goroutine. A worker's upstreams are its
// supervisor's to tell of.
func (n *Network) Names() func() ports.Names {
	guard, srv := n.guard, n.resolver
	if n.inWorker() {
		srv = nil
	}
	return func() ports.Names {
		problem := guard.problem()
		s := ports.Names{Unprotected: dns.Unprotected(problem), Causes: dns.Causes(problem),
			SpaceUnresolved: errors.Is(problem, dns.ErrNamesUnresolved), UpstreamsStale: errors.Is(problem, dns.ErrUpstreamsStale)}
		// Unknown upstreams (stale) aren't absent ones: one cause, one code.
		s.NoUpstream = !s.UpstreamsStale && (errors.Is(problem, dns.ErrNoSystemUpstream) || srv != nil && !srv.HasUpstreams())
		return s
	}
}

// dnsGuard is a device's OS resolver configuration while it should resolve through
// the node, and why it may not. The status reads it from any goroutine.
type dnsGuard struct {
	mu sync.Mutex
	// supplemental: the OS gets the node's resolver for the space's names
	// alone (mode lan), so no other name is unprotected, and a failure
	// leaves those alone unresolved. Only the Network's goroutine writes it.
	supplemental bool

	on  bool // the OS should resolve through the node now
	sys dns.System
	err error // pointing the OS failed
}

func (g *dnsGuard) setMode(m domain.Mode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.supplemental = m == domain.ModeLAN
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
// changes them. A worker leaves the OS alone.
func (n *Network) systemConfig(s netmap.Section, ipv6 bool) (dns.SystemConfig, bool) {
	if n.inWorker() || n.resolver == nil {
		return dns.SystemConfig{}, false
	}
	c := dns.SystemConfig{Interface: n.tun, Servers: []netip.Addr{s.Node.IPv4}, Log: n.o.Log}
	if ipv6 {
		c.Servers = append(c.Servers, s.Node.IPv6)
	}
	c.Search = zonesOf(s)
	if n.guard.supplemental {
		if len(c.Search) == 0 {
			return dns.SystemConfig{}, false
		}
		c.Supplemental = true
	} else if len(c.Search) > 0 {
		c.Search, c.Routed = c.Search[:1], c.Search[1:]
	}
	if n.asksOSResolvers {
		srv, own, log := n.resolver, []netip.Addr{s.Node.IPv4, s.Node.IPv6}, n.o.Log
		routes, unknown := n.routes, &n.upstreamsUnknown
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
					log.Warn("DNS: keeping the direct upstreams reachable failed", "err", redact.Error(err))
				}
			}
			log.Info("DNS: the system's own resolvers changed", "upstreams", len(ups))
		}
	}
	return c, true
}

func zonesOf(s netmap.Section) []string {
	if netmap.CheckLabel(s.SpaceName) != nil {
		return nil
	}
	return netmap.Zones(s.SpaceName)
}

// PointSystem points a device's OS resolver at the node's, or updates it, and has the
// machine's own firewall let the space in. A failure is retried at RetryAt.
func (n *Network) PointSystem(s netmap.Section, ipv6 bool) {
	n.pointResolver(s, ipv6)
	n.letSpaceIn(s)
}

func (n *Network) pointResolver(s netmap.Section, ipv6 bool) {
	want, ok := n.systemConfig(s, ipv6)
	if !ok {
		return
	}
	sys := n.guard.system()
	if sys != nil && sameSystem(want, n.systemCfg) {
		return
	}
	var err error
	if sys != nil {
		err = sys.Update(want)
	} else if sys, err = n.o.Device.SetSystemDNS(want); err != nil {
		// Nothing was pointed, so there is nothing to update, check or
		// restore; and a failed set may hand back a typed nil.
		sys = nil
	}
	if err != nil {
		n.guard.set(true, sys, err)
		n.retryAt = time.Now().Add(n.o.RetryAfter)
		if want.Supplemental {
			n.o.Log.Warn("DNS: publishing the node's resolver for the space's names failed: they may not resolve; retrying",
				"in", n.o.RetryAfter, "err", err)
			return
		}
		n.o.Log.Error("DNS: the system doesn't resolve through the node: names may leave outside the tunnel; retrying",
			"in", n.o.RetryAfter, "err", err)
		return
	}
	n.guard.set(true, sys, nil)
	n.systemCfg, n.retryAt = want, time.Time{}
	if want.Supplemental {
		n.o.Log.Info("DNS: the system asks the node for the space's names alone", "domains", want.Search, "servers", want.Servers)
		if p := n.guard.problem(); p != nil {
			n.o.Log.Info("DNS: not everything works", "err", p)
		}
		return
	}
	if p := sys.Problem(); p != nil {
		switch {
		case dns.Deferred(sys):
			n.o.Log.Error("DNS: the system's new configuration waits for another program's write of it to settle: names may leave outside the tunnel meanwhile", "servers", want.Servers, "err", p)
		case dns.Unprotected(p):
			n.o.Log.Error("DNS: the system resolves through the node, but not only: names may leave outside the tunnel", "err", p)
		default:
			// The OS configuration warned when the read failed: one
			// warning an episode.
			n.o.Log.Info("DNS: the system resolves through the node; the direct upstreams may be stale", "err", p)
		}
		return
	}
	n.o.Log.Info("DNS: the system resolves through the node", "servers", want.Servers)
}

func (n *Network) RetrySystem(s netmap.Section, ipv6 bool) {
	n.retryAt = time.Time{}
	n.PointSystem(s, ipv6)
}

func (n *Network) RestoreSystem() {
	sys := n.guard.system()
	n.guard.set(false, nil, nil)
	n.systemCfg, n.retryAt = dns.SystemConfig{}, time.Time{}
	if !n.inWorker() {
		n.letIn = nil
		if err := n.o.Device.letNobodyIn(); err != nil {
			n.o.Log.Warn("removing the rule that lets the space's devices in from the machine's own firewall failed; the next start tries again", "err", err)
		}
	}
	if sys == nil {
		return
	}
	if err := sys.Restore(); err != nil {
		n.o.Log.Warn("DNS: restoring the system's resolver configuration", "err", err)
	}
}

func sameSystem(a, b dns.SystemConfig) bool {
	return a.Interface == b.Interface && slices.Equal(a.Servers, b.Servers) && slices.Equal(a.Search, b.Search) && slices.Equal(a.Routed, b.Routed) &&
		a.Supplemental == b.Supplemental
}
