//go:build lab && linux

package lab_test

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// capBits is a capability set as /proc/<pid>/status shows it, from the
// names docker run --cap-add takes.
func capBits(names ...string) uint64 {
	byName := map[string]uintptr{
		"NET_ADMIN": unix.CAP_NET_ADMIN, "NET_RAW": unix.CAP_NET_RAW, "NET_BIND_SERVICE": unix.CAP_NET_BIND_SERVICE,
		"SETUID": unix.CAP_SETUID, "SETGID": unix.CAP_SETGID, "KILL": unix.CAP_KILL, "SYS_ADMIN": unix.CAP_SYS_ADMIN,
	}
	var bits uint64
	for _, n := range names {
		c, ok := byName[n]
		if !ok {
			panic(fmt.Sprintf("capBits: no capability %q here", n))
		}
		bits |= 1 << c
	}
	return bits
}
