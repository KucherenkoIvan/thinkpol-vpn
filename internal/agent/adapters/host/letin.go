package host

import (
	"net/netip"
	"reflect"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// mayEnter: with LAN on the space's devices reach every program, and always what hands out
// the space's maps.
func mayEnter(tun string, s netmap.Section) firewall.MayEnter {
	from := slices.DeleteFunc([]netip.Prefix{s.Node.IPv4Network, s.Node.IPv6Network}, func(p netip.Prefix) bool { return !p.IsValid() })
	if s.Node.LAN {
		return firewall.MayEnter{TUN: tun, From: from}
	}
	return firewall.MayEnter{TUN: tun, From: from, Port: blobs.Port}
}

func (n *Network) letSpaceIn(s netmap.Section) {
	if n.inWorker() || n.o.Device.LetIn == nil {
		return
	}
	e := mayEnter(n.tun, s)
	if n.letIn != nil && reflect.DeepEqual(*n.letIn, e) {
		return // replacing the rule may cut open connections
	}
	if err := n.o.Device.LetIn(&e); err != nil {
		n.letIn, n.retryAt = nil, time.Now().Add(n.o.RetryAfter)
		n.o.Log.Warn("the machine's own firewall may keep the space's devices out, retrying", "in", n.o.RetryAfter, "err", err)
		return
	}
	n.letIn = &e
	n.o.Log.Info("the machine's own firewall lets the space's devices in", "to_every_program", e.Port == 0)
}
