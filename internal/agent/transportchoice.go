package agent

import (
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// TransportChoice is what a device's member wants of its links to one entry node. The
// zero one is automatic: the space's order.
type TransportChoice struct {
	Off bool
	// Order has the only transports that are tried.
	Order []string
}

type transportChoices map[netmap.NodeID]TransportChoice

// entryLinks are the links of s to entry nodes. Those to other members' nodes, which may
// sleep, are not the member's to pick.
func entryLinks(s netmap.Section) []netmap.Link {
	asleep := sleepers(s)
	return slices.DeleteFunc(slices.Clone(s.Links), func(l netmap.Link) bool { return slices.Contains(asleep, path.NodeID(l.Peer)) })
}

// inForce are the choices for the entry nodes of s, less what would leave nothing to dial:
// an order none of whose transports s has, and Off when that is every entry node.
func (c transportChoices) inForce(s netmap.Section) transportChoices {
	out, on := transportChoices{}, false
	for _, l := range entryLinks(s) {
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

// dialed is s as the member wants it dialed. An entry node that is off isn't in its links
// or paths. A peer without another path stays: its addresses are the space's, and what
// is sent there is dropped.
func (c transportChoices) dialed(s netmap.Section) netmap.Section {
	c = c.inForce(s)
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
