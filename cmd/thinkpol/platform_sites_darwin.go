package main

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/tun"
)

func routesSites() error { return nil }

func clearSites() error { return netcfg.Clear(netcfg.OwnerSites) }

// openSites has no way to a direct site by IPv6: the leak guard refuses this process's too.
func openSites(d wgtun.Device, _ string, renew time.Duration, log *slog.Logger) (*sites.TUN, error) {
	c, err := netcfg.New(netcfg.OwnerSites)
	if err != nil {
		return nil, err
	}
	t, err := openOwnSites(d, tun.DefaultName, passage{routetable.SiteRoutes{Configurator: c}}, sites.Options{Renew: renew, Reaches: func(netip.Addr) bool { return false }, Log: log})
	if err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return t, nil
}

type passage struct{ routes routetable.SiteRoutes }

func (p passage) Open(real []netip.Addr) error {
	ctx := context.Background()
	return errors.Join(p.routes.Set(ctx, real), firewall.PassSites(ctx, real))
}

func (p passage) Close() error {
	return errors.Join(firewall.PassSites(context.Background(), nil), p.routes.Close())
}
