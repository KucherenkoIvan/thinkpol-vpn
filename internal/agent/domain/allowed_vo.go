package domain

import (
	"cmp"
	"maps"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Allowed is what the node's own config.json lists, the most a map can have it
// use. The zero value allows nothing.
type Allowed struct {
	Transports []string
	Ingress    bool
	Relay      bool
	Egress     bool
}

// Narrow is s with only what a allows, and what it rejected of it. Everything that
// runs a section gets it from here, so nothing further down checks a. selfListening
// says of a transport's name that its links come in without a listener.
func (a Allowed) Narrow(s netmap.Section, selfListening func(transport string) bool) (netmap.Section, []Rejected) {
	var out []Rejected
	leave := func(why Reason, what string) {
		if l := (Rejected{What: what, Why: why}); !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	turn := func(name string, asked *bool, allowed bool) {
		if *asked && !allowed {
			*asked = false
			leave(SwitchNotAllowed, name)
		}
	}
	// The neighbors it talks to link to it by p2p without ingress too: with relay left on
	// it would pass their traffic on.
	refused := s.Node.LANOrTunnel() && s.Node.Ingress && !a.Ingress
	turn("ingress", &s.Node.Ingress, a.Ingress)
	turn("relay", &s.Node.Relay, a.Relay && !refused)
	turn("egress", &s.Node.Egress, a.Egress)
	if !s.Node.Relay {
		s.Routes = nil
	}

	names := map[netmap.NodeID]string{}
	for _, p := range s.Peers {
		names[p.ID] = p.Name
	}
	s.Links = slices.Clone(s.Links)
	for i, l := range s.Links {
		s.Links[i].Endpoints = slices.DeleteFunc(slices.Clone(l.Endpoints), func(e netmap.Endpoint) bool {
			if slices.Contains(a.Transports, e.Transport) {
				return false
			}
			leave(TransportNotAllowed, "link to "+cmp.Or(names[l.Peer], l.Peer.String())+" over "+e.Transport)
			return true
		})
	}
	s.Inbound = slices.DeleteFunc(slices.Clone(s.Inbound), func(in netmap.InboundLink) bool {
		if !selfListening(in.Transport) || slices.Contains(a.Transports, in.Transport) {
			return false // the others need a listener
		}
		leave(TransportNotAllowed, "links in over "+in.Transport)
		return true
	})
	s.Node.Listeners = slices.DeleteFunc(slices.Clone(s.Node.Listeners), func(l netmap.Listener) bool {
		if slices.Contains(a.Transports, l.Transport) {
			return false
		}
		leave(TransportNotAllowed, l.Transport+" listener")
		return true
	})
	var unusable []string
	s.Node.Defaults, unusable = s.Node.Defaults.Usable()
	for _, key := range unusable {
		leave(DefaultNotUsable, key)
	}
	for _, name := range slices.Sorted(maps.Keys(s.Node.Defaults.Links)) {
		if !slices.Contains(a.Transports, name) {
			delete(s.Node.Defaults.Links, name) // Usable's own
			leave(TransportNotAllowed, "transports."+name)
		}
	}
	return s, out
}
