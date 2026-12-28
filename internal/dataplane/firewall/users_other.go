//go:build !linux || android

package firewall

// PassUsers does nothing: no transport is a program of its own here, and nobody listens
// for strangers.
func PassUsers([]uint32, *Confined) error { return nil }
