package firewall

import (
	"net/netip"
	"slices"
)

// Reach is what a user that listens for strangers has to do with the network. It may send
// answers to what came in, and what is here; no more.
type Reach struct {
	// Sites it may connect to by TCP.
	Sites []netip.AddrPort
	// UDP and TCP are where it listens. From a UDP port it may send first: conntrack
	// forgets a link that is idle for some minutes.
	UDP, TCP []netip.AddrPort
}

func (r Reach) Equal(o Reach) bool {
	return slices.Equal(r.Sites, o.Sites) && slices.Equal(r.UDP, o.UDP) && slices.Equal(r.TCP, o.TCP)
}

// Confined is a user of a device that is confined to its Reach (PassUsers), by the physical
// network alone: the TUN neither takes what it sends nor brings its listeners anything.
type Confined struct {
	User uint32
	Reach
	TUN string
	// AroundTunnel: the TUN takes the device's own traffic, and what answers the user
	// comes in by another interface.
	AroundTunnel bool
}
