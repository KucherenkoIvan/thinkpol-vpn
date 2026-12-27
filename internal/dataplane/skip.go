package dataplane

import (
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type Item uint8

const (
	ItemLink Item = iota + 1 // a link the node dials
	ItemEndpoint
	ItemInbound // a link the node accepts
	ItemRoute
	ItemHop // a first hop of a peer, or a next hop of a route
	ItemPeer
)

func (i Item) String() string {
	switch i {
	case ItemLink:
		return "link"
	case ItemEndpoint:
		return "endpoint"
	case ItemInbound:
		return "inbound link"
	case ItemRoute:
		return "route"
	case ItemHop:
		return "hop"
	case ItemPeer:
		return "peer"
	}
	return fmt.Sprintf("Item(%d)", uint8(i))
}

// Reason is why an entry was skipped, from a fixed vocabulary: unlike the
// errors behind it, it never quotes the map, so it can go into status and
// telemetry.
type Reason uint8

const (
	ReasonNotANode Reason = iota + 1 // no node id, or the node itself
	ReasonUnknownTransport
	ReasonUnusableAddress
	ReasonBadShaping // shaping that doesn't decode, or this node doesn't support
	ReasonRefused
	ReasonNoEndpoint
	ReasonMTUTooSmall // a link that leaves less than MinOverlayMTU for the overlay
	ReasonNotAdjacent // a hop that is neither dialed nor allowed to connect
	ReasonNoNextHop
	ReasonNoPath // a peer left without a first hop (it stays, unreachable)
	ReasonZeroKey
	ReasonOwnKey
	ReasonOwnAddress
	ReasonOutsideOverlay
	ReasonNoAddress
	ReasonKeyClaimed
	ReasonAddressClaimed
	ReasonIngressOff // a link that needs ingress, on a node with ingress off
	// ReasonNoEgressInterface: the endpoint is for a server's egress interface, and
	// the node has none, or the transport is a program, which can't use it.
	ReasonNoEgressInterface
)

func (r Reason) String() string {
	switch r {
	case ReasonNotANode:
		return "not a node"
	case ReasonUnknownTransport:
		return "unknown transport"
	case ReasonUnusableAddress:
		return "unusable address"
	case ReasonBadShaping:
		return "unusable shaping"
	case ReasonRefused:
		return "refused by the transport"
	case ReasonNoEndpoint:
		return "no usable endpoint"
	case ReasonMTUTooSmall:
		return "MTU too small"
	case ReasonNotAdjacent:
		return "not an adjacent node"
	case ReasonNoNextHop:
		return "no next hop"
	case ReasonNoPath:
		return "no usable path"
	case ReasonZeroKey:
		return "zero WireGuard key"
	case ReasonOwnKey:
		return "the node's own WireGuard key"
	case ReasonOwnAddress:
		return "the node's own address"
	case ReasonOutsideOverlay:
		return "address outside the overlay"
	case ReasonNoAddress:
		return "no overlay address carried"
	case ReasonKeyClaimed:
		return "WireGuard key claimed by another peer"
	case ReasonAddressClaimed:
		return "address claimed by another peer"
	case ReasonIngressOff:
		return "ingress off"
	case ReasonNoEgressInterface:
		return "no egress interface to leave by"
	}
	return fmt.Sprintf("Reason(%d)", uint8(r))
}

// Node is the link's or inbound link's peer, the route's destination, or the
// peer.
type Skip struct {
	Node   netmap.NodeID
	What   Item
	Reason Reason
}

func (s Skip) String() string { return fmt.Sprintf("%s %s: %s", s.What, s.Node, s.Reason) }

// SkipDetail is a Skip with the error behind it, which may quote the map
// (endpoint addresses, settings): for the node's local debug log only,
// never for status or telemetry.
type SkipDetail struct {
	Skip
	Err error
}

func (d SkipDetail) Error() string { return fmt.Sprintf("%s: %v", d.Skip, d.Err) }

func (d SkipDetail) Unwrap() error { return d.Err }

func skipOf(node netmap.NodeID, what Item, reason Reason, err error) SkipDetail {
	if err == nil {
		err = fmt.Errorf("%s", reason)
	}
	return SkipDetail{Skip: Skip{Node: node, What: what, Reason: reason}, Err: err}
}

func skips(details []SkipDetail) []Skip {
	out := make([]Skip, 0, len(details))
	for _, d := range details {
		out = append(out, d.Skip)
	}
	return out
}
