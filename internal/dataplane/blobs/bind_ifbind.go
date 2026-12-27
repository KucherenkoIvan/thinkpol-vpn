//go:build darwin || windows

package blobs

import (
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
)

// bindTo lets a dial, and what a listener answers, leave only through the
// interface.
func bindTo(iface string) func(network, address string, c syscall.RawConn) error {
	if iface == "" {
		return nil
	}
	return ifbind.ByName(iface)
}
