package agent

import (
	"context"
	"errors"
	"net/netip"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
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
		reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram), p2p.New(p2p.Options{}))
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
		allow := b.node.p2p.options.Allow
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
	d := newP2PLinks(nil)
	ask := func() (p2p.Answer, error) {
		return d.options.Ask(t.Context(), at, p2p.Request{})
	}
	if _, err := ask(); !errors.Is(err, p2p.ErrNoTunnel) {
		t.Errorf("stopped: %v", err)
	}
	d.cur = &p2pPlan{
		section: netmap.Section{
			Node:  netmap.NodeSettings{IPv4Network: netip.MustParsePrefix("10.213.77.0/24")},
			Peers: []netmap.Peer{{ID: home, Addresses: []netip.Addr{at}, Paths: []netmap.Path{{FirstHop: home}, {FirstHop: relay}}}},
		},
		linkUp: func(n netmap.NodeID) bool { return up[n] },
		ask: func(context.Context, netip.Addr, blobs.P2PRequest) ([]netip.AddrPort, error) {
			asked++
			return aps("10.213.77.9:5000", "192.0.2.7:5000", "127.0.0.1:5000", "192.0.2.7:22"), nil
		},
	}
	if _, err := ask(); !errors.Is(err, p2p.ErrNoTunnel) || asked > 0 {
		t.Errorf("no link up: %v, asked %d times", err, asked)
	}
	up[relay] = true
	if a, err := ask(); err != nil || !slices.Equal(a.Addrs, aps("192.0.2.7:5000")) {
		t.Errorf("by the relay: %v, %v", a.Addrs, err)
	}
}

// A device answers on the overlay for as long as its map has another dial it over p2p.
func TestADeviceListensOnlyForP2PLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		b := newRunningNode()
		dp := b.dataPlane(reg, s.b, s.verified(t, 1))
		dp.Allowed.Transports = append(slices.Clone(dp.Allowed.Transports), p2p.Name)
		dp.Blobs = blobService(tn, nil, dp.Log)
		b.run(t, dp)
		b.applied(t, 1)
		b4, b6 := overlay(2)
		for version, want := range [][]netip.AddrPort{1: {}, 2: {netip.AddrPortFrom(b4, blobs.Port), netip.AddrPortFrom(b6, blobs.Port)}, 3: {}} {
			if version > 1 {
				b.maps <- s.buildEditing(t, uint64(version), s.b, func(sec *netmap.Section) {
					if version == 2 {
						sec.Inbound = []netmap.InboundLink{{Peer: s.a.ID, PeerKind: netmap.NodeServer, Transport: p2p.Name, Credential: s.secret}}
					}
				})
			}
			bubble.Pass(time.Minute)
			got := tn.Listening()
			slices.SortFunc(got, netip.AddrPort.Compare)
			if version > 0 && !slices.Equal(got, want) {
				t.Errorf("map %d: listening on %v, want %v", version, got, want)
			}
		}
	})
}

// Two devices behind one router meet in the house, where a server's way never leads.
func TestADevicesP2PLinkMayStayInTheHouse(t *testing.T) {
	at := func(all ...string) (out []netip.AddrPort) {
		for _, a := range all {
			out = append(out, netip.AddrPortFrom(netip.MustParseAddr(a), 5000))
		}
		return out
	}
	house := []netip.Prefix{netip.MustParsePrefix("192.168.7.130/25"), netip.MustParsePrefix("10.9.0.2/31")}
	all := at("192.168.7.128", "192.168.7.129", "192.168.7.130", "192.168.7.255", "10.9.0.2", "10.9.0.3")
	if got, err := supervisor.Learned(all, selfAndBroadcast(house)); err != nil || !slices.Equal(got, at("192.168.7.129", "10.9.0.3")) {
		t.Errorf("a device uses %v (%v), want the other machines' alone", got, err)
	}
	if got, err := supervisor.Learned(all, house); err == nil {
		t.Errorf("a server uses %v", got)
	}
}

// Another VPN's interface may say that its network is all of 100.0.0.0/8, which has the
// operators' inner networks, where a peer's way that stays open may be.
func TestADeviceRefusesOnlyItselfInAnAttachedNetwork(t *testing.T) {
	own := selfAndBroadcast([]netip.Prefix{netip.MustParsePrefix("100.106.1.2/8"), netip.MustParsePrefix("192.0.2.9/32"), netip.MustParsePrefix("2001:db8::1/64")})
	got, err := supervisor.Learned(aps("100.95.1.2:5000", "100.106.1.2:5000", "100.255.255.255:5000", "192.0.2.9:5000"), own)
	if err != nil || !slices.Equal(got, aps("100.95.1.2:5000")) {
		t.Errorf("uses %v (%v)", got, err)
	}
}
