package netmap

import (
	"errors"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

// Switches are all there is to say about what a node does
// (docs/design/nodes.md); all are off unless the space's admin says so.
type Switches struct {
	Ingress bool // other nodes may connect to it
	Relay   bool // it passes on other nodes' traffic
	Egress  bool // internet traffic may leave the space from it
	LAN     bool // it reaches the space's nodes and they reach it
	Tunnel  bool // its own internet traffic goes through the space
}

// LANOrTunnel: such a node learns names, and doesn't run closed off yet.
func (s Switches) LANOrTunnel() bool { return s.LAN || s.Tunnel }

func (s Switches) ingressRelayOrEgress() bool { return s.Ingress || s.Relay || s.Egress }

// CanRun refuses what no node runs together yet (docs/design/nodes.md, "What can't run
// yet"), and what thinkpol-admin's page doesn't set up yet, which asks with publicPort for
// a machine that listens where anyone may connect.
func (s Switches) CanRun(publicPort bool) error {
	switch {
	case s.LANOrTunnel() && s.Egress:
		return errors.New("egress needs a node that runs closed off, so without LAN and tunnel")
	case s.LANOrTunnel() && publicPort:
		return errors.New("LAN or tunnel beside a public port is for the space's spec to say, for now")
	}
	return nil
}

// Hidden nodes are linked only with nodes with ingress, relay or egress on, whichever
// of them dials, and nobody else learns their address.
func (s Switches) Hidden() bool { return (s.Relay || s.Egress) && !s.Ingress }

func MayLink(a, b Switches) bool {
	return (!a.Hidden() || b.ingressRelayOrEgress()) && (!b.Hidden() || a.ingressRelayOrEgress())
}

// WithoutIngress is what the inbound link of a node with the switches to says of one
// from a node with the switches from: that it needs no ingress there. Through a p2p
// link between two nodes that talk to each other nothing passes for others.
func WithoutIngress(from, to Switches, transport string) bool {
	return from.ingressRelayOrEgress() || transport == linksettings.P2P && from.LANOrTunnel() && to.LANOrTunnel()
}
