//go:build !linux || android

package firewall

// PassUsers does nothing: no transport is a program of its own here.
func PassUsers([]uint32) error { return nil }
