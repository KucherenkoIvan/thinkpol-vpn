package dataplane_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The overlay MTU follows the links that carry traffic: a link whose network MTU
// leaves less lowers it as soon as it comes up (here below IPv6's
// minimum, so the overlay drops IPv6 and says why), and once that link is
// gone the MTU goes back up, IPv6 with it, but only after the raise hold.
func TestTheOverlayMTUFollowsTheLinksUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newSpaceNode("device-a", 1, "")
		s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
		s2 := newSpaceNode("server-2", 3, "192.0.2.3:4500")
		link(a, s1)
		link(a, s2)
		// The map says the network under device-a's link to server-2 carries
		// 1300 bytes: 1300 − 48 − 26 − 32 for the overlay.
		a.section.Links[1].Endpoints[0].LinkMTU = 1300
		s2.section.Inbound[0].LinkMTU = 1300
		peer(a, s1, s1)
		peer(a, s2, s2)
		peer(s1, a, a)
		peer(s2, a, a)
		full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32

		s1.start(t, net)
		a.start(t, net)
		// Before any link is up the overlay runs at the smallest first
		// endpoint, server-2's; with server-1's link up alone it is raised.
		hasMTU(t, a, small, false)
		bubble.Pass(raiseHold + linksSettle)
		hasMTU(t, a, full, true)
		ping(t, a, s1.v6)

		s2.start(t, net)
		bubble.Pass(linksSettle)
		hasMTU(t, a, small, false)
		if st := a.engine.Status(); st.IPv6Off != dataplane.IPv6OffMTU {
			t.Fatalf("IPv6 off for %q, want %q", st.IPv6Off, dataplane.IPv6OffMTU)
		}
		ping(t, a, s1.v4)

		if err := s2.engine.Close(); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(linksSettle)
		if a.linkUp(s2) {
			t.Fatal("device-a's link to a closed server-2 is up")
		}
		bubble.Pass(raiseHold - linksSettle)
		hasMTU(t, a, small, false) // the hold hasn't passed
		bubble.Pass(linksSettle)
		hasMTU(t, a, full, true)
		ping(t, a, s1.v6)
	})
}

// An Apply never raises the overlay MTU, even when the new map allows more:
// only the links' follower does, once the larger budget has held for the
// raise hold.
func TestAnApplyNeverRaisesTheOverlayMTU(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newSpaceNode("device-a", 1, "")
		s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
		link(a, s1)
		a.section.Links[0].Endpoints[0].LinkMTU = 1300
		s1.section.Inbound[0].LinkMTU = 1300
		peer(a, s1, s1)
		peer(s1, a, a)
		full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
		s1.start(t, net)
		a.start(t, net)
		bubble.Pass(linksSettle)
		hasMTU(t, a, small, false)
		if !a.linkUp(s1) {
			t.Fatal("device-a's link to server-1 is down")
		}

		a.section.Links[0].Endpoints[0].LinkMTU = 0
		a.apply(t)
		bubble.Pass(raiseHold - time.Millisecond)
		hasMTU(t, a, small, false)
		bubble.Pass(linksSettle)
		hasMTU(t, a, full, true)
	})
}

// A re-apply at a new MTU is not an Apply: LastApply and LastApplyError
// stay the last Apply's. One that fails is tried again after a backoff
// until it takes, so the overlay doesn't keep a larger MTU than its links
// carry.
func TestAFailedMTUChangeIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newSpaceNode("device-a", 1, "")
		s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
		s2 := newSpaceNode("server-2", 3, "192.0.2.3:4500")
		link(a, s1)
		link(a, s2)
		a.section.Links[1].Endpoints[0].LinkMTU = 1300
		s2.section.Inbound[0].LinkMTU = 1300
		peer(a, s1, s1)
		peer(a, s2, s2)
		peer(s1, a, a)
		peer(s2, a, a)
		a.ifc = &fakeInterface{}
		full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
		s1.start(t, net)
		a.start(t, net)
		bubble.Pass(raiseHold + linksSettle)
		hasMTU(t, a, full, true)
		last, ok := a.engine.LastApply()
		if !ok {
			t.Fatal("no Apply traced")
		}

		a.ifc.fail(2)
		s2.start(t, net)
		bubble.Pass(linksSettle + 5*time.Second) // with two retries
		hasMTU(t, a, small, false)
		if c := called(t, a.ifc, 6, "the Apply's, the TUN's first link event's, the raise's, two that failed and the one that took"); c[5].MTU != small {
			t.Fatalf("the interface's last MTU %d, want %d", c[5].MTU, small)
		}
		tr, _ := a.engine.LastApply()
		if st := a.engine.Status(); st.LastApplyError != "" || !tr.Started.Equal(last.Started) {
			t.Fatalf("last Apply error %q, trace started %v; want none, and the Apply's trace (%v)", st.LastApplyError, tr.Started, last.Started)
		}
	})
}

// linksSettle is longer than a node's links take to come up, or to close once
// their far end is silent (fastPaths), and shorter than the raise hold.
const linksSettle = 4 * time.Second

const raiseHold = dataplane.DefaultMTURaiseHold

func hasMTU(t *testing.T, nd *node, mtu int, ipv6 bool) {
	t.Helper()
	if st := nd.engine.Status(); st.MTU != mtu || st.IPv6 != ipv6 {
		t.Fatalf("%s's overlay MTU %d (IPv6 %v), want %d (%v)", nd.name, st.MTU, st.IPv6, mtu, ipv6)
	}
}

func (nd *node) linkUp(to *node) bool {
	return slices.ContainsFunc(nd.engine.Status().Neighbors, func(n path.NeighborStatus) bool {
		return n.Node == path.NodeID(to.id) && n.State == path.Up
	})
}

// After an Apply that failed, the links' follower still lowers the
// overlay MTU when a link with a smaller budget takes traffic (what the
// overlay sends past it is lost), but never raises it: that waits for an
// Apply that applies whole.
func TestAfterAFailedApplyTheMTUIsOnlyLowered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newSpaceNode("device-a", 1, "")
		s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
		s2 := newSpaceNode("server-2", 3, "192.0.2.3:4500")
		link(a, s1)
		link(a, s2)
		a.section.Links[1].Endpoints[0].LinkMTU = 1300
		s2.section.Inbound[0].LinkMTU = 1300
		a.ifc = &fakeInterface{}
		full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
		s1.start(t, net)
		a.start(t, net)
		bubble.Pass(raiseHold + linksSettle)
		hasMTU(t, a, full, true)

		a.ifc.fail(1)
		if err := a.engine.Apply(context.Background(), a.section); err == nil {
			t.Fatal("the Apply succeeded, want its interface step to fail")
		}
		s2.start(t, net)
		bubble.Pass(linksSettle)
		hasMTU(t, a, small, false)

		if err := s2.engine.Close(); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(5 * raiseHold)
		if a.linkUp(s2) {
			t.Fatal("device-a's link to a closed server-2 is up")
		}
		hasMTU(t, a, small, false) // kept until an Apply applies whole
		a.apply(t)
		bubble.Pass(raiseHold)
		hasMTU(t, a, full, true)
	})
}

// An Apply while no link carries traffic leaves the overlay MTU as it is,
// even when the new map's links start lower: the links' follower lowers it
// once such a link takes traffic.
func TestAnApplyWithNoLinkUpKeepsTheMTU(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a := newSpaceNode("device-a", 1, "")
		s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
		link(a, s1)
		full := dataplane.DefaultLinkMTU - 48 - path.HeaderSize - 32
		s1.start(t, net)
		a.start(t, net)
		bubble.Pass(raiseHold + linksSettle)
		hasMTU(t, a, full, true)
		if err := s1.engine.Close(); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(linksSettle)
		if a.linkUp(s1) {
			t.Fatal("device-a's link to a closed server-1 is up")
		}

		a.section.Links[0].Endpoints[0].LinkMTU = 1300
		a.apply(t)
		if st := a.engine.Status(); st.MTU != full {
			t.Fatalf("MTU %d after an Apply with no link up, want %d as before", st.MTU, full)
		}
	})
}

// flaky is a datagram transport of its own name on a memory network that
// refuses dials while refuse is set.
type flaky struct {
	transport.Transport
	net    *memory.Network
	refuse atomic.Bool
	dialed chan struct{} // hears of the first link
}

func (f *flaky) Name() string             { return "flaky" }
func (f *flaky) Dialer() transport.Dialer { return f }

func (f *flaky) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if f.refuse.Load() {
		return nil, errors.New("flaky: refused")
	}
	l, err := f.net.Dial(ctx, endpoint, cfg)
	if err == nil {
		select {
		case f.dialed <- struct{}{}:
		default:
		}
	}
	return l, err
}

// serveFlaky makes nd accept its section's flaky links at addr.
func (nd *node) serveFlaky(t *testing.T, f *flaky, addr string) {
	t.Helper()
	l, err := f.net.Listen(context.Background(), transport.ListenConfig{Address: addr}, transport.Admission{Peers: nd.engine.Inbound(f.Name())})
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = nd.engine.Serve(f.Name(), l)
	}()
	t.Cleanup(func() { _ = l.Close(); <-served })
}

// When a device's traffic moves from a fallback to its first endpoint, both
// ends lower the MTU to that link's budget at once, the fallback still open,
// whichever end leads (the device dials with the lower id, or the higher: then
// it follows).
func TestAReturnLowersTheMTUAtBothEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		id   byte
	}{{"the dialer leads", 1}, {"the dialer follows", 9}} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				net := memory.NewNetwork(memory.Datagram)
				fl := &flaky{Transport: net, net: net, dialed: make(chan struct{}, 1)}
				fl.refuse.Store(true)
				dev := newSpaceNode("device", c.id, "")
				srv := newSpaceNode("server", 5, "192.0.2.5:4500")
				link(dev, srv)
				dev.section.Links[0].Endpoints = append([]netmap.Endpoint{{
					Transport: "flaky", Address: netip.MustParseAddrPort("192.0.2.5:4501"), Credential: []byte("flaky"), LinkMTU: 1300,
				}}, dev.section.Links[0].Endpoints...)
				srv.section.Inbound = append(srv.section.Inbound, netmap.InboundLink{Peer: dev.id, Transport: "flaky", Credential: []byte("flaky"), LinkMTU: 1300})
				peer(dev, srv, srv)
				peer(srv, dev, dev)
				for _, nd := range []*node{dev, srv} {
					nd.more = []transport.Transport{fl}
				}
				full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
				srv.start(t, net)
				srv.serveFlaky(t, fl, "192.0.2.5:4501")
				dev.start(t, net)
				bubble.Pass(raiseHold + linksSettle)
				hasMTU(t, dev, full, true)
				hasMTU(t, srv, full, true)
				stop := make(chan struct{})
				pinged := make(chan struct{})
				go func() {
					defer close(pinged)
					for {
						select {
						case <-stop:
							return
						default:
							tryPing(dev, srv.v4, 100*time.Millisecond)
							bubble.Sleep(100 * time.Millisecond)
						}
					}
				}()
				defer func() { close(stop); <-pinged }()

				fl.refuse.Store(false)
				<-fl.dialed
				// The fallback stays open 10 s: both follow the traffic, not the
				// fallback's close.
				bubble.Pass(2 * time.Second)
				hasMTU(t, dev, small, false)
				hasMTU(t, srv, small, false)
			})
		})
	}
}

// sized is flaky with a largest packet that it learns late, as a program's transport.
type sized struct {
	*flaky
	max atomic.Int64
}

func (s *sized) Dialer() transport.Dialer { return s }
func (s *sized) MaxSendMTU() int          { return int(s.max.Load()) }

// A transport that says only once it runs how large a packet it carries gets no larger
// ones from then on.
func TestTheMTUFollowsATransportThatSaysItsLargestPacketLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		late := &sized{flaky: &flaky{Transport: net, net: net, dialed: make(chan struct{}, 1)}}
		late.refuse.Store(true)
		dev := newSpaceNode("device", 1, "")
		srv := newSpaceNode("server", 5, "192.0.2.5:4500")
		link(dev, srv)
		dev.section.Links[0].Endpoints = []netmap.Endpoint{{Transport: "flaky", Address: netip.MustParseAddrPort("192.0.2.5:4501"), Credential: []byte("flaky")}}
		srv.section.Inbound = []netmap.InboundLink{{Peer: dev.id, Transport: "flaky", Credential: []byte("flaky")}}
		peer(dev, srv, srv)
		peer(srv, dev, dev)
		dev.more, srv.more = []transport.Transport{late}, []transport.Transport{late}
		srv.start(t, net)
		srv.serveFlaky(t, late.flaky, "192.0.2.5:4501")
		dev.start(t, net)
		bubble.Pass(linksSettle)
		hasMTU(t, dev, dataplane.DefaultLinkMTU-48-path.HeaderSize-32, true)

		late.max.Store(1300)
		late.refuse.Store(false)
		<-late.dialed
		bubble.Pass(linksSettle)
		hasMTU(t, dev, 1300-48-path.HeaderSize-32, false)
		hasMTU(t, srv, 1300-48-path.HeaderSize-32, false)
	})
}
