package agent

import (
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"net/netip"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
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
		b := startDevice(t, s, reg, true, host.opt(nil), deviceOpt{node: func(n *Node) { _ = n.state.choices.Change(domain.Choices{KillSwitch: &on}) }})
		b.tunnel(t, domain.ConnectionRunning)
		holds := func() (routes []netip.Addr, rules []firewall.LearnedWay) {
			synctest.Wait()
			return host.want().Learned, host.rules().Learned
		}
		allow := b.node.p2p.Allow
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

// A device answers on the overlay for as long as its map has another dial it over p2p.
func TestADeviceListensOnlyForP2PLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		_, reg := memoryRegistry(t)
		tn := blobstest.New()
		b := newRunningNode()
		dp := b.dataPlane(t, reg, s.b, s.verified(t, 1))
		allowed := everything
		allowed.Transports = []string{memory.Name, p2p.Name}
		dp.Member = membershipOf(t, s.verified(t, 1), s.b, false, allowed)
		dp.Blobs = blobService(tn, nil, dp.Log)
		b.run(t, dp)
		b.applied(t, 1)
		b4, b6 := overlay(2)
		for version, want := range [][]netip.AddrPort{1: {}, 2: {netip.AddrPortFrom(b4, blobs.Port), netip.AddrPortFrom(b6, blobs.Port)}, 3: {}} {
			if version > 1 {
				b.maps <- s.buildEditing(t, uint64(version), s.b, func(sec *netmap.Section) {
					if version == 2 {
						sec.Inbound = []netmap.InboundLink{{Peer: s.a.ID, WithoutIngress: true, Transport: p2p.Name, Credential: s.secret}}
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

func testWays() *engine.P2P {
	return engine.NewWorkerP2P(netmap.GenerateWireGuardKey(), nil, nostrBoard, nil, nil)
}
