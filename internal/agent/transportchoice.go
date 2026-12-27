package agent

import (
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// TransportChoice is what a device's member wants of its links to one relay. The
// zero one is automatic: the space's order.
type TransportChoice struct {
	Off bool
	// Order has the only transports that are tried.
	Order []string
}

type transportChoices map[netmap.NodeID]TransportChoice

// inForce are the choices for the relays of s, less what would leave nothing to dial:
// an order none of whose transports s has, and Off when that is every relay.
func (c transportChoices) inForce(s netmap.Section) transportChoices {
	out, on := transportChoices{}, false
	for _, l := range s.Links {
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

// dialed is s as the member wants it dialed. A relay that is off isn't in its links
// or paths, nor is a peer that has no other path.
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
	var peers []netmap.Peer
	for _, p := range s.Peers {
		if slices.ContainsFunc(p.Paths, off) {
			if p.Paths = slices.DeleteFunc(slices.Clone(p.Paths), off); len(p.Paths) == 0 {
				continue
			}
		}
		peers = append(peers, p)
	}
	s.Links, s.Peers = links, peers
	return s
}
