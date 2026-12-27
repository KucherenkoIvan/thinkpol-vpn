package domain

import (
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// TransportChoice is what a device's member wants of its links to one entry node. The
// zero one is automatic: the space's order.
type TransportChoice struct {
	Off bool
	// Order has the only transports that are tried.
	Order []string
}

type TransportChoices map[netmap.NodeID]TransportChoice

// EntryLinks are the links of s to entry nodes. Those to other members' nodes, which may
// sleep, are not the member's to pick.
func EntryLinks(s netmap.Section) []netmap.Link {
	return slices.DeleteFunc(slices.Clone(s.Links), func(l netmap.Link) bool {
		return slices.ContainsFunc(s.Peers, func(p netmap.Peer) bool { return p.ID == l.Peer && p.Sleeps })
	})
}

// PickTransports is what c becomes when the links to the entry node are to be dialed by
// choice. last says that choice turns off the only entry node that is on: that is a
// Disconnect, and no choice.
func (c TransportChoices) PickTransports(s netmap.Section, entry netmap.NodeID, choice TransportChoice) (change Choices, last bool, err error) {
	links := EntryLinks(s)
	i := slices.IndexFunc(links, func(l netmap.Link) bool { return l.Peer == entry })
	if i < 0 {
		return Choices{}, false, ErrUnknownNode
	}
	if choice.Off {
		choice.Order = nil
	}
	picked := TransportChoice{Off: choice.Off}
	for _, name := range choice.Order {
		e := slices.IndexFunc(links[i].Endpoints, func(e netmap.Endpoint) bool { return e.Transport == name })
		switch {
		case e < 0:
			return Choices{}, false, ErrUnknownTransport
		case links[i].Endpoints[e].FallbackOnly:
			return Choices{}, false, ErrFallbackOnly
		case !slices.Contains(picked.Order, name):
			picked.Order = append(picked.Order, name)
		}
	}
	inForce, otherOn := c.InForce(s), false
	change.Transports = TransportChoices{}
	for _, l := range links {
		off := inForce[l.Peer].Off
		otherOn = otherOn || l.Peer != entry && !off && len(l.Endpoints) > 0
		if c[l.Peer].Off && !off {
			change.Transports[l.Peer] = TransportChoice{} // it would be in force again, now that another is on
		}
	}
	change.Transports[entry] = picked
	return change, choice.Off && !otherOn, nil
}

// InForce are the choices for the entry nodes of s, less what would leave nothing to dial:
// an order none of whose transports s has, and Off when that is every entry node.
func (c TransportChoices) InForce(s netmap.Section) TransportChoices {
	out, on := TransportChoices{}, false
	for _, l := range EntryLinks(s) {
		choice := c[l.Peer]
		choice.Order = slices.DeleteFunc(slices.Clone(choice.Order), func(name string) bool { return len(regular(l, name)) == 0 })
		out[l.Peer] = choice
		on = on || !choice.Off && len(l.Endpoints) > 0
	}
	if !on {
		return nil
	}
	return out
}

// regular are the endpoints of l that a member may pick by their transport's name.
func regular(l netmap.Link, name string) (out []netmap.Endpoint) {
	for _, e := range l.Endpoints {
		if e.Transport == name && !e.FallbackOnly {
			out = append(out, e)
		}
	}
	return out
}

// Dialed is s as the member wants it dialed. An entry node that is off isn't in its links
// or paths. A peer without another path stays: its addresses are the space's, and what
// is sent there is dropped.
func (c TransportChoices) Dialed(s netmap.Section) netmap.Section {
	c = c.InForce(s)
	var links []netmap.Link
	for _, l := range s.Links {
		choice := c[l.Peer]
		if choice.Off {
			continue
		}
		if len(choice.Order) > 0 {
			var picked []netmap.Endpoint
			for _, name := range choice.Order {
				picked = append(picked, regular(l, name)...)
			}
			l.Endpoints = picked
		}
		links = append(links, l)
	}
	off := func(p netmap.Path) bool { return c[p.FirstHop].Off }
	s.Links, s.Peers = links, slices.Clone(s.Peers)
	for i, p := range s.Peers {
		s.Peers[i].Paths = slices.DeleteFunc(slices.Clone(p.Paths), off)
	}
	return s
}
