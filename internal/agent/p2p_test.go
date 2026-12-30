package agent

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/engine"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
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

// On a Mac and on Windows an address learned from a peer has its rule in the kill switch,
// on a Mac its route too, before the transport sends there, and neither once it is given
// back or the device disconnects.
func TestADevicesLearnedAddressesComeAndGo(t *testing.T) {
	if host.LinksMarked {
		t.Skip("elsewhere the mark is enough")
	}
	synctest.Test(t, func(t *testing.T) {
		s := newTestSpace(t)
		reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram), p2p.New(p2p.Options{}))
		if err != nil {
			t.Fatal(err)
		}
		startNode(t, reg, s.a, s.verified(t, 1))
		routesNeeded, host := host.LinksNeedRoutes, &breakHost{}
		on := true
		b := startDevice(t, s, reg, true, host.opt(nil), deviceOpt{node: func(n *Node) { _ = n.state.choices.Change(domain.Choices{KillSwitch: &on}) }})
		b.tunnel(t, domain.ConnectionRunning)
		holds := func() (routes []netip.Addr, rules []firewall.LearnedWay) {
			synctest.Wait()
			return host.want().Learned, host.rules().Learned
		}
		allow := b.node.p2p.Allow
		to := aps("192.0.2.77:50123")
		var routed []netip.Addr
		if routesNeeded {
			routed = []netip.Addr{to[0].Addr()}
		}
		release, err := allow(t.Context(), 40001, to)
		if err != nil {
			t.Fatal(err)
		}
		if routes, ways := host.want().Learned, host.rules().Learned; !slices.Equal(routes, routed) ||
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
		on := []netip.AddrPort{netip.AddrPortFrom(b4, blobs.Port), netip.AddrPortFrom(b6, blobs.Port)}
		for version, want := range [][]netip.AddrPort{1: {}, 2: on, 3: {}, 4: on} {
			if version > 1 {
				b.maps <- s.buildEditing(t, uint64(version), s.b, func(sec *netmap.Section) {
					switch version {
					case 2:
						sec.Inbound = []netmap.InboundLink{{Peer: s.a.ID, WithoutIngress: true, Transport: p2p.Name, Credential: s.secret}}
					case 4:
						sec.Node.Ingress = true
						sec.Places = []netmap.Place{{Node: netmap.NodeID{9}, Transport: p2p.Name, Credential: s.secret, Until: time.Now().Add(time.Hour)}}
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

// A member's machine that lets others in, if its config.json has it so, is found and
// answered at any time. Any other member's machine is silent, as is this one disconnected.
func TestAMembersMachineThatLetsOthersInAwaitsThem(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			s := newTestSpace(t)
			tn := blobstest.New()
			reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram), p2p.New(p2p.Options{}))
			if err != nil {
				t.Fatal(err)
			}
			a4, _ := overlay(1)
			b4, _ := overlay(2)
			var dials atomic.Int32
			b := startDevice(t, s, reg, true, deviceOpt{
				prepare: func(c *Config, plat *Platform) {
					c.Allowed = domain.Allowed{Transports: []string{memory.Name, p2p.Name}, Ingress: allowed, Relay: allowed}
					plat.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
				},
				node: func(n *Node) {
					dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
						dials.Add(1)
						<-ctx.Done()
						return nil, ctx.Err()
					}
					n.p2p = engine.NewDeviceP2P(n.state.Keys.WireGuard, nil, func(r netmap.NostrRelay, _ func(context.Context, string, string) (net.Conn, error)) meeting.Board {
						return nostrBoard(r, dial)
					}, engine.DeviceWays{}, n.AsksRouter, nil)
				},
			})
			serves := func(what string, want bool) {
				t.Helper()
				bubble.Pass(time.Second)
				dials.Store(0)
				bubble.Pass(time.Minute)
				if got := dials.Load() > 0; got != want {
					t.Errorf("allowed %v, %s: listens at the meeting place %v", allowed, what, got)
				}
			}
			for version, ingress := range []bool{2: false, 3: true, 4: false, 5: true} {
				if version < 2 {
					continue
				}
				b.maps <- s.buildEditing(t, uint64(version), s.b, func(sec *netmap.Section) {
					sec.Node.Ingress, sec.Node.Relay = ingress, ingress
					sec.Inbound = []netmap.InboundLink{{Peer: s.a.ID, WithoutIngress: true, Transport: p2p.Name, Credential: s.secret}}
					sec.Outside.NostrRelays = []netmap.NostrRelay{{URL: "wss://relay.example.net", Address: netip.MustParseAddrPort("198.51.100.2:443")}}
				})
				serves(fmt.Sprintf("map %d with ingress %v", version, ingress), ingress && allowed)
				if st := b.node.Status(); st.IsolationMismatch || len(st.Rejected) > 0 != (ingress && !allowed) {
					t.Errorf("allowed %v, map %d: mismatch %v, rejected %v", allowed, version, st.IsolationMismatch, st.Rejected)
				}
				asker := blobs.NewOnNet(blobs.Options{}, blobs.Net{Listen: tn.Listen, Dial: tn.Dial})
				_, err := asker.FirstMap(t.Context(), "", []netip.Addr{a4}, blobs.Peer{Addrs: []netip.Addr{b4}})
				if got := err == nil; got != (ingress && allowed) {
					t.Errorf("allowed %v, map %d: hands its map over %v", allowed, version, got)
				}
			}
			if err := b.node.Disconnect(t.Context()); err != nil {
				t.Fatal(err)
			}
			serves("disconnected", false)
		})
	}
}

func testWays() *engine.P2P {
	return engine.NewWorkerP2P(netmap.GenerateWireGuardKey(), nil, nostrBoard, nil, nil)
}
