//go:build unix && !android

package trusteddir

import "golang.org/x/sys/unix"

const (
	openOnTheWay = unix.O_RDONLY
	systemUID    = -1 // none
)
