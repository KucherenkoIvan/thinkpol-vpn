package agent

import (
	"context"
	"errors"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func aps(all ...string) (out []netip.AddrPort) {
	for _, a := range all {
		out = append(out, netip.MustParseAddrPort(a))
	}
	return out
}

// On a Mac an address learned from a peer has its route and its rule in the kill switch
// before the transport sends there, and neither once it is given back or the device
// disconnects.
func TestADevicesLearnedAddressesComeAndGo(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("elsewhere the mark, or the program, is enough")
	}
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram), direct.New(direct.Options{}))
		if err != nil {
			t.Fatal(err)
		}
		startNode(t, reg, s.a, s.verified(t, 1))
		host := &breakHost{}
		on := true
		b := startDevice(t, s, reg, true, host.opt(nil), deviceOpt{node: func(n *Node) { n.preferences.KillSwitch = &on }})
		b.tunnel(t, TunnelRunning)
		holds := func() (routes []netip.Addr, rules []firewall.LearnedWay) {
			synctest.Wait()
			return host.want().Learned, host.rules().Learned
		}
		allow := b.node.direct.options.Allow
		to := aps("192.0.2.77:50123")
		release, err := allow(t.Context(), 40001, to)
		if err != nil {
			t.Fatal(err)
		}
		if routes, ways := host.want().Learned, host.rules().Learned; !slices.Equal(routes, []netip.Addr{to[0].Addr()}) ||
			!slices.Equal(ways, []firewall.LearnedWay{{From: 40001, To: to[0]}}) {
			t.Errorf("allowed with %v and %v in place", routes, ways)
		}
		b4, _ := overlay(2)
		for _, a := range []string{netip.AddrPortFrom(b4, 5000).String(), "192.0.2.78:443", "127.0.0.1:5000"} {
			if _, err := allow(t.Context(), 40002, append(aps(a), to...)); err == nil {
				t.Errorf("%s allowed", a)
			}
		}
		release()
		if routes, ways := holds(); len(routes)+len(ways) > 0 {
			t.Errorf("given back, and %v and %v left", routes, ways)
		}
		if _, err := allow(t.Context(), 40001, to); err != nil {
			t.Fatal(err)
		}
		if err := b.node.Disconnect(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, ways := holds(); len(ways) > 0 {
			t.Errorf("disconnected, and %v left", ways)
		}
	})
}

func TestAskingByTheTunnel(t *testing.T) {
	relay, home := netmap.NodeID{1}, netmap.NodeID{2}
	at := netip.MustParseAddr("10.213.77.2")
	up, asked := map[netmap.NodeID]bool{}, 0
	d := newDirectWays(nil)
	ask := func() (direct.Answer, error) {
		return d.options.Ask(t.Context(), at, direct.Request{})
	}
	if _, err := ask(); !errors.Is(err, direct.ErrNoTunnel) {
		t.Errorf("stopped: %v", err)
	}
	d.cur = &directPlan{
		section: netmap.Section{
			Node:  netmap.NodeSettings{IPv4Network: netip.MustParsePrefix("10.213.77.0/24")},
			Peers: []netmap.Peer{{ID: home, Addresses: []netip.Addr{at}, Paths: []netmap.Path{{FirstHop: home}, {FirstHop: relay}}}},
		},
		linkUp: func(n netmap.NodeID) bool { return up[n] },
		ask: func(context.Context, netip.Addr, direct.Request) (direct.Answer, error) {
			asked++
			return direct.Answer{Addrs: aps("10.213.77.9:5000", "192.0.2.7:5000", "127.0.0.1:5000", "192.0.2.7:22")}, nil
		},
	}
	if _, err := ask(); !errors.Is(err, direct.ErrNoTunnel) || asked > 0 {
		t.Errorf("no link up: %v, asked %d times", err, asked)
	}
	up[relay] = true
	if a, err := ask(); err != nil || !slices.Equal(a.Addrs, aps("192.0.2.7:5000")) {
		t.Errorf("by the relay: %v, %v", a.Addrs, err)
	}
}

// Beside another VPN the servers that say how they see the socket need a route too.
func TestObserversAreRoutedInOverlayScopeOnly(t *testing.T) {
	d := newDirectWays(nil)
	d.cur = &directPlan{observers: []direct.Observer{{Address: "192.0.2.1:443"}}}
	for _, tc := range []struct {
		endpoints []string
		scope     routetable.RouteScope
		want      int
	}{
		{[]string{"udp", "direct"}, routetable.RouteScopeOverlay, 1},
		{[]string{"udp", "direct"}, routetable.RouteScopeAll, 0},
		{[]string{"udp"}, routetable.RouteScopeOverlay, 0},
	} {
		var l netmap.Link
		for _, e := range tc.endpoints {
			l.Endpoints = append(l.Endpoints, netmap.Endpoint{Transport: e})
		}
		d.cur.section.Links = []netmap.Link{l}
		if got := d.scopedObservers(tc.scope); len(got) != tc.want {
			t.Errorf("%s, scope %s: %v", strings.Join(tc.endpoints, "+"), tc.scope, got)
		}
	}
}
