//go:build (!linux && !darwin && !windows) || android

package tun

import wgtun "golang.zx2c4.com/wireguard/tun"

const DefaultName = "thinkpol0"

func Create(name string, mtu int) (wgtun.Device, error) {
	return nil, ErrUnsupported
}
