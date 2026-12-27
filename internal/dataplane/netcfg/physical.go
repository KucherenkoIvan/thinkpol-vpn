package netcfg

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
)

// wayOut is a route that isn't thinkpol's, as physicalWays weighs it.
type wayOut struct {
	Route
	index int
	// tunnel: its interface is another VPN's, or a dialled connection's.
	tunnel bool
	metric uint64
}

// physicalWays puts ways in order: the first that contains an address is its way by
// the physical network. Of another VPN's there is only the default route, for where
// there is no other: an IPv6 one not beside a physical IPv4 one, which is a network
// without IPv6. An interface that has half of all addresses is a VPN's, too.
func physicalWays(ways []wayOut) []wayOut {
	tunnels := map[int]bool{}
	for _, w := range ways {
		if w.tunnel || w.Dst.Bits() == 1 {
			tunnels[w.index] = true
		}
	}
	ipv4 := slices.ContainsFunc(ways, func(w wayOut) bool {
		return !tunnels[w.index] && w.Dst.Bits() == 0 && w.Dst.Addr().Is4()
	})
	var out []wayOut
	for _, w := range ways {
		if w.tunnel = tunnels[w.index]; !w.tunnel || w.Dst.Bits() == 0 && (w.Dst.Addr().Is4() || !ipv4) {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b wayOut) int {
		return cmp.Or(compareBool(a.tunnel, b.tunnel), cmp.Compare(b.Dst.Bits(), a.Dst.Bits()),
			cmp.Compare(a.metric, b.metric), cmp.Compare(a.index, b.index), a.Gateway.Compare(b.Gateway))
	})
	return out
}

func wayTo(to netip.Addr, ways []wayOut) (Route, int, error) {
	i := slices.IndexFunc(ways, func(w wayOut) bool { return w.Dst.Contains(to) })
	if i < 0 {
		return Route{}, 0, fmt.Errorf("%w (%v)", ErrNoDefaultRoute, FamilyOf(to))
	}
	return ways[i].Route, ways[i].index, nil
}

// compareBool puts false first.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

func unspecified(f Family) netip.Addr {
	if f == IPv6 {
		return netip.IPv6Unspecified()
	}
	return netip.IPv4Unspecified()
}

// PhysicalDefault is PhysicalRoute's default route.
func PhysicalDefault(f Family) (Route, int, error) { return PhysicalRoute(unspecified(f)) }
