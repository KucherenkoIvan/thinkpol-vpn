//go:build linux && !android

package blobs

import (
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ifbind"
)

// bindTo uses SO_BINDTODEVICE: a listener then takes only what arrives through
// the interface, and a dial can leave only through it.
func bindTo(iface string) func(network, address string, c syscall.RawConn) error {
	if iface == "" {
		return nil
	}
	return ifbind.ByName(iface)
}
