package dataplane

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// DialedEndpoint is one that the node's own links are dialed at, for what lets them out
// around the tunnel.
type DialedEndpoint struct {
	Address netip.AddrPort // an IPv4 address is never in its IPv6 form
	Network string         // "udp" or "tcp"
	// ByExitInterface: a server dials it by its egress interface alone.
	ByExitInterface bool
}

// DialedEndpoints are those an engine dials for s, and no others. exitInterface is
// EngineConfig.ExitInterface.
func DialedEndpoints(s netmap.Section, reg *transport.Registry, exitInterface bool) []DialedEndpoint {
	pc, b := PathConfigFrom(s, reg, exitInterface), newLinkBudgets(reg)
	b.budgetAndDropTooSmall(&pc, nil)
	return pc.dialedEndpoints(reg)
}

// dialedEndpoints leaves out one without an address, whose transport finds its own way,
// and a plugin's (transport.SelfRouted).
func (pc PathConfig) dialedEndpoints(reg *transport.Registry) []DialedEndpoint {
	var out []DialedEndpoint
	for _, l := range pc.Table.Links {
		for _, e := range l.Endpoints {
			t, _ := reg.Get(e.Transport)
			ap, err := netip.ParseAddrPort(e.Address)
			if _, plugin := t.(transport.SelfRouted); plugin || err != nil {
				continue
			}
			a := DialedEndpoint{Address: netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), Network: t.Network(), ByExitInterface: e.ByExitInterface}
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}
