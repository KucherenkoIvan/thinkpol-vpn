//go:build darwin || windows

package agent

import "fmt"

// Supported refuses a server: its supervisor and per-space workers need Linux's
// namespaces.
func Supported(mode Mode) error {
	if mode == ModeServer {
		return fmt.Errorf("%w: server mode needs Linux; run this node as a device (mode tunnel or network)", ErrUnsupported)
	}
	return nil
}
