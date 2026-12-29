package routetable

import (
	"context"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// SiteRoutes gives this process's own connections to direct sites their ways (macOS): a host
// route each, scoped to the physical interface, so that no other program goes by it. Unlike
// [Want.Upstreams]' they are a configurator's of their own, of [netcfg.OwnerSites]: a
// connection waits for its route, and the route table's take longer.
type SiteRoutes struct{ netcfg.Configurator }

// Set has routes to these alone, by the default gateway of now.
func (r SiteRoutes) Set(ctx context.Context, to []netip.Addr) error {
	s, err := r.Survey(ctx)
	if err != nil {
		return err
	}
	var cfg netcfg.Config
	addScoped(&cfg, to, s.Defaults, Want{}, s)
	return r.Apply(ctx, cfg)
}
