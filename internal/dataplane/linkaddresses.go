package dataplane

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// LinkAddress is where the node's own links go. They need a way around the tunnel, and
// every program on the machine may get the same one.
type LinkAddress struct {
	Address netip.AddrPort // an IPv4 address is never in its IPv6 form
	Network string         // "udp" or "tcp"
	// ByExitInterface: a server dials it by its egress interface alone.
	ByExitInterface bool
}

// LinkAddresses are of the endpoints an engine dials for s, and no others. exitInterface
// is EngineConfig.ExitInterface.
func LinkAddresses(s netmap.Section, reg *transport.Registry, exitInterface bool) []LinkAddress {
	pc, b := PathConfigFrom(s, reg, exitInterface), newLinkBudgets(reg)
	b.budgetAndDropTooSmall(&pc, nil)
	return pc.linkAddresses(reg)
}

// linkAddresses leaves out an endpoint without an address, whose transport finds its own
// way, and a program's, whose user has one.
func (pc PathConfig) linkAddresses(reg *transport.Registry) []LinkAddress {
	var out []LinkAddress
	for _, l := range pc.Table.Links {
		for _, e := range l.Endpoints {
			t, _ := reg.Get(e.Transport)
			ap, err := netip.ParseAddrPort(e.Address)
			if _, program := t.(transport.SelfRouted); program || err != nil {
				continue
			}
			a := LinkAddress{Address: netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), Network: t.Network(), ByExitInterface: e.ByExitInterface}
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}
