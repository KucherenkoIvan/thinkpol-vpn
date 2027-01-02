package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The resolver's direct upstreams reach the route table (macOS gives them
// routes scoped to the physical interface): kept from before the first
// Enforce, re-enforced with what is in place when they change, not when
// they don't, and carried by every Enforce after.
func TestDirectUpstreamsReachTheRouteTable(t *testing.T) {
	table := &wantsTable{}
	rt := newRouteTable(table, domain.ModeTunnel, nil, func() {})
	ctx := context.Background()
	calls := func() []routetable.Want { return slices.Clone(table.wants) }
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
	w := dataplane.RouteTableWant{TUN: "tun0", Bypass: []netip.Addr{endpoint}, IPv6: true, LocalNetwork: true}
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
	if len(c) != 2 || !slices.Equal(c[1].Upstreams, want) || c[1].TUN != "tun0" || !c[1].IPv6 || !c[1].LocalNetwork ||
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
	via := netip.MustParseAddr("192.0.2.10")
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
		if got := c.Route(name); got.Kind != want.Kind || got.Via != want.Via {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	if got := c.RouteAddr(netip.MustParseAddr("192.0.2.1")); got.Kind != dns.RouteTunnel || got.Via != via {
		t.Errorf("an address: %+v", got)
	}
}

type noTUN struct{ wgtun.Device }

func (noTUN) Name() (string, error)            { return "tun0", nil }
func (noTUN) Write([][]byte, int) (int, error) { return 0, nil }
func (noTUN) Close() error                     { return nil }
func (noTUN) Events() <-chan wgtun.Event       { return nil }
func (noTUN) BatchSize() int                   { return 1 }
func (noTUN) Read([][]byte, []int, int) (int, error) {
	return 0, os.ErrClosed
}

type kernelOfSites struct{ has map[netip.Addr]netip.Addr }

func (k *kernelOfSites) Set(direct map[netip.Addr]netip.Addr) error {
	k.has = maps.Clone(direct)
	return nil
}

func (k *kernelOfSites) Add(site, real netip.Addr) error { k.has[site] = real; return nil }
func (k *kernelOfSites) Close() error                    { return nil }

// Site addresses are for a device in mode tunnel: its TUN gets them ahead of every other route,
// and the kernel hears of a change before the routes do. A worker's resolver has none.
func TestOnlyADeviceInModeTunnelHasSiteAddresses(t *testing.T) {
	space := Namespace{NewTUN: func(string, int) (wgtun.Device, error) { return noTUN{}, nil }}
	at := netip.MustParseAddr("203.0.113.80")
	named := func(way netmap.Action) func(string, netip.Addr) netmap.Action {
		return func(string, netip.Addr) netmap.Action { return way }
	}
	for name, c := range map[string]struct {
		mode   domain.Mode
		worker bool
		sites  bool
	}{"a device": {mode: domain.ModeTunnel, sites: true}, "in mode lan": {mode: domain.ModeLAN}, "a worker": {worker: true}} {
		t.Run(name, func(t *testing.T) {
			kernel, table := &kernelOfSites{}, &wantsTable{}
			o := NetworkOptions{Log: slog.New(slog.DiscardHandler), Namespace: space, Device: &Device{
				OpenSites: func(d wgtun.Device, _ string, renew time.Duration, log *slog.Logger) (*sites.TUN, error) {
					return sites.NewTUN(d, sites.Options{Kernel: kernel, Renew: renew, Log: log, Hindered: func(direct bool) string {
						if direct {
							return "unanswered"
						}
						return "taken"
					}})
				},
			}}
			if c.worker {
				o.Device = nil
			}
			n := NewNetwork(o)
			n.Begin(c.mode)
			dev, err := n.OpenTUN("tun0", 1280)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dev.Close() })
			if _, sorts := dev.(dataplane.SiteTUN); sorts != c.sites || (n.sites != nil) != c.sites {
				t.Fatalf("its TUN keeps sites apart: %v", sorts)
			}
			if !c.sites {
				return
			}
			rt := newRouteTable(table, c.mode, n.sites, func() {})
			if err := rt.Enforce(t.Context(), dataplane.RouteTableWant{TUN: "tun0", Sites: named(netmap.Direct)}); err != nil {
				t.Fatal(err)
			}
			for _, r := range dns.SiteRanges() {
				if !slices.Contains(table.wants[0].Overlay, r) {
					t.Errorf("%v isn't the TUN's: %v", r, table.wants[0].Overlay)
				}
			}
			site := n.sites.Address("a.example", at)
			if kernel.has[site] != at {
				t.Errorf("%v goes direct, and the kernel has %v", site, kernel.has)
			}
			if err := rt.Enforce(t.Context(), dataplane.RouteTableWant{TUN: "tun0", Sites: named(netmap.Direct)}); err != nil {
				t.Fatal(err)
			}
			if got := rt.Status().Sites; got != dataplane.SitesUnanswered {
				t.Errorf("answers don't come, and the status says %q", got)
			}
			if err := rt.Enforce(t.Context(), dataplane.RouteTableWant{TUN: "tun0", Sites: named(netmap.Block)}); err != nil || len(kernel.has) != 0 {
				t.Errorf("%v; blocked, and the kernel has %v", err, kernel.has)
			}
			if got := rt.Status().Sites; got != dataplane.SitesTaken {
				t.Errorf("another program has the range, no site goes direct, and the status says %q", got)
			}
		})
	}
}

// addressed records what the overlay's configurator is given.
type addressed struct {
	netcfg.Configurator
	got netcfg.Config
}

func (a *addressed) Apply(_ context.Context, c netcfg.Config) error { a.got = c; return nil }

// Where direct sites have a TUN of their own it has half of the site addresses, and both the route
// table and the kill switch know it by its name.
func TestDirectSitesHaveATUNOfTheirOwn(t *testing.T) {
	c, table := &addressed{}, &wantsTable{}
	n := NewNetwork(NetworkOptions{Log: slog.New(slog.DiscardHandler), Device: &Device{
		OpenSites: func(d wgtun.Device, _ string, renew time.Duration, log *slog.Logger) (*sites.TUN, error) {
			return sites.NewTUN(d, sites.Options{Renew: renew, Log: log, Own: &sites.Own{TUN: noTUN{}, Name: "utun9", Network: func() string { return "" }}})
		},
	}, Namespace: Namespace{
		NewTUN:          func(string, int) (wgtun.Device, error) { return noTUN{}, nil },
		NewConfigurator: func(netcfg.Owner) (netcfg.Configurator, error) { return c, nil },
	}})
	n.Begin(domain.ModeTunnel)
	ifc, err := n.OpenInterface()
	if err != nil {
		t.Fatal(err)
	}
	dev, err := n.OpenTUN("utun", 1280)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	both := dataplane.InterfaceConfig{Name: "tun0", Addrs: []netip.Prefix{netip.MustParsePrefix("100.64.0.7/10"), netip.MustParsePrefix("fd12:3456:789a::7/48")}, MTU: 1280, Up: true}
	if err := ifc.Apply(t.Context(), both); err != nil {
		t.Fatal(err)
	}
	want := netcfg.Interface{Name: "utun9", Addrs: []netip.Prefix{netip.MustParsePrefix("244.0.0.1/6")}, MTU: 9000, Up: true}
	if len(c.got.Interfaces) != 2 || c.got.Interfaces[0].Name != "tun0" || !reflect.DeepEqual(c.got.Interfaces[1], want) {
		t.Errorf("interfaces %+v", c.got.Interfaces)
	}
	if err := c.got.Validate(); err != nil {
		t.Error(err)
	}

	n.routes = newRouteTable(table, domain.ModeTunnel, n.sites, func() {})
	if err := n.routes.Enforce(t.Context(), dataplane.RouteTableWant{TUN: "tun0"}); err != nil {
		t.Fatal(err)
	}
	r := NewKillSwitch(n.o.Device, n, n.o.Log).rules(domain.MayLeave{Tunnel: true})
	if got := fmt.Sprint(table.wants[0].Tunnelled); got != "[240.0.0.0/6 2001:2::/48]" {
		t.Errorf("into the tunnel's TUN: %s", got)
	}
	if table.wants[0].SitesTUN != "utun9" || r.SitesTUN != "utun9" {
		t.Errorf("the route table has %q, the kill switch %q", table.wants[0].SitesTUN, r.SitesTUN)
	}
}

func TestAnotherProgramHasTheSitesRange(t *testing.T) {
	for addr, taken := range map[string]bool{
		"240.0.0.9/30": true, "244.1.2.3/16": true, "2001:2::5/64": true,
		"192.0.2.10/24": false, "2001:db8::1/64": false, "fe80::1/64": false, sites.OwnAddress().String(): false,
	} {
		ip, network, err := net.ParseCIDR(addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := SitesTaken([]net.Addr{&net.IPNet{IP: ip, Mask: network.Mask}}); got != taken {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

// In mode lan the TUN takes the nodes' addresses alone, and the space's IPv4 network only for
// its broadcasts.
func TestTheTUNHasTheSpacesNetworkForBroadcasts(t *testing.T) {
	v4, v6 := netip.MustParsePrefix("100.64.5.1/24"), netip.MustParsePrefix("fd00:1:2::1/48")
	host4, host6 := netip.MustParsePrefix("100.64.5.1/32"), netip.MustParsePrefix("fd00:1:2::1/128")
	for _, c := range []struct {
		mode       domain.Mode
		broadcasts bool
		want       []netip.Prefix
	}{
		{domain.ModeLAN, false, []netip.Prefix{host4, host6}},
		{domain.ModeLAN, true, []netip.Prefix{v4, host6}},
		{domain.ModeTunnel, false, []netip.Prefix{v4, v6}},
		{domain.ModeTunnel, true, []netip.Prefix{v4, v6}},
	} {
		got := &configured{}
		n := NewNetwork(NetworkOptions{Log: slog.New(slog.DiscardHandler), Namespace: Namespace{
			NewConfigurator: func(netcfg.Owner) (netcfg.Configurator, error) { return got, nil }}})
		n.Begin(c.mode)
		ifc, err := n.OpenInterface()
		if err != nil {
			t.Fatal(err)
		}
		if err := ifc.Apply(t.Context(), dataplane.InterfaceConfig{Name: "tun0", Addrs: []netip.Prefix{v4, v6}, Broadcasts: c.broadcasts}); err != nil {
			t.Fatal(err)
		}
		if a := got.last.Interfaces[0].Addrs; !slices.Equal(a, c.want) {
			t.Errorf("mode %v, broadcasts %v: %v, want %v", c.mode, c.broadcasts, a, c.want)
		}
	}
}

// configured is a configurator that keeps the last config.
type configured struct {
	netcfg.Configurator
	last netcfg.Config
}

func (c *configured) Apply(_ context.Context, cfg netcfg.Config) error { c.last = cfg; return nil }
