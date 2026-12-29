//go:build linux && !android

package main

import (
	"errors"
	"log/slog"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

// routesSites fails where the kernel is too old, or lacks what it takes.
func routesSites() error { return firewall.SitesSupported() }

func clearSites() error { return firewall.ClearSites() }

func openSites(d wgtun.Device, name string, renew time.Duration, log *slog.Logger) (*sites.TUN, error) {
	k, err := firewall.NewSites(name, 3*renew)
	if err != nil {
		return nil, err
	}
	t, err := sites.NewTUN(d, sites.Options{Kernel: k, Renew: renew, Reaches: host.Reaches(routetable.SocketControl()), Hindered: hindered, Log: log})
	if err != nil {
		return nil, errors.Join(err, k.Close())
	}
	return t, nil
}

func hindered(direct bool) string {
	if !direct || firewall.SitesAnswered() {
		return ""
	}
	return string(dataplane.SitesUnanswered)
}
