package main

import (
	"log/slog"
	"net"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
)

func routesSites() error { return nil }

// clearSites has nothing to do: a dead run's adapter goes with it, and no route is outside it.
func clearSites() error { return nil }

// openSites needs no passage: the kill switch lets all of thinkpol.exe out.
func openSites(d wgtun.Device, name string, renew time.Duration, log *slog.Logger) (*sites.TUN, error) {
	return openOwnSites(d, name+"-sites", nil, sites.Options{Renew: renew, Reaches: host.Reaches(routetable.SocketControl()), Hindered: hindered, Log: log})
}

func hindered(bool) string {
	if addrs, err := net.InterfaceAddrs(); err != nil || !host.SitesTaken(addrs) {
		return ""
	}
	return string(dataplane.SitesTaken)
}
