package agent

import (
	"cmp"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Allowed is what the node's own config.json lists, the most a map can have it
// use. The zero value allows nothing.
type Allowed struct {
	Transports []string `json:"transports"`
	Ingress    bool     `json:"ingress"`
	Relay      bool     `json:"relay"`
	Egress     bool     `json:"egress"`
}

// Rejected is something the map asks of the node that its config.json doesn't
// allow. What names no public address.
type Rejected struct {
	What string
	Why  Problem
}

// narrow is s with only what a allows, and what it rejected of it. Everything that
// runs a section gets it from here, so nothing further down checks a.
func (a Allowed) narrow(s netmap.Section) (netmap.Section, []Rejected) {
	var out []Rejected
	leave := func(why Problem, what string) {
		if l := (Rejected{What: what, Why: why}); !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	role := func(name string, asked *bool, allowed bool) {
		if *asked && !allowed {
			*asked = false
			leave(ProblemRoleNotAllowed, name)
		}
	}
	role("ingress", &s.Node.AllowIngress, a.Ingress)
	role("relay", &s.Node.AllowRelay, a.Relay)
	role("egress", &s.Node.AllowEgress, a.Egress)
	if !s.Node.AllowRelay {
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
			leave(ProblemTransportNotAllowed, "link to "+cmp.Or(names[l.Peer], l.Peer.String())+" over "+e.Transport)
			return true
		})
	}
	built := buildTransports()
	s.Inbound = slices.DeleteFunc(slices.Clone(s.Inbound), func(in netmap.InboundLink) bool {
		t, _ := built.Get(in.Transport)
		if _, alone := t.(transport.SelfListening); !alone || slices.Contains(a.Transports, in.Transport) {
			return false // the others need a listener
		}
		leave(ProblemTransportNotAllowed, "links in over "+in.Transport)
		return true
	})
	s.Node.Listeners = slices.DeleteFunc(slices.Clone(s.Node.Listeners), func(l netmap.Listener) bool {
		if slices.Contains(a.Transports, l.Transport) {
			return false
		}
		leave(ProblemTransportNotAllowed, l.Transport+" listener")
		return true
	})
	return s, out
}

// modeMismatch: a device never runs a server's section (PRD A4), nor a server a
// device's. Kind 0 is a node the map has no section for.
func modeMismatch(mode Mode, kind netmap.NodeKind) bool {
	return mode == ModeDevice && kind == netmap.NodeServer || mode == ModeServer && kind == netmap.NodeDevice
}
