package dataplane

import (
	"net/netip"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type Resolver interface {
	Update(c ResolverConfig)
	// Unanswered: most of the queries it sent out in the last minute got no
	// answer.
	Unanswered() bool
}

type ResolverConfig struct {
	// Empty: the resolver doesn't listen.
	Listen []netip.Addr
	// Clients are the sources that may ask; anyone else is refused.
	Clients []netip.Prefix
	// Zones are the space's zones (netmap.Zones), lowercase without the
	// trailing dot; empty: no overlay names.
	Zones []string
	// Names are the overlay names in every zone, by label, and their addresses.
	Names map[string][]netip.Addr
	// Overlay are the space's overlay networks: their reverse names are
	// answered from Names, never forwarded.
	Overlay []netip.Prefix
	// Route decides where a name outside `.internal` is resolved (the name
	// lowercase, without the trailing dot). Nil: every name direct.
	Route func(name string) NameRoute
	// RouteAddr decides where the reverse name (PTR) of an address outside
	// the overlay is resolved: where the address's packets go. Nil: direct.
	RouteAddr func(netip.Addr) NameRoute
	// SitesChanged: a rule by name is another one than at the last Update, never at the
	// first. The route table has the new ones already, unless it failed.
	SitesChanged bool
}

type NameRouteKind uint8

const (
	// ResolveDirect asks the domestic upstream, around the tunnel.
	ResolveDirect NameRouteKind = iota + 1
	// ResolveTunnel asks the resolver at an exit node, through the tunnel.
	ResolveTunnel
	// ResolveBlock asks no one: the query fails.
	ResolveBlock
)

type NameRoute struct {
	Kind NameRouteKind
	// The exit node's overlay address, for ResolveTunnel.
	Via netip.Addr
	// ByName: a rule for the name itself decided, not the default one.
	ByName bool
}

func (e *Engine) updateDNS() {
	if e.cfg.DNS == nil {
		return
	}
	c := e.dnsConfig()
	if e.nameRules != nil {
		c.SitesChanged = e.toldNames != nil && !slices.Equal(e.nameRules.Rules(), e.toldNames.Rules())
		e.toldNames = e.nameRules
	}
	e.cfg.DNS.Update(c)
}

// dnsConfig follows docs/design/routing.md "DNS is routing". A node knows
// its own name and its WireGuard peers' now, so a peer the map took away is
// gone from DNS with it.
func (e *Engine) dnsConfig() ResolverConfig {
	c := ResolverConfig{Overlay: slices.Clone(e.networks)}
	switch {
	case e.egress && e.cfg.ClosedOff:
		c.Listen, c.Clients = slices.Clone(e.local), slices.Clone(e.networks)
		return c
	case e.cfg.ClosedOff:
		return c
	}
	// The node's own processes reach its own addresses from them; a peer's
	// address is never one of them.
	c.Listen = slices.Clone(e.local)
	for _, a := range e.local {
		c.Clients = append(c.Clients, netip.PrefixFrom(a, a.BitLen()))
	}

	peers := make(map[netmap.NodeID][]netip.Addr)
	for _, d := range e.devices.all() {
		for _, p := range d.peers {
			peers[p.ID] = slices.Clone(p.Addresses)
		}
	}
	if netmap.CheckLabel(e.spaceName) == nil {
		c.Zones, c.Names = netmap.Zones(e.spaceName), e.zoneNames(peers)
	}
	c.Route, c.RouteAddr = e.nameRoutes(peers)
	return c
}

// A name two nodes claim names neither.
func (e *Engine) zoneNames(peers map[netmap.NodeID][]netip.Addr) map[string][]netip.Addr {
	names := make(map[string][]netip.Addr)
	claims := make(map[string]int)
	add := func(name string, addrs []netip.Addr) {
		if netmap.CheckLabel(name) != nil || len(addrs) == 0 {
			return
		}
		claims[name]++
		names[name] = addrs
	}
	add(e.ownName, slices.Clone(e.local))
	for id, addrs := range peers {
		add(e.peerNames[id], addrs)
	}
	for name, n := range claims {
		if n > 1 {
			delete(names, name)
		}
	}
	return names
}

// nameRoutes send a chain's names to the resolver at its exit's overlay
// address.
func (e *Engine) nameRoutes(peers map[netmap.NodeID][]netip.Addr) (byName func(string) NameRoute, byAddr func(netip.Addr) NameRoute) {
	names := e.nameRules
	via := make(map[string]netip.Addr, len(e.chainExit))
	for chain, exit := range e.chainExit {
		if addrs := peers[exit]; len(addrs) > 0 {
			via[chain] = addrs[0]
		}
	}
	route := func(a netmap.Action) NameRoute {
		switch a.Kind {
		case netmap.ActionDirect:
			return NameRoute{Kind: ResolveDirect}
		case netmap.ActionChain:
			if v, ok := via[a.Chain]; ok {
				return NameRoute{Kind: ResolveTunnel, Via: v}
			}
		}
		return NameRoute{Kind: ResolveBlock}
	}
	byName = func(name string) NameRoute {
		if names == nil {
			return NameRoute{Kind: ResolveBlock}
		}
		action, byRule := names.Lookup(name)
		r := route(action)
		r.ByName = byRule
		return r
	}
	table := e.ruleTable
	byAddr = func(a netip.Addr) NameRoute {
		if table == nil {
			return NameRoute{Kind: ResolveBlock}
		}
		action, ok := table.Lookup(a)
		if !ok {
			return NameRoute{Kind: ResolveBlock}
		}
		return route(action)
	}
	return byName, byAddr
}
