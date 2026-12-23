//go:build darwin || windows

package netcfg

import (
	"errors"
	"os"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// lockOwner's lock goes when its file is closed or the process dies.
func lockOwner(dir *os.File, owner Owner) (*os.File, error) {
	f, err := trusteddir.Lock(dir, owner.String()+".lock")
	if errors.Is(err, trusteddir.ErrLocked) {
		return nil, ErrBusy
	}
	return f, err
}
