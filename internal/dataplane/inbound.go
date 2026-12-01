package dataplane

import (
	"fmt"
	"math"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// InboundConfig is what a node's listeners take from its section: the
// links each transport's listeners accept.
type InboundConfig struct {
	// Links are keyed by transport name.
	Links map[string][]transport.PeerLink
	// LinkMTU is the map's network MTU of the links that set one, by
	// transport name, then peer.
	LinkMTU map[string]map[transport.NodeID]int
	// Skipped says what was left out of the section, and why.
	Skipped []SkipDetail
}

// InboundFrom converts a node's inbound links for its listeners, stamping
// every link with space: the space whose map it came from, never anything
// the map says. It skips links the node's settings don't accept (on a
// server with ingress off, anything but another server's, so a device's
// credential is unauthenticated there and gets the camouflage), links from
// no node or from the node itself, of unknown transports, with shaping that
// doesn't decode, and those the transport refuses.
func InboundFrom(s netmap.Section, reg *transport.Registry, space transport.SpaceID) InboundConfig {
	c := InboundConfig{Links: make(map[string][]transport.PeerLink)}
	for _, in := range s.Inbound {
		if !s.Node.AcceptsInbound(in) {
			c.Skipped = append(c.Skipped, skipOf(in.Peer, ItemInbound, ReasonIngressOff, fmt.Errorf("from a %v over %q", in.PeerKind, in.Transport)))
			continue
		}
		pl, reason, err := peerLink(in, reg, space, s.Node.ID)
		if err != nil {
			c.Skipped = append(c.Skipped, skipOf(in.Peer, ItemInbound, reason, fmt.Errorf("over %q: %w", in.Transport, err)))
			continue
		}
		c.Links[in.Transport] = append(c.Links[in.Transport], pl)
		if in.LinkMTU > 0 {
			if c.LinkMTU == nil {
				c.LinkMTU = make(map[string]map[transport.NodeID]int)
			}
			if c.LinkMTU[in.Transport] == nil {
				c.LinkMTU[in.Transport] = make(map[transport.NodeID]int)
			}
			c.LinkMTU[in.Transport][pl.Peer.Node] = int(min(in.LinkMTU, math.MaxInt32))
		}
	}
	return c
}

func peerLink(in netmap.InboundLink, reg *transport.Registry, space transport.SpaceID, self netmap.NodeID) (transport.PeerLink, Reason, error) {
	if in.Peer.IsZero() || in.Peer == self {
		return transport.PeerLink{}, ReasonNotANode, fmt.Errorf("not an adjacent node")
	}
	tr, ok := reg.Get(in.Transport)
	if !ok {
		return transport.PeerLink{}, ReasonUnknownTransport, fmt.Errorf("unknown transport")
	}
	shaping, err := transport.ParseShaping(in.Shaping)
	if err != nil {
		return transport.PeerLink{}, ReasonBadShaping, fmt.Errorf("shaping: %w", err)
	}
	pl := transport.PeerLink{
		Peer:     transport.Identity{Space: space, Node: transport.NodeID(in.Peer)},
		Verifier: in.Credential,
		Settings: in.Settings,
		Shaping:  shaping,
	}
	if err := tr.CheckInbound(pl); err != nil {
		return transport.PeerLink{}, ReasonRefused, err
	}
	return pl, 0, nil
}

// AcceptedInbound is the one source of every inbound table: what a node's
// listeners accept, per transport, for space. The engine serves it, and a
// server's supervisor authenticates its shared listeners against each
// space's AcceptedInbound, so the two can't disagree. It is InboundFrom
// (which applies the node's ingress setting) less the links too small for
// the overlay (LinkBudgets' rule, linkMTU the node's own setting, 0 for
// none), with the budgets of the links kept.
func AcceptedInbound(s netmap.Section, reg *transport.Registry, space transport.SpaceID, linkMTU int) (InboundConfig, LinkBudgets) {
	in := InboundFrom(s, reg, space)
	b := newLinkBudgets(reg, linkMTU)
	b.budgetAndDropTooSmall(nil, &in)
	return in, b
}
