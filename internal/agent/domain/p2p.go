package domain

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func isP2P(e netmap.Endpoint) bool { return e.Transport == linksettings.P2P }

func HasP2P(l netmap.Link) bool { return slices.ContainsFunc(l.Endpoints, isP2P) }

// SpareNeighbors are those whose link may well never open while their traffic has another
// path.
func SpareNeighbors(s netmap.Section) (out []netmap.NodeID) {
	for _, l := range s.Links {
		elsewhere := slices.ContainsFunc(s.Peers, func(p netmap.Peer) bool {
			return p.ID == l.Peer && slices.ContainsFunc(p.Paths, func(h netmap.Path) bool { return h.FirstHop != l.Peer })
		})
		if onlyP2P(l) && elsewhere {
			out = append(out, l.Peer)
		}
	}
	return out
}

func onlyP2P(l netmap.Link) bool {
	return HasP2P(l) && !slices.ContainsFunc(l.Endpoints, func(e netmap.Endpoint) bool { return !isP2P(e) })
}

func ByP2P(in netmap.InboundLink) bool { return in.Transport == linksettings.P2P }

// AnswersP2P: a neighbor dials this node over p2p, or a machine that asks to join.
func AnswersP2P(s netmap.Section) bool {
	return slices.ContainsFunc(s.Inbound, ByP2P) ||
		s.Node.Ingress && slices.ContainsFunc(s.Places, func(p netmap.Place) bool { return p.Transport == linksettings.P2P })
}

// AnswersNeighbors: some node may have no other to ask for the space's map and lists. A
// device that nobody dials is asked nothing.
func AnswersNeighbors(s netmap.Section) bool {
	return AnswersP2P(s) || s.Node.Ingress && len(s.Node.Listeners) > 0
}

// HasNeighbor is whether s has a link with node, whichever of the two dials.
func HasNeighbor(s netmap.Section, node netmap.NodeID) bool {
	return slices.ContainsFunc(s.Links, func(l netmap.Link) bool { return l.Peer == node }) ||
		slices.ContainsFunc(s.Inbound, func(l netmap.InboundLink) bool { return l.Peer == node })
}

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
