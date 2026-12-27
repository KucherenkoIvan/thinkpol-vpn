//go:build linux && !android

package routetable

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// SocketControl sets Mark (SO_MARK, which needs CAP_NET_ADMIN), so a link's
// packets skip Table. A socket it can't mark fails to open rather than loop
// through the tunnel.
func SocketControl() func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			//archcheck:ignore logic-reaches-host the package is the adapter to the route table, and Guard its only port
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, Mark)
		}); err != nil {
			return err
		}
		if serr != nil {
			return fmt.Errorf("routetable: mark socket: %w", serr)
		}
		return nil
	}
}
