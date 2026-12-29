//go:build lab

package lab_test

import "fmt"

// capBits is a capability set as /proc/<pid>/status shows it, from the
// names docker run --cap-add takes. The numbers are linux/capability.h's,
// written out because x/sys/unix has them on Linux only and these tests
// also run on a Mac.
func capBits(names ...string) uint64 {
	byName := map[string]uint{
		"KILL": 5, "SETGID": 6, "SETUID": 7, "NET_ADMIN": 12,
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
