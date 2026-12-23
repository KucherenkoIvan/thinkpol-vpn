//go:build unix && !linux && !darwin

package localapi

import (
	"fmt"
	"runtime"
)

// peerIDs refuses: no peer credentials here, so no caller is let in.
func peerIDs(int) (uint32, []uint32, error) {
	return 0, nil, fmt.Errorf("no peer credentials on %s", runtime.GOOS)
}
