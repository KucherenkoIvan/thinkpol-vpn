//go:build linux

package supervisor

import (
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ReadOnly reports whether net/ under the tree is on a read-only mount.
func (sys procSysFS) ReadOnly() (bool, error) {
	var st unix.Statfs_t
	path := filepath.Join(sys.root, "net")
	if err := unix.Statfs(path, &st); err != nil {
		return false, fmt.Errorf("statfs %s: %w", path, err)
	}
	return st.Flags&unix.ST_RDONLY != 0, nil
}
