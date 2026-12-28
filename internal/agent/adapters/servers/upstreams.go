package servers

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
)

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
func (s *Spaces) workerUpstreams(e supervisor.EgressInfo) []netip.AddrPort {
	if !s.DNS {
		return nil
	}
	ups := s.DNSUpstreams
	if len(ups) == 0 {
		ups = orderForUplink(defaultWorkerUpstreams, e)
	}
	var out, refused []netip.AddrPort
	for _, a := range ups {
		if supervisor.EgressRefused(a.Addr(), s.EgressAllowed) {
			refused = append(refused, a)
			continue
		}
		out = append(out, a)
	}
	if !s.Commands.Member.Section().Node.Egress {
		// Forgotten, so a map that makes the node an exit node reports from
		// scratch.
		s.refusedLogged = nil
		s.View.UpstreamsRefused(0)
		return out
	}
	if !slices.Equal(refused, s.refusedLogged) {
		for _, a := range refused {
			hint := "egress.dns_upstream or egress.private_prefixes"
			if supervisor.EgressNotWorthAllowing(a.Addr()) {
				hint = "egress.dns_upstream"
			}
			s.Log.Warn("DNS: the worker's egress refuses the upstream; not configured for the resolver",
				"upstream", a, "hint", hint)
		}
		s.refusedLogged = refused
	}
	s.View.UpstreamsRefused(len(refused))
	return out
}
