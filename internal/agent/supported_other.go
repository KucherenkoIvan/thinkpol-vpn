//go:build (!linux && !darwin) || android

package agent

import (
	"fmt"
	"runtime"
)

// Supported reports whether this OS can run a node's data plane. Nothing
// is configured before this check, so an unsupported host is left as it
// was (Windows' data plane is TP-047, Android's runs in its VpnService).
func Supported(Mode) error {
	return errNoDataPlane
}

// errNoDataPlane is a variable, not built in Supported, so that
// staticcheck can't prove Supported always fails here and flag the
// caller's error check.
var errNoDataPlane = fmt.Errorf("%w: no data plane on %s yet", ErrUnsupported, runtime.GOOS)
