//go:build darwin || windows || android

package agent

import "fmt"

// Supported refuses a node that runs closed off: its supervisor and per-space workers
// need Linux's namespaces.
func Supported(closedOff bool) error {
	if closedOff {
		return fmt.Errorf("%w: isolation needs Linux; run this node with mode tunnel or lan instead", ErrUnsupported)
	}
	return nil
}
