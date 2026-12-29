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
		Pass: func(on bool) error { return users.Pass(context.Background(), supervisor.OutletUID, on, n.logs.Logger) },
		Report: func(e *supervisor.EgressInfo) {
			n.report.set(func(p *report) {
				p.egress = nil
				if e != nil {
					out := servers.EgressOf(*e)
					p.egress = &out
				}
			})
		},
	}
	if n.cfg.DNS {
		if o.Upstreams = n.cfg.DNSUpstreams; len(o.Upstreams) == 0 {
			o.Upstreams = servers.DefaultUpstreams
		}
	}
	return supervisor.NewOutlet(o)
}
