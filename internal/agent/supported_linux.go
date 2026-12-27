//go:build linux && !android

package agent

func Supported(bool) error { return nil }
