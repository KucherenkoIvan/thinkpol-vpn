package agent

import (
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// Supported refuses a server, as on macOS, and mode tunnel, whose routes, DNS and
// leak guard aren't built here.
func Supported(mode Mode, scope routetable.RouteScope) error {
	switch {
	case mode == ModeServer:
		return fmt.Errorf("%w: server mode needs Linux; run this node as a device (mode network)", ErrUnsupported)
	case scope != routetable.RouteScopeOverlay:
		return fmt.Errorf("%w: mode tunnel doesn't work on Windows yet; run this node in mode network (-mode network, or \"mode\": \"network\" in config.json): it reaches the space's nodes and leaves everything else as it is", ErrUnsupported)
	}
	return nil
}
