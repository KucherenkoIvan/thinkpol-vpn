package netmap

import "github.com/KucherenkoIvan/thinkpol-vpn/linksettings"

// Switches say what a node does. All are off unless the space's admin turns them on.
type Switches struct {
	Ingress bool // other nodes may connect to it
	Relay   bool // it passes on other nodes' traffic
	Egress  bool // internet traffic may leave the space from it
	LAN     bool // it reaches the space's nodes and they reach it
	Tunnel  bool // its own internet traffic goes through the space
}

// LANOrTunnel reports whether somebody uses the space from the node. Only such a node is told
// names.
func (s Switches) LANOrTunnel() bool { return s.LAN || s.Tunnel }

func (s Switches) ingressRelayOrEgress() bool { return s.Ingress || s.Relay || s.Egress }

// Hidden reports whether the node works for others without letting them in: relay or egress on,
// ingress off. Such a node has links only with nodes with ingress, relay or egress on, and
// nobody else learns its address.
func (s Switches) Hidden() bool { return (s.Relay || s.Egress) && !s.Ingress }

// MayLink reports whether a map may have a link between nodes with these switches, whichever of
// them dials.
func MayLink(a, b Switches) bool {
	return (!a.Hidden() || b.ingressRelayOrEgress()) && (!b.Hidden() || a.ingressRelayOrEgress())
}

// WithoutIngress reports whether a node with the switches to may take a link from a node with the
// switches from although its own ingress is off. It is the value for [InboundLink].WithoutIngress.
// It is true where from works for others, and for the transport "p2p" between two nodes that
// somebody uses, as nothing passes there for others.
func WithoutIngress(from, to Switches, transport string) bool {
	return from.ingressRelayOrEgress() || transport == linksettings.P2P && from.LANOrTunnel() && to.LANOrTunnel()
}
