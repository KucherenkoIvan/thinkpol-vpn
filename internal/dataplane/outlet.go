package dataplane

import (
	"net/netip"
	"slices"
)

// Outlet opens what peers send to the internet, on a machine whose own network stack may not
// forward it because somebody works there.
type Outlet interface {
	// Update with the zero config ends it, and returns once it is over.
	Update(OutletConfig)
	// Send takes packets as a TUN's Write does. It never waits: what there is no room for is
	// dropped.
	Send(bufs [][]byte, offset int)
}

type OutletConfig struct {
	// Addresses are the node's own in the overlay, where the exit's resolver answers. Empty:
	// the node is no exit.
	Addresses []netip.Addr
	Networks  []netip.Prefix // the overlay's
	Peers     [][]netip.Addr
	MTU       int
	// Answer takes each packet that comes back, and waits for room.
	Answer func(packet []byte) `json:"-"`
}

func (e *Engine) updateOutlet() {
	if e.cfg.Outlet == nil {
		return
	}
	var c OutletConfig
	if e.exit && e.egress { // an Apply that failed may have left the first
		c = OutletConfig{Addresses: slices.Clone(e.local), Networks: slices.Clone(e.networks), MTU: e.mtu, Answer: e.router.Answer}
		for _, d := range e.devices.all() {
			for _, p := range d.peers {
				c.Peers = append(c.Peers, slices.Clone(p.Addresses))
			}
		}
	}
	e.cfg.Outlet.Update(c)
}
