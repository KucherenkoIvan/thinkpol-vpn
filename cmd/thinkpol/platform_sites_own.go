//go:build darwin

package main

import (
	"errors"
	"log/slog"
	"net/netip"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

// openOwnSites has the direct sites come by a TUN of their own.
func openOwnSites(d wgtun.Device, name string, renew time.Duration, reaches func(netip.Addr) bool, p sites.Passage, log *slog.Logger) (*sites.TUN, error) {
	own, err := tun.Create(name, sites.OwnMTU)
	if err != nil {
		return nil, err
	}
	name, err = own.Name()
	if err == nil {
		var t *sites.TUN
		if t, err = sites.NewTUN(d, sites.Options{Renew: renew, Reaches: reaches, Log: log,
			Own: &sites.Own{TUN: own, Name: name, Control: routetable.SocketControl(), Passage: p}}); err == nil {
			return t, nil
		}
	}
	return nil, errors.Join(err, own.Close())
}
