package host

import (
	"net"
	"net/netip"
	"slices"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

// Reaches is whether there is a route to an address for a socket that control has made one
// outside the tunnel. Nothing is sent.
func Reaches(control func(network, address string, c syscall.RawConn) error) func(netip.Addr) bool {
	return func(a netip.Addr) bool {
		c, err := (&net.Dialer{Control: control}).Dial("udp", netip.AddrPortFrom(a, dns.Port).String())
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}
}

// SitesTaken is whether one of a computer's addresses is of a network inside the sites' ranges
// that isn't the direct sites' own.
func SitesTaken(addrs []net.Addr) bool {
	return slices.ContainsFunc(addrs, func(a net.Addr) bool {
		p, err := netip.ParsePrefix(a.String())
		return err == nil && p != sites.OwnAddress() && slices.ContainsFunc(dns.SiteRanges(), p.Overlaps)
	})
}
