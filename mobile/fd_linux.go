package mobile

import wgtun "golang.zx2c4.com/wireguard/tun"

func openTUN(fd int) (wgtun.Device, error) {
	d, _, err := wgtun.CreateUnmonitoredTUNFromFD(fd)
	return d, err
}
