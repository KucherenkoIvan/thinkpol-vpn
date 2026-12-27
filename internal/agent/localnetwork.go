package agent

import (
	"net"
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// InterfaceSubnets are the networks of the host's interfaces that are up and
// have a carrier, a container bridge's included, but not those of loopback and
// point-to-point ones (the TUN, another VPN's). An interface that can't be read
// has none, so what isn't known stays in the tunnel.
func InterfaceSubnets() []netip.Prefix {
	ifcs, _ := net.Interfaces()
	var out []netip.Prefix
	for _, ifc := range ifcs {
		addrs, _ := ifc.Addrs()
		out = append(out, subnetsOf(ifc.Flags, addrs)...)
	}
	return out
}

func subnetsOf(flags net.Flags, addrs []net.Addr) []netip.Prefix {
	const on = net.FlagUp | net.FlagRunning
	if flags&(on|net.FlagLoopback|net.FlagPointToPoint) != on {
		return nil
	}
	var out []netip.Prefix
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

// localNetwork is what allow_local_network sends direct and lets past the kill switch: the subnets
// the device is on that lie inside the local ranges. One that overlaps the
// space's networks is left out whole. A single address is the device's own, not
// a subnet. IPv6 link-local addresses need no rule: they are used with their
// interface, and the kill switch lets them out anyway.
func (n *Node) localNetwork(s netmap.Section) []netip.Prefix {
	if d := n.settings(); d.Mode == domain.ModeLAN || !d.AllowLocalNetwork {
		return nil
	}
	var out []netip.Prefix
	for _, p := range n.plat.Subnets() {
		if p.IsSingleIP() || !routetable.TrustedOnLink(p, lists.Local()) || p.Addr().Is6() && p.Addr().IsLinkLocalUnicast() ||
			p.Overlaps(s.Node.IPv4Network) || p.Overlaps(s.Node.IPv6Network) {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, netip.Prefix.Compare)
	return slices.Compact(out)
}
