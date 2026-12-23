package tun

import (
	"errors"

	wgtun "golang.zx2c4.com/wireguard/tun"
)

const DefaultName = "thinkpol"

var ErrNoWintun = errors.New("tun: built without wintun.dll (make build-windows builds it in)")

func Create(name string, mtu int) (wgtun.Device, error) {
	if len(wintunDLL) == 0 {
		return nil, ErrNoWintun
	}
	return nil, ErrUnsupported
}
