package trusteddir

import "golang.org/x/sys/unix"

const (
	// An app may pass through /data and not read it.
	openOnTheWay = unix.O_PATH
	// systemUID owns /data and what is above an app's own directory, some of it writable
	// by its group, which is Android's too.
	systemUID = 1000
)
