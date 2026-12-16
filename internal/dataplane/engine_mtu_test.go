package dataplane_test

import (
	"context"
	"errors"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// The overlay MTU follows the links that carry traffic: a link whose network MTU
// leaves less lowers it as soon as it comes up (here below IPv6's
// minimum, so the overlay drops IPv6 and says why), and once that link is
// gone the MTU goes back up, IPv6 with it, but only after the raise hold.
func TestTheOverlayMTUFollowsTheLinksUp(t *testing.T) {
	const hold = time.Second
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
	a.mtuHold = hold
	full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32

	s1.start(t, net)
	a.start(t, net)
	// Before any link is up the overlay runs at the smallest first
	// endpoint, server-2's; with server-1's link up alone it is raised.
	waitMTU(t, a, full, true)
	ping(t, a, s1.v6)

	s2.start(t, net)
	waitMTU(t, a, small, false)
	if st := a.engine.Status(); st.IPv6Off != dataplane.IPv6OffMTU {
		t.Fatalf("IPv6 off for %q, want %q", st.IPv6Off, dataplane.IPv6OffMTU)
	}
	ping(t, a, s1.v4)

	if err := s2.engine.Close(); err != nil {
		t.Fatal(err)
	}
	var down time.Time
	eventually(t, "device-a's link to server-2 closes", func() bool {
		for _, n := range a.engine.Status().Neighbors {
			if n.Node == path.NodeID(s2.id) && n.Up {
				return false
			}
		}
		down = time.Now()
		return true
	})
	waitMTU(t, a, full, true)
	if took := time.Since(down); took < hold-100*time.Millisecond {
		t.Fatalf("the MTU went back up %v after the small link closed, before the %v hold", took, hold)
	}
	ping(t, a, s1.v6)
}

// An Apply never raises the overlay MTU, even when the new map allows more:
// only the links' follower does, once the larger budget has held for the
// raise hold.
func TestAnApplyNeverRaisesTheOverlayMTU(t *testing.T) {
	const hold = time.Second
	net := memory.NewNetwork(memory.Datagram)
	a := newSpaceNode("device-a", 1, "")
	s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
	link(a, s1)
	a.section.Links[0].Endpoints[0].LinkMTU = 1300
	s1.section.Inbound[0].LinkMTU = 1300
	peer(a, s1, s1)
	peer(s1, a, a)
	a.mtuHold = hold
	full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
	s1.start(t, net)
	a.start(t, net)
	waitMTU(t, a, small, false)
	eventually(t, "device-a's link to server-1 is up", func() bool {
		st := a.engine.Status()
		return len(st.Neighbors) == 1 && st.Neighbors[0].Up
	})

	a.section.Links[0].Endpoints[0].LinkMTU = 0
	applied := time.Now()
	a.apply(t)
	if st := a.engine.Status(); st.MTU != small {
		t.Fatalf("MTU %d right after an Apply that allows %d, want %d until the hold has passed", st.MTU, full, small)
	}
	waitMTU(t, a, full, true)
	if took := time.Since(applied); took < hold-100*time.Millisecond {
		t.Fatalf("the MTU went up %v after the Apply, before the %v hold", took, hold)
	}
}

// A re-apply at a new MTU is not an Apply: LastApply and LastApplyError
// stay the last Apply's. One that fails is tried again after a backoff
// until it takes, so the overlay doesn't keep a larger MTU than its links
// carry.
func TestAFailedMTUChangeIsRetried(t *testing.T) {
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
	a.mtuHold = 100 * time.Millisecond
	a.ifc = &fakeInterface{}
	full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
	s1.start(t, net)
	a.start(t, net)
	waitMTU(t, a, full, true)
	last, ok := a.engine.LastApply()
	if !ok {
		t.Fatal("no Apply traced")
	}

	a.ifc.fail(2)
	s2.start(t, net)
	waitMTU(t, a, small, false)
	if n := len(a.ifc.calls()); n < 4 {
		t.Fatalf("%d interface calls, want the Apply's, the raise's, two that failed and the one that took", n)
	}
	if c := a.ifc.calls(); c[len(c)-1].MTU != small {
		t.Fatalf("the interface's last MTU %d, want %d", c[len(c)-1].MTU, small)
	}
	tr, _ := a.engine.LastApply()
	if st := a.engine.Status(); st.LastApplyError != "" || !tr.Started.Equal(last.Started) {
		t.Fatalf("last Apply error %q, trace started %v; want none, and the Apply's trace (%v)", st.LastApplyError, tr.Started, last.Started)
	}
}

func waitMTU(t *testing.T, nd *node, mtu int, ipv6 bool) {
	t.Helper()
	eventually(t, nd.name+"'s overlay MTU", func() bool {
		st := nd.engine.Status()
		return st.MTU == mtu && st.IPv6 == ipv6
	})
}

// eventually polls cond every 10 ms until it holds, for up to wait.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, wait)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// After an Apply that failed, the links' follower still lowers the
// overlay MTU when a link with a smaller budget takes traffic (what the
// overlay sends past it is lost), but never raises it: that waits for an
// Apply that applies whole.
func TestAfterAFailedApplyTheMTUIsOnlyLowered(t *testing.T) {
	const hold = 100 * time.Millisecond
	net := memory.NewNetwork(memory.Datagram)
	a := newSpaceNode("device-a", 1, "")
	s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
	s2 := newSpaceNode("server-2", 3, "192.0.2.3:4500")
	link(a, s1)
	link(a, s2)
	a.section.Links[1].Endpoints[0].LinkMTU = 1300
	s2.section.Inbound[0].LinkMTU = 1300
	a.mtuHold = hold
	a.ifc = &fakeInterface{}
	full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
	s1.start(t, net)
	a.start(t, net)
	waitMTU(t, a, full, true)

	a.ifc.fail(1)
	if err := a.engine.Apply(context.Background(), a.section); err == nil {
		t.Fatal("the Apply succeeded, want its interface step to fail")
	}
	s2.start(t, net)
	waitMTU(t, a, small, false)

	if err := s2.engine.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "device-a's link to server-2 closes", func() bool {
		for _, n := range a.engine.Status().Neighbors {
			if n.Node == path.NodeID(s2.id) && n.Up {
				return false
			}
		}
		return true
	})
	time.Sleep(5 * hold)
	if st := a.engine.Status(); st.MTU != small {
		t.Fatalf("MTU %d after the small link closed, want %d kept until an Apply applies whole", st.MTU, small)
	}
	a.apply(t)
	waitMTU(t, a, full, true)
}

// An Apply while no link carries traffic leaves the overlay MTU as it is,
// even when the new map's links start lower: the links' follower lowers it
// once such a link takes traffic.
func TestAnApplyWithNoLinkUpKeepsTheMTU(t *testing.T) {
	net := memory.NewNetwork(memory.Datagram)
	a := newSpaceNode("device-a", 1, "")
	s1 := newSpaceNode("server-1", 2, "192.0.2.2:4500")
	link(a, s1)
	a.mtuHold = 100 * time.Millisecond
	full := dataplane.DefaultLinkMTU - 48 - path.HeaderSize - 32
	s1.start(t, net)
	a.start(t, net)
	waitMTU(t, a, full, true)
	if err := s1.engine.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "device-a's link to server-1 closes", func() bool {
		st := a.engine.Status()
		return len(st.Neighbors) == 0 || !st.Neighbors[0].Up
	})

	a.section.Links[0].Endpoints[0].LinkMTU = 1300
	a.apply(t)
	if st := a.engine.Status(); st.MTU != full {
		t.Fatalf("MTU %d after an Apply with no link up, want %d as before", st.MTU, full)
	}
}

// flaky is a datagram transport of its own name on a memory network:
// dials are refused while refuse is set, and with killAfter set each
// link it dials closes that long after, as when a censor kills a udp
// endpoint's traffic a moment after it starts.
type flaky struct {
	transport.Transport
	net       *memory.Network
	refuse    atomic.Bool
	killAfter atomic.Int64 // nanoseconds; 0: links live
}

func newFlaky(net *memory.Network) *flaky { return &flaky{Transport: net, net: net} }

func (f *flaky) Name() string              { return "flaky" }
func (f *flaky) Dialer() transport.Dialer  { return f }
func (f *flaky) refuseDials(on bool)       { f.refuse.Store(on) }
func (f *flaky) killLinks(d time.Duration) { f.killAfter.Store(int64(d)) }

func (f *flaky) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if f.refuse.Load() {
		return nil, errors.New("flaky: refused")
	}
	l, err := f.net.Dial(ctx, endpoint, cfg)
	if d := f.killAfter.Load(); err == nil && d > 0 {
		time.AfterFunc(time.Duration(d), func() { _ = l.Close() })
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

// A device on a fallback keeps trying its first endpoint, whose link
// comes up and is killed every round before it proves itself: through
// the path layer and the engine, that link never lowers the overlay MTU
// at either end. Once the endpoint keeps its link, traffic moves there
// and both ends lower the MTU to its budget at once, whichever end leads
// (the device dials with the lower id, or the higher: then it follows).
func TestAPreferredEndpointDyingEveryRoundNeverLowersTheMTU(t *testing.T) {
	for _, c := range []struct {
		name string
		id   byte
	}{{"the dialer leads", 1}, {"the dialer follows", 9}} {
		t.Run(c.name, func(t *testing.T) {
			net := memory.NewNetwork(memory.Datagram)
			fl := newFlaky(net)
			fl.refuseDials(true)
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
				nd.more, nd.mtuHold = []transport.Transport{fl}, 100*time.Millisecond
			}
			dev.paths = func(o *path.Options) {
				o.PreferRetry = path.Range{Min: 20 * time.Millisecond, Max: 100 * time.Millisecond}
				o.PreferProof = 400 * time.Millisecond
			}
			full, small := dataplane.DefaultLinkMTU-48-path.HeaderSize-32, 1300-48-path.HeaderSize-32
			srv.start(t, net)
			srv.serveFlaky(t, fl, "192.0.2.5:4501")
			dev.start(t, net)
			waitMTU(t, dev, full, true)
			waitMTU(t, srv, full, true)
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
					}
				}
			}()
			defer func() { close(stop); <-pinged }()

			fl.killLinks(150 * time.Millisecond)
			fl.refuseDials(false)
			candidates := 0
			for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				for _, nd := range []*node{dev, srv} {
					if st := nd.engine.Status(); st.MTU != full {
						t.Fatalf("%s's MTU %d while the first endpoint's links die before they prove themselves, want %d", nd.name, st.MTU, full)
					}
				}
				for _, n := range dev.engine.Status().Neighbors {
					for _, l := range n.Links {
						if l.Dialed && l.Endpoint == 0 && l.Up {
							candidates++
						}
					}
				}
			}
			if candidates == 0 {
				t.Fatal("no link to the first endpoint came up: the test proves nothing")
			}

			fl.killLinks(0)
			waitMTU(t, dev, small, false)
			moved := time.Now()
			waitMTU(t, srv, small, false)
			// The fallback stays open 4 s (10·PreferProof): the server
			// follows the traffic, not the fallback's close.
			if took := time.Since(moved); took > 2*time.Second {
				t.Fatalf("the server's MTU went down %v after the device's, want under 2 s", took)
			}
		})
	}
}
