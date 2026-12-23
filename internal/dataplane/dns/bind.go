package dns

import (
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
)

// BindToInterface is a socket Control (SO_BINDTODEVICE on Linux, IP_BOUND_IF
// on macOS, IP_UNICAST_IF on Windows): what its sockets send leaves through the interface or not at all,
// whatever the routes say. Where sockets can't be bound, they fail.
func BindToInterface(name string) func(network, address string, c syscall.RawConn) error {
	return ifbind.ByName(name)
}
