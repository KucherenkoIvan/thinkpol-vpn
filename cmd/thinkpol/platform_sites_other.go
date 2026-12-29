//go:build (!linux && !darwin && !windows) || android

package main

import (
	"errors"
	"log/slog"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

func routesSites() error { return errors.ErrUnsupported }

func clearSites() error { return nil }

func openSites(wgtun.Device, string, time.Duration, *slog.Logger) (*sites.TUN, error) {
	return nil, errors.ErrUnsupported
}
