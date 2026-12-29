package host

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A device with no dns.upstream asks the host's resolvers, never its
// own overlay addresses (where its resolver listens).
func TestADeviceWithNoUpstreamFallsBackToTheSystemResolvers(t *testing.T) {
	var excluded []netip.Addr
	var buf bytes.Buffer
	system := []netip.Addr{netip.MustParseAddr("192.0.2.53")}
	n := NewNetwork(NetworkOptions{Log: slog.New(slog.NewTextHandler(&buf, nil)), Device: &Device{SystemUpstreams: func(exclude []netip.Addr) ([]netip.Addr, error) {
		excluded = exclude
		return system, nil
	}}})
	n.OpenResolver(resolving(false), nil)
	if want := []netip.Addr{resolving(false).Node.IPv4, resolving(false).Node.IPv6}; !slices.Equal(excluded, want) {
		t.Errorf("excluded %v, want the device's own %v", excluded, want)
	}
	if !slices.Equal(n.upstreams, []netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")}) || n.Names()().NoUpstream {
		t.Errorf("upstreams %v, names %+v", n.upstreams, n.Names()())
	}
	// A system without one: the log names the key that sets one, and the status says so
	// until there is one.
	system = nil
	n.OpenResolver(resolving(false), nil)
	names := n.Names()
	if !names().NoUpstream || !strings.Contains(buf.String(), "set one with dns.upstream in config.json") {
		t.Errorf("no upstream: %+v, logged:\n%s", names(), buf.String())
	}
	n.SetUpstreams([]netip.AddrPort{netip.MustParseAddrPort("192.0.2.53:53")})
	if names().NoUpstream {
		t.Error("an upstream doesn't clear it")
	}
}

// A worker has none of the host's resolvers to ask. The log says so without pointing at a
// setting: its egress refused what was set.
func TestAWorkerWithNoUpstreamAsksNobody(t *testing.T) {
	var buf bytes.Buffer
	n := NewNetwork(NetworkOptions{Log: slog.New(slog.NewTextHandler(&buf, nil))})
	n.OpenResolver(resolving(true), nil)
	if out := buf.String(); len(n.upstreams) != 0 || !strings.Contains(out, "no upstream to ask") || strings.Contains(out, "config.json") {
		t.Errorf("upstreams %v, logged:\n%s", n.upstreams, out)
	}
}

func resolving(egress bool) netmap.Section {
	return netmap.Section{Node: netmap.NodeSettings{IPv4: netip.MustParseAddr("100.64.0.1"), IPv6: netip.MustParseAddr("fd00:1:2::1"), Switches: netmap.Switches{Egress: egress}}}
}

// The direct upstreams' sockets are marked (Linux) or bound (macOS) past
// the route table, but not with the node addresses alone, which leave
// them to the OS's routing.
func TestUpstreamSocketsFollowTheMode(t *testing.T) {
	control := func(d *Device, m domain.Mode) bool {
		n := NewNetwork(NetworkOptions{Device: d})
		n.Begin(m)
		return n.upstreamControl() != nil
	}
	if !control(&Device{}, domain.ModeTunnel) && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		t.Error("all routes: the upstreams' sockets get no Control")
	}
	if control(&Device{}, domain.ModeLAN) {
		t.Error("mode lan: the upstreams' sockets get a Control")
	}
	if control(nil, domain.ModeTunnel) {
		t.Error("a worker: the upstreams' sockets get a Control")
	}
}

// resolveVia is where d sends name's query: dns.Config's nil Route is
// every name direct.
func resolveVia(d dns.Config, name string) dns.RouteKind {
	if d.Route == nil {
		return dns.RouteDirect
	}
	return d.Route(name).Kind
}

// With the node addresses alone every name outside the space resolves
// direct, whatever the rules say (a chain's, a blocked one): they route
// nothing there. With all routes the rules decide.
func TestAnOverlayScopeResolvesEveryOtherNameDirect(t *testing.T) {
	via := netip.MustParseAddr("100.64.0.1")
	routes := map[string]dataplane.NameRoute{
		"chain.example": {Kind: dataplane.ResolveTunnel, Via: via},
		"block.example": {Kind: dataplane.ResolveBlock},
	}
	c := dataplane.ResolverConfig{Zones: []string{"space.internal"},
		Route:     func(name string) dataplane.NameRoute { return routes[name] },
		RouteAddr: func(netip.Addr) dataplane.NameRoute { return dataplane.NameRoute{Kind: dataplane.ResolveBlock} },
	}
	all := dnsResolver{mode: domain.ModeTunnel}.config(c)
	if resolveVia(all, "chain.example") != dns.RouteTunnel || resolveVia(all, "block.example") != dns.RouteBlock {
		t.Fatal("all routes: the rules' routes don't reach the resolver")
	}
	d := dnsResolver{mode: domain.ModeLAN}.config(c)
	for _, name := range []string{"chain.example", "block.example", "other.example"} {
		if got := resolveVia(d, name); got != dns.RouteDirect {
			t.Errorf("mode lan: %s resolves %v, want direct", name, got)
		}
	}
	if d.RouteAddr != nil && d.RouteAddr(netip.MustParseAddr("192.0.2.1")).Kind != dns.RouteDirect {
		t.Error("mode lan: an address's reverse name isn't direct")
	}
	if !slices.Equal(d.Zones, []string{"space.internal"}) {
		t.Errorf("mode lan: zones %q, want the space's names still answered", d.Zones)
	}
}

type stuckSystem struct {
	dns.System
	problem error
}

func (s stuckSystem) Problem() error { return s.problem }

// While an Update of the OS configuration fails, what the configuration
// itself says still reaches the status beside the failure: an Update may
// fail in part, and the causes it found stay true.
func TestAFailedUpdateKeepsTheSystemsOwnCauses(t *testing.T) {
	sys := stuckSystem{problem: errors.Join(
		fmt.Errorf("%w: another resolver", dns.ErrUnprotected),
		fmt.Errorf("%w: the last read failed", dns.ErrUpstreamsStale),
	)}
	g := &dnsGuard{}
	// What pointSystem keeps when sys.Update fails.
	g.set(true, sys, errors.New("scutil: no answer"))
	p := g.problem()
	want := []string{"pointing the system's DNS at the node failed", dns.CauseUnnamed}
	if got := dns.Causes(p); !slices.Equal(got, want) {
		t.Errorf("causes %q, want %q", got, want)
	}
	if !errors.Is(p, dns.ErrUpstreamsStale) {
		t.Errorf("the system's stale upstreams are lost: %v", p)
	}
}

// The phone's holder hears that sites go another way when the resolver has it, and never where
// the rules decide no name.
func TestTheHolderHearsOfChangedSites(t *testing.T) {
	changed := dataplane.ResolverConfig{SitesChanged: true, Route: func(string) dataplane.NameRoute { return dataplane.NameRoute{Kind: dataplane.ResolveBlock} }}
	for _, tt := range []struct {
		name string
		mode domain.Mode
		c    dataplane.ResolverConfig
		want int
	}{
		{"changed", domain.ModeTunnel, changed, 1},
		{"not changed", domain.ModeTunnel, dataplane.ResolverConfig{Route: changed.Route}, 0},
		{"mode lan", domain.ModeLAN, changed, 0},
	} {
		n := NewNetwork(NetworkOptions{Log: slog.New(slog.DiscardHandler), Device: &Device{
			SystemUpstreams: func([]netip.Addr) ([]netip.Addr, error) { return nil, nil },
		}})
		told := 0
		n.o.Device.Stack = &Stack{Search: func([]string) {}, SitesChanged: func() { told++ }}
		n.Begin(tt.mode)
		r := n.OpenResolver(resolving(false), nil)
		r.Update(tt.c)
		if told != tt.want {
			t.Errorf("%s: told %d times, want %d", tt.name, told, tt.want)
		}
	}
}
