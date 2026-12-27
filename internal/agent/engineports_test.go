package agent

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// The resolver's direct upstreams reach the route table (macOS gives them
// routes scoped to the physical interface): kept from before the first
// Enforce, re-enforced with what is in place when they change, not when
// they don't, and carried by every Enforce after.
func TestDirectUpstreamsReachTheRouteTable(t *testing.T) {
	table := &wantsTable{}
	rt := newRouteTable(table, routetable.RouteScopeTunnel)
	ctx := context.Background()
	calls := func() []routetable.Want {
		table.mu.Lock()
		defer table.mu.Unlock()
		return slices.Clone(table.wants)
	}
	up := []netip.AddrPort{netip.MustParseAddrPort("203.0.113.53:53"), netip.MustParseAddrPort("[2001:db8::53]:53")}
	want := slices.Clone(up)
	slices.SortFunc(want, func(x, y netip.AddrPort) int { return x.Compare(y) })

	if err := rt.SetDirectUpstreams(ctx, up[:1]); err != nil {
		t.Fatal(err)
	}
	if c := calls(); len(c) != 0 {
		t.Fatalf("upstreams before the first Enforce enforced %+v", c)
	}
	endpoint := netip.MustParseAddr("192.0.2.7")
	w := dataplane.RouteTableWant{TUN: "tun0", Bypass: []netip.Addr{endpoint}, IPv6: true}
	if err := rt.Enforce(ctx, w); err != nil {
		t.Fatal(err)
	}
	if c := calls(); len(c) != 1 || !slices.Equal(c[0].Upstreams, up[:1]) {
		t.Fatalf("the first Enforce enforced %+v", c)
	}

	if err := rt.SetDirectUpstreams(ctx, up); err != nil {
		t.Fatal(err)
	}
	c := calls()
	if len(c) != 2 || !slices.Equal(c[1].Upstreams, want) || c[1].TUN != "tun0" || !c[1].IPv6 ||
		!slices.Equal(c[1].Bypass, []netip.Addr{endpoint}) {
		t.Fatalf("new upstreams enforced %+v", c[1:])
	}
	if err := rt.SetDirectUpstreams(ctx, []netip.AddrPort{up[1], up[0], up[0]}); err != nil {
		t.Fatal(err)
	}
	if c := calls(); len(c) != 2 {
		t.Errorf("the same upstreams enforced again: %+v", c[2:])
	}
	w.Bypass = nil
	if err := rt.Enforce(ctx, w); err != nil {
		t.Fatal(err)
	}
	if c := calls(); len(c) != 3 || !slices.Equal(c[2].Upstreams, want) || len(c[2].Bypass) != 0 {
		t.Errorf("a later Enforce enforced %+v", c[2:])
	}

	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rt.SetDirectUpstreams(ctx, up[:1]); !errors.Is(err, errRouteTableClosed) {
		t.Errorf("SetDirectUpstreams after Close: %v", err)
	}
}

// The resolver gets the engine's routes for names and addresses as they
// are, and none where the engine gives none (every name direct).
func TestTheResolverGetsTheEnginesRoutes(t *testing.T) {
	via := []netip.Addr{netip.MustParseAddr("192.0.2.10")}
	if c := dnsConfig(dataplane.ResolverConfig{Zones: []string{"space.internal"}}); c.Route != nil || c.RouteAddr != nil || !slices.Equal(c.Zones, []string{"space.internal"}) {
		t.Fatalf("without routes: %+v", c)
	}
	routes := map[string]dataplane.NameRoute{
		"direct.example": {Kind: dataplane.ResolveDirect},
		"tunnel.example": {Kind: dataplane.ResolveTunnel, Via: via},
		"block.example":  {Kind: dataplane.ResolveBlock},
	}
	c := dnsConfig(dataplane.ResolverConfig{
		Route: func(name string) dataplane.NameRoute { return routes[name] },
		RouteAddr: func(netip.Addr) dataplane.NameRoute {
			return dataplane.NameRoute{Kind: dataplane.ResolveTunnel, Via: via}
		},
	})
	for name, want := range map[string]dns.Route{
		"direct.example": {Kind: dns.RouteDirect},
		"tunnel.example": {Kind: dns.RouteTunnel, Via: via},
		"block.example":  {Kind: dns.RouteBlock},
		"other.example":  {Kind: dns.RouteBlock}, // no kind: fails closed
	} {
		if got := c.Route(name); got.Kind != want.Kind || !slices.Equal(got.Via, want.Via) {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	if got := c.RouteAddr(netip.MustParseAddr("192.0.2.1")); got.Kind != dns.RouteTunnel || !slices.Equal(got.Via, via) {
		t.Errorf("an address: %+v", got)
	}
}

// The route table's problems reach the engine's status as its codes,
// each by name; one the engine has no code for is still a problem.
func TestRouteTableProblemsAreTheEnginesCodes(t *testing.T) {
	for _, tc := range []struct {
		p    routetable.ErrorCode
		want dataplane.RouteTableError
	}{
		{"", ""},
		{routetable.ErrorApply, dataplane.RouteTableApplyFailed},
		{routetable.ErrorReapply, dataplane.RouteTableReapplyFailed},
		{routetable.ErrorUnsupported, dataplane.RouteTableUnsupported},
		{routetable.ErrorTUNDown, dataplane.RouteTableTUNDown},
		{routetable.ErrorGuard, dataplane.RouteTableGuardFailed},
		{routetable.ErrorGuardUnsupported, dataplane.RouteTableGuardUnsupported},
		{"a problem from a newer route table", dataplane.RouteTableApplyFailed},
	} {
		if got := routeTableError(tc.p); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.p, got, tc.want)
		}
	}
}

// statusTable is a route table that only reports st.
type statusTable struct {
	RouteEnforcer
	st routetable.Status
}

func (s statusTable) Status() routetable.Status { return s.st }

// The route table's counts reach the engine's status.
func TestRouteTableCountsReachTheEngine(t *testing.T) {
	st := routetable.Status{
		Enforced: true, Routes: 9, RulesAhead: 1, OverlayAhead: 2, CorruptRecords: 3, UnownedRoutes: 4, Reapplies: 55,
		ReappliesBy: routetable.Triggers{Change: 10, Backstop: 11, Retry: 12, Resume: 13, Guard: 9},
		Events:      netcfg.WatchEvents{Links: 20, Addresses: 21, Routes: 22, OwnRoutes: 25, Rules: 23, Lost: 24},
	}
	got := (&routeTable{rt: statusTable{st: st}}).Status()
	if !got.Enforced || got.Routes != 9 || got.RulesAhead != 1 || got.OverlayAhead != 2 || got.CorruptRecords != 3 || got.UnownedRoutes != 4 || got.Reapplies != 55 {
		t.Errorf("%+v from %+v", got, st)
	}
	if want := (dataplane.RouteTableTriggers{Change: 10, Backstop: 11, Retry: 12, Resume: 13, Guard: 9}); got.ReappliesBy != want {
		t.Errorf("re-applies by trigger %+v, want %+v", got.ReappliesBy, want)
	}
	if want := (dataplane.RouteTableEvents{Links: 20, Addresses: 21, Routes: 22, OwnRoutes: 25, Rules: 23, Lost: 24}); got.Events != want {
		t.Errorf("events %+v, want %+v", got.Events, want)
	}
}
