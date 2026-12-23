//go:build darwin || windows

package routetable

import (
	"fmt"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// physicalInterface is a variable so tests can swap it.
var physicalInterface = netcfg.DefaultInterface

// SocketControl binds a socket to the interface of its family's default route,
// looked up as the socket opens, so it never routes into the TUN. With no
// default route the socket fails to open rather than loop through the tunnel.
// A bound socket reaches only destinations whose own route is on that
// interface: the primary interface has no scoped default route, so for one the
// split routes send into the utun the kernel answers EHOSTUNREACH. Windows looks
// up a bound socket's routes on its interface alone, default route included.
func SocketControl() func(network, address string, c syscall.RawConn) error {
	return ifbind.Control(func(ipv6 bool) (ifbind.Interface, error) {
		f := netcfg.IPv4
		if ipv6 {
			f = netcfg.IPv6
		}
		name, index, err := physicalInterface(f)
		if err != nil {
			return ifbind.Interface{}, fmt.Errorf("routetable: binding a socket to the physical interface: %w", err)
		}
		return ifbind.Interface{Name: name, Index: index}, nil
	})
}
