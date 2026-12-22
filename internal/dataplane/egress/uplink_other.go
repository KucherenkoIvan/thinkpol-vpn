//go:build !linux || android

package egress

func FindUplink() (Uplink, error) { return Uplink{}, ErrUnsupported }
