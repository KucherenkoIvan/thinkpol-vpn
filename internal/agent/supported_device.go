//go:build darwin || windows

package agent

import (
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// Supported refuses a server: its supervisor and per-space workers need Linux's
// namespaces.
func Supported(mode Mode, _ routetable.RouteScope) error {
	if mode == ModeServer {
		return fmt.Errorf("%w: server mode needs Linux; run this node as a device (mode tunnel or network)", ErrUnsupported)
	}
	return nil
}
