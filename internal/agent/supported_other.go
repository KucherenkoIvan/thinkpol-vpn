//go:build (!linux && !darwin && !windows) || android

package agent

import (
	"fmt"
	"runtime"
)

// Supported runs before anything is configured, so an unsupported host is left as
// it was.
func Supported(Mode) error {
	return errNoDataPlane
}

// errNoDataPlane is a variable, not built in Supported, so that
// staticcheck can't prove Supported always fails here and flag the
// caller's error check.
var errNoDataPlane = fmt.Errorf("%w: no data plane on %s yet", ErrUnsupported, runtime.GOOS)
