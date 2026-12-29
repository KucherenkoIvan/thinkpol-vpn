//go:build linux && !android

package agent

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/servers"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
)

func (n *Node) deviceOutlet(users *host.Users) dataplane.Outlet {
	o := supervisor.OutletOptions{
		OutletSettings: supervisor.OutletSettings{Interface: n.cfg.EgressInterface, Allowed: n.cfg.EgressAllowed}, Log: n.logs.Logger,
		Pass:   func(on bool) error { return users.Pass(context.Background(), supervisor.OutletUID, on, n.logs.Logger) },
		Report: n.report.outlet,
	}
	if n.cfg.DNS {
		if o.Upstreams = n.cfg.DNSUpstreams; len(o.Upstreams) == 0 {
			o.Upstreams = servers.DefaultUpstreams
		}
	}
	refused := 0
	for _, u := range o.Upstreams {
		if supervisor.EgressRefused(u.Addr(), o.Allowed) {
			n.logs.Warn("DNS: the exit refuses the upstream, as it does members", "upstream", u, "hint", "egress.dns_upstream or egress.private_prefixes")
			refused++
		}
	}
	n.report.set(func(p *report) { p.dnsUpstreamsRefused = refused })
	return supervisor.NewOutlet(o)
}
