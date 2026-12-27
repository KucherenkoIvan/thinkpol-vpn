package agent

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// localNetwork is what allow_local_network sends direct and lets past the kill switch: the subnets
// the device is on that lie inside the local ranges. One that overlaps the
// space's networks is left out whole. A single address is the device's own, not
// a subnet. IPv6 link-local addresses need no rule: they are used with their
// interface, and the kill switch lets them out anyway.
func (n *Node) localNetwork(s netmap.Section) []netip.Prefix {
	if d := n.Settings(); d.Mode == domain.ModeLAN || !d.AllowLocalNetwork {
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
