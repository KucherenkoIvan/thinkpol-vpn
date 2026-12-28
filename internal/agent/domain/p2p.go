package domain

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func isP2P(e netmap.Endpoint) bool { return e.Transport == linksettings.P2P }

func HasP2P(l netmap.Link) bool { return slices.ContainsFunc(l.Endpoints, isP2P) }

// OnlyP2P: the link may well never open, and its traffic has another path.
func OnlyP2P(l netmap.Link) bool {
	return HasP2P(l) && !slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return !isP2P(e) })
}

func ByP2P(in netmap.InboundLink) bool { return in.Transport == linksettings.P2P }

// AnswersP2P: a neighbor dials this node over p2p.
func AnswersP2P(s netmap.Section) bool { return slices.ContainsFunc(s.Inbound, ByP2P) }

// OutsideOf is who outside the space this node may turn to: nobody without a p2p
// link, and nobody at an address that a link dials by the egress interface, where all
// packets go that way.
func OutsideOf(s netmap.Section) (o netmap.Outside) {
	if !slices.ContainsFunc(s.Links, HasP2P) && !AnswersP2P(s) {
		return o
	}
	byExit := func(a netip.AddrPort) bool {
		return slices.ContainsFunc(s.Links, func(l netmap.Link) bool {
			return slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return e.ByEgressInterface && e.Address == a })
		})
	}
	o.STUN = slices.DeleteFunc(slices.Clone(s.Outside.STUN), byExit)
	o.NostrRelays = slices.DeleteFunc(slices.Clone(s.Outside.NostrRelays), func(r netmap.NostrRelay) bool { return byExit(r.Address) })
	return o
}
