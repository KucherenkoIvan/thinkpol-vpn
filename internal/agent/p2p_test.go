package agent

import (
	"context"
	"errors"
	"net/netip"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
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
		ask: func(context.Context, netip.Addr, p2p.Request) (p2p.Answer, error) {
			asked++
			return p2p.Answer{Addrs: aps("10.213.77.9:5000", "192.0.2.7:5000", "127.0.0.1:5000", "192.0.2.7:22")}, nil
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

// Two devices behind one router meet in the house, where a server's way never leads.
func TestADevicesP2PLinkMayStayInTheHouse(t *testing.T) {
	attached, err := supervisor.AttachedNetworks()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(attached, func(p netip.Prefix) bool { return p.Addr().Is4() && p.Addr().IsGlobalUnicast() && p.Bits() <= 29 })
	if i < 0 {
		t.Skip("this machine is in no network")
	}
	self := attached[i]
	other := self.Masked().Addr().Next()
	if other == self.Addr() {
		other = other.Next()
	}
	last := netip.PrefixFrom(self.Addr(), 32).Addr()
	for self.Contains(last.Next()) {
		last = last.Next()
	}
	at := func(all ...netip.Addr) (out []netip.AddrPort) {
		for _, a := range all {
			out = append(out, netip.AddrPortFrom(a, 5000))
		}
		return out
	}
	learned := at(other, self.Addr(), last)
	if got, err := deviceP2PLinks(nil, func() bool { return false }).usable(learned); err != nil || !slices.Equal(got, at(other)) {
		t.Errorf("a device uses %v of %v (%v), want the other machine's alone", got, learned, err)
	}
	if got, err := workerP2PLinks(nil, nil).usable(learned); err != nil || len(got) > 0 {
		t.Errorf("a server uses %v (%v)", got, err)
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
