//go:build linux && !android

package agent

func Supported(Mode) error { return nil }
