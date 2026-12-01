//go:build lab && !linux

package lab_test

// capBits needs Linux's capability numbers; the lab runs its tests on
// Linux only, so here it has no set to give.
func capBits(...string) uint64 { return 0 }
