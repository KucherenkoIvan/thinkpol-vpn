//go:build !linux || android

package egress

func FindUplink() (Uplink, error) { return Uplink{}, ErrUnsupported }

func FindInterface(string) (Interface, error) { return Interface{}, ErrUnsupported }
