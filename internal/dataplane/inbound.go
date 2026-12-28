package dataplane

import (
	"fmt"
	"math"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type InboundConfig struct {
	// Links are keyed by transport name.
	Links map[string][]transport.PeerLink
	// LinkMTU is by transport name, then peer; only links that set one.
	LinkMTU map[string]map[transport.NodeID]int
	Skipped []SkipDetail
}

// InboundFrom stamps every link with space: the space whose map it came from,
// never anything the map says. With ingress off only links that need none are
// accepted, so another's credential is unauthenticated there and gets the
// camouflage.
func InboundFrom(s netmap.Section, reg *transport.Registry, space transport.SpaceID) InboundConfig {
	c := InboundConfig{Links: make(map[string][]transport.PeerLink)}
	for _, in := range s.Inbound {
		if !s.Node.AcceptsInbound(in) {
			c.Skipped = append(c.Skipped, skipOf(in.Peer, ItemInbound, ReasonIngressOff, fmt.Errorf("over %q", in.Transport)))
			continue
		}
		pl, reason, err := peerLink(in, reg, space, s.Node.ID)
		if err != nil {
			c.Skipped = append(c.Skipped, skipOf(in.Peer, ItemInbound, reason, fmt.Errorf("over %q: %w", in.Transport, err)))
			continue
		}
		c.Links[in.Transport] = append(c.Links[in.Transport], pl)
		if p := in.Previous; p != nil {
			prev := pl
			prev.Verifier, prev.Until = p.Credential, p.Until
			c.Links[in.Transport] = append(c.Links[in.Transport], prev)
		}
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

func (c *InboundConfig) addPlaces(s netmap.Section, reg *transport.Registry, space transport.SpaceID) {
	for _, p := range s.Places {
		if !s.Node.Ingress {
			c.Skipped = append(c.Skipped, skipOf(p.Node, ItemInbound, ReasonIngressOff, fmt.Errorf("a place over %q", p.Transport)))
			continue
		}
		pl, reason, err := peerLink(netmap.InboundLink{
			Peer: p.Node, Transport: p.Transport, Credential: p.Credential, Settings: p.Settings, Shaping: p.Shaping,
		}, reg, space, s.Node.ID)
		if err != nil {
			c.Skipped = append(c.Skipped, skipOf(p.Node, ItemInbound, reason, fmt.Errorf("a place over %q: %w", p.Transport, err)))
			continue
		}
		pl.Peer.Place, pl.Until = true, p.Until
		c.Links[p.Transport] = append(c.Links[p.Transport], pl)
	}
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

// AcceptedInbound is the one source of every inbound table: the engine serves
// it, and a server's gate authenticates against
// each space's, so the two can't disagree, but on a place that is over: what comes by its
// secret still passes the gate, and the engine drops it.
func AcceptedInbound(s netmap.Section, reg *transport.Registry, space transport.SpaceID) (InboundConfig, LinkBudgets) {
	in := InboundFrom(s, reg, space)
	b := newLinkBudgets(reg)
	b.max = int(min(s.Node.MaxOverlayMTU, math.MaxInt32))
	b.budgetAndDropTooSmall(nil, &in)
	in.addPlaces(s, reg, space) // no overlay traffic, so no budget
	return in, b
}
