package firewall

import "net/netip"

// MayEnter is who may start a connection to this machine through the tunnel: From's
// addresses, to thinkpol's own TCP Port or, if that is zero, to every program.
type MayEnter struct {
	TUN  string
	From []netip.Prefix
	Port uint16
}
