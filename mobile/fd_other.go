//go:build !linux

package mobile

import (
	"errors"

	wgtun "golang.zx2c4.com/wireguard/tun"
)

func openTUN(int) (wgtun.Device, error) { return nil, errors.ErrUnsupported }
