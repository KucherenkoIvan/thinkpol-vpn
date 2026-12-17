//go:build linux && !android

package agent

// Supported reports whether this OS can run a node's data plane in mode.
func Supported(Mode) error { return nil }
