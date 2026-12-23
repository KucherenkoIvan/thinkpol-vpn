package netcfg

import "slices"

// Inspect lists the routes on thinkpol's adapter that Windows didn't make
// itself: they are the route table's. Windows has no policy rules.
func Inspect() Inspection {
	c := newWindows(OwnerRouteTable, osKernel{}, nil)
	v, err := c.view()
	if err != nil {
		return Inspection{RoutesUnreadable: err.Error()}
	}
	return Inspection{Routes: c.hostRoutes(v)}
}

func (c *windowsConfigurator) hostRoutes(v winView) []HostRoute {
	var out []HostRoute
	for _, r := range v.routes {
		if !c.ownRoute(v, r) {
			continue
		}
		l, _ := v.byIndex(r.index) // ownRoute found it
		h := HostRoute{Owner: c.owner, Family: FamilyOf(r.dst.Addr()), Dst: r.dst, Type: "unicast", Interface: l.name, Metric: int(r.metric)}
		if !r.gw.IsUnspecified() {
			h.Gateway = r.gw
		}
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b HostRoute) int { return comparePrefixes(a.Dst, b.Dst) })
	return out
}
