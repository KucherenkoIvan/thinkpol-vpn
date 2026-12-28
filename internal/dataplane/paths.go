package dataplane

import (
	"cmp"
	"fmt"
	"math"
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type PathConfig struct {
	Table path.Table
	Peers []path.Peer
	// LinkMTU is the map's, by adjacent node, then by endpoint in Table's order
	// (0: none); nil for a link with none set.
	LinkMTU map[path.NodeID][]int
	Skipped []SkipDetail
}

// linkOptions are given, for every transport, with its own default timing.
func linkOptions(reg *transport.Registry, given map[string]path.LinkOptions) map[string]path.LinkOptions {
	all := map[string]path.LinkOptions{}
	for _, name := range reg.Names() {
		o := given[name]
		t, _ := reg.Get(name)
		o.DefaultTiming = t.DefaultTiming
		all[name] = o
	}
	return all
}

// PathConfigFrom skips what only the map builder rules out: the map's reader
// checks only that a section is well formed. A peer whose first hops are all
// skipped stays, with none: its packets are dropped until a map gives it a
// path. egressInterface is EngineConfig.EgressInterface.
func PathConfigFrom(s netmap.Section, reg *transport.Registry, egressInterface bool) PathConfig {
	b := pathConfigBuilder{self: s.Node.ID, egressInterface: egressInterface, adjacent: make(map[netmap.NodeID]bool)}
	for _, in := range s.Inbound {
		if s.Node.AcceptsInbound(in) {
			b.adjacent[in.Peer] = true
		}
	}
	b.links(s, reg)
	b.routes(s.Routes)
	b.peers(s.Peers)
	return b.c
}

// adjacent are the nodes dialed, or allowed to connect.
type pathConfigBuilder struct {
	c               PathConfig
	self            netmap.NodeID
	egressInterface bool
	adjacent        map[netmap.NodeID]bool
}

func (b *pathConfigBuilder) skip(node netmap.NodeID, what Item, reason Reason, err error) {
	b.c.Skipped = append(b.c.Skipped, skipOf(node, what, reason, err))
}

func (b *pathConfigBuilder) links(s netmap.Section, reg *transport.Registry) {
	for _, l := range s.Links {
		if l.Peer.IsZero() || l.Peer == b.self {
			b.skip(l.Peer, ItemLink, ReasonNotANode, nil)
			continue
		}
		link := path.Link{Node: path.NodeID(l.Peer)}
		var mtus []int
		set := false
		for i, e := range l.Endpoints {
			ep, reason, err := pathEndpoint(e, reg, b.egressInterface)
			if err != nil {
				b.skip(l.Peer, ItemEndpoint, reason, fmt.Errorf("endpoint %d: %w", i, err))
				continue
			}
			link.Endpoints = append(link.Endpoints, ep)
			mtus = append(mtus, int(min(e.LinkMTU, math.MaxInt32)))
			set = set || e.LinkMTU > 0
		}
		if len(link.Endpoints) == 0 {
			b.skip(l.Peer, ItemLink, ReasonNoEndpoint, nil)
			continue
		}
		if set {
			if b.c.LinkMTU == nil {
				b.c.LinkMTU = make(map[path.NodeID][]int)
			}
			b.c.LinkMTU[link.Node] = mtus
		}
		b.adjacent[l.Peer] = true
		b.c.Table.Links = append(b.c.Table.Links, link)
	}
}

// suspends: what the map says of the link itself goes first, then what its two ends do.
// Two nodes that others get through keep their link; one that sleeps is none, as far as
// this node knows.
func suspends(s netmap.Section, l netmap.Link, idle, closedOff bool) bool {
	sleeps := slices.ContainsFunc(s.Peers, func(p netmap.Peer) bool { return p.ID == l.Peer && p.Sleeps })
	through := closedOff || s.Node.Ingress || s.Node.Relay || s.Node.Egress
	return *cmp.Or(l.Suspend, new(sleeps || idle)) && (sleeps || !through)
}

func (b *pathConfigBuilder) hops(of netmap.NodeID, ids []netmap.NodeID) []path.NodeID {
	var out []path.NodeID
	for _, h := range ids {
		if h == b.self || !b.adjacent[h] {
			b.skip(of, ItemHop, ReasonNotAdjacent, fmt.Errorf("hop %s", h))
			continue
		}
		out = append(out, path.NodeID(h))
	}
	return out
}

func (b *pathConfigBuilder) routes(routes []netmap.Route) {
	for _, r := range routes {
		if r.Destination.IsZero() || r.Destination == b.self {
			b.skip(r.Destination, ItemRoute, ReasonNotANode, nil)
			continue
		}
		next := b.hops(r.Destination, r.NextHops)
		if len(next) == 0 {
			b.skip(r.Destination, ItemRoute, ReasonNoNextHop, nil)
			continue
		}
		b.c.Table.Routes = append(b.c.Table.Routes, path.Route{Destination: path.NodeID(r.Destination), NextHops: next, Follow: r.Follow})
	}
}

func (b *pathConfigBuilder) peers(peers []netmap.Peer) {
	for _, p := range peers {
		if p.ID.IsZero() || p.ID == b.self {
			b.skip(p.ID, ItemPeer, ReasonNotANode, nil)
			continue
		}
		first := make([]netmap.NodeID, 0, len(p.Paths))
		for _, pp := range p.Paths {
			first = append(first, pp.FirstHop)
		}
		peer := path.Peer{ID: path.NodeID(p.ID), FirstHops: b.hops(p.ID, first), Fastest: p.Fastest, Follow: p.Follow}
		if len(p.Paths) > 0 && len(peer.FirstHops) == 0 {
			b.skip(p.ID, ItemPeer, ReasonNoPath, nil)
		}
		b.c.Peers = append(b.c.Peers, peer)
	}
}

func pathEndpoint(e netmap.Endpoint, reg *transport.Registry, egressInterface bool) (path.Endpoint, Reason, error) {
	tr, ok := reg.Get(e.Transport)
	if !ok {
		return path.Endpoint{}, ReasonUnknownTransport, fmt.Errorf("unknown transport %q", e.Transport)
	}
	if _, program := tr.(transport.SelfRouted); e.ByEgressInterface && (program || !egressInterface) {
		return path.Endpoint{}, ReasonNoEgressInterface, fmt.Errorf("%s by the egress interface", e.Transport)
	}
	// With no address at all, the transport's own check decides.
	if a := e.Address; a != (netip.AddrPort{}) && (!a.IsValid() || a.Port() == 0 || a.Addr().IsUnspecified()) {
		return path.Endpoint{}, ReasonUnusableAddress, fmt.Errorf("unusable address %q", e.Address)
	}
	shaping, err := transport.ParseShaping(e.Shaping)
	if err != nil {
		return path.Endpoint{}, ReasonBadShaping, fmt.Errorf("shaping: %w", err)
	}
	ep := path.Endpoint{
		Transport: e.Transport,
		Dialer:    tr.Dialer(),
		Address:   netmap.AddrPortString(e.Address),
		Config:    transport.DialConfig{Credential: e.Credential, Settings: e.Settings, Shaping: shaping},

		ByEgressInterface: e.ByEgressInterface,
	}
	if err := tr.CheckEndpoint(ep.Address, ep.Config); err != nil {
		return path.Endpoint{}, ReasonRefused, err
	}
	if p := e.Previous; p != nil {
		ep.Previous = transport.DialConfig{Credential: p.Credential, Settings: p.Settings, Shaping: shaping}
		ep.PreviousUntil = p.Until
	}
	return ep, 0, nil
}
