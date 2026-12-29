package host

import (
	"net"
	"net/netip"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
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
