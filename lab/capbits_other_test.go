//go:build lab && !linux

package lab_test

// capBits needs Linux's capability numbers; the lab runs on Linux.
func capBits(...string) uint64 { panic("capBits: Linux only") }
