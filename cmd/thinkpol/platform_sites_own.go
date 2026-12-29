//go:build darwin || windows

package main

import (
	"errors"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

// openOwnSites has the direct sites come by a TUN of their own.
func openOwnSites(d wgtun.Device, name string, p sites.Passage, o sites.Options) (*sites.TUN, error) {
	own, err := tun.Create(name, sites.OwnMTU)
	if err != nil {
		return nil, err
	}
	o.Own = &sites.Own{TUN: own, Control: routetable.SocketControl(), Network: routetable.Network, Passage: p}
	if o.Own.Name, err = own.Name(); err == nil {
		var t *sites.TUN
		if t, err = sites.NewTUN(d, o); err == nil {
			return t, nil
		}
	}
	return nil, errors.Join(err, own.Close())
}
