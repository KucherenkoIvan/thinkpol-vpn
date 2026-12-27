//go:build (!linux && !darwin && !windows) || android

package netcfg

import (
	"errors"
	"fmt"
	"net/netip"
	"runtime"
)

// New fails rather than half-configure the host. On Android the VpnService
// builder sets addresses and routes, so there is never an adapter there.
func New(owner Owner) (Configurator, error) {
	return nil, errNoAdapter
}

func PhysicalRoute(netip.Addr) (Route, int, error) { return Route{}, 0, errNoAdapter }

// errNoAdapter is a variable, not built in New, so that staticcheck can't
// prove New always fails here and flag every caller's error check.
var errNoAdapter = fmt.Errorf("netcfg: no adapter for %s: %w", runtime.GOOS, errors.ErrUnsupported)
