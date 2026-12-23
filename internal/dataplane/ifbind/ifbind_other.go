//go:build (!linux && !darwin && !windows) || android

package ifbind

import (
	"fmt"
	"runtime"
)

// bind fails, so a socket that must be bound never opens unbound. Android
// needs no binding: VpnService protects sockets.
func bind(int, bool, Interface) error {
	return fmt.Errorf("ifbind: binding sockets to an interface is not implemented on %s", runtime.GOOS)
}
