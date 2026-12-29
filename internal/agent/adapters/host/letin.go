package host

import (
	"net/netip"
	"reflect"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// mayEnter: with LAN on the space's nodes reach every program, and always what hands out
// the space's maps.
func mayEnter(tun string, s netmap.Section) firewall.MayEnter {
	from := []netip.Prefix{s.Node.IPv4Network, s.Node.IPv6Network}
	if s.Node.LAN {
		return firewall.MayEnter{TUN: tun, From: from}
	}
	return firewall.MayEnter{TUN: tun, From: from, Port: blobs.Port}
}

// LetIn also replaces what a map before s had the firewall let in.
func (n *Network) LetIn(s netmap.Section) {
	if n.inWorker() || n.o.Device.LetIn == nil {
		return
	}
	e := mayEnter(n.tun, s)
	if n.letIn != nil && reflect.DeepEqual(*n.letIn, e) {
		return // replacing the rule may cut open connections
	}
	if err := n.o.Device.LetIn(&e); err != nil {
		n.letIn, n.retryAt = nil, time.Now().Add(n.o.RetryAfter)
		n.o.Log.Warn("changing the rule for the space's nodes in the machine's own firewall failed, retrying", "in", n.o.RetryAfter, "err", err)
		return
	}
	n.letIn = &e
	n.o.Log.Info("the machine's own firewall lets the space's nodes in", "to_every_program", e.Port == 0)
}
