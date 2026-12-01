package dataplane_test

import (
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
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
	eventually(t, "device-a's link to server-1 is up", func() bool { return a.engine.Status().Neighbors[0].Up })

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
