package dataplane_test

import (
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// A node with egress on, run where its network stack forwards
// (EngineConfig.ClosedOff: a worker), writes its peers' internet traffic to
// its TUN; here its stack answers for the internet. Egress off, or the
// engine not closed off, and the same
// traffic is dropped as not the node's own.
func TestAnExitForwardsItsPeersInternetTraffic(t *testing.T) {
	internet4, internet6 := netip.MustParseAddr("192.0.2.80"), netip.MustParseAddr("2001:db8::80")
	for _, tc := range []struct {
		name              string
		egress, closedOff bool
	}{
		{"egress on", true, true},
		{"egress off", false, true},
		{"not closed off", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				net := memory.NewNetwork(memory.Datagram)
				a, s, b := m0()
				withChain(t, a, s, "default -> chain:exit2")
				exitServer(s, tc.egress)
				s.closedOff = tc.closedOff
				for _, nd := range []*node{s, a, b} {
					nd.start(t, net)
				}
				ping(t, a, s.v4) // the session is up
				exit := tc.egress && tc.closedOff
				if st := s.engine.Status(); st.Exit != exit {
					t.Fatalf("status Exit %v, want %v", st.Exit, exit)
				}
				for _, dst := range []netip.Addr{internet4, internet6} {
					if got := tryPing(a, dst, time.Second); got != exit {
						t.Errorf("ping %s through the exit: answered %v, want %v", dst, got, exit)
					}
				}
				if st := s.engine.Status().Router; exit && st.Forwarded == 0 || !exit && (st.NotLocal == 0 || st.Forwarded != 0) {
					t.Errorf("router counters %+v", st)
				}
			})
		})
	}
}

// outlet is an internet that answers pings, for as long as the engine has it on.
type outlet struct {
	mu     sync.Mutex
	config dataplane.OutletConfig
}

func (o *outlet) Update(c dataplane.OutletConfig) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.config = c
}

func (o *outlet) now() dataplane.OutletConfig {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.config
}

func (o *outlet) Send(bufs [][]byte, offset int) {
	c := o.now()
	for _, b := range bufs {
		if reply, ok := packettest.Reply(b[offset:]); ok && c.Answer != nil {
			go c.Answer(reply)
		}
	}
}

// A machine that somebody works on gives its peers' internet traffic to its outlet, nothing of
// it to its own network stack, and no outlet runs without egress or an engine.
func TestAnExitThatSomebodyWorksOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		withChain(t, a, s, "default -> chain:exit2")
		exitServer(s, true)
		o := &outlet{}
		s.outlet = o
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		internet := []netip.Addr{netip.MustParseAddr("192.0.2.80"), netip.MustParseAddr("2001:db8::80")}
		for _, dst := range internet {
			ping(t, a, dst)
		}
		if st := s.engine.Status(); !st.Exit || st.Router.Delivered != 0 {
			t.Errorf("status: exit %v, %d packets to the machine's own stack", st.Exit, st.Router.Delivered)
		}
		c := o.now()
		if !slices.Equal(c.Addresses, []netip.Addr{s.v4, s.v6}) || !slices.Equal(c.Networks, []netip.Prefix{space4, space6}) || c.MTU != s.engine.Status().MTU {
			t.Errorf("the outlet has %+v", c)
		}
		if want := [][]netip.Addr{{a.v4, a.v6}, {b.v4, b.v6}}; !slices.EqualFunc(c.Peers, want, slices.Equal) {
			t.Errorf("the outlet's peers are %v, want %v", c.Peers, want)
		}

		s.section.Node.Egress = false
		s.apply(t)
		if s.engine.Status().Exit || len(o.now().Addresses) != 0 || tryPing(a, internet[0], time.Second) {
			t.Error("with egress off it is still an exit")
		}
		s.section.Node.Egress = true
		s.apply(t)
		ping(t, a, internet[0])
		if err := s.engine.Close(); err != nil {
			t.Fatal(err)
		}
		if len(o.now().Addresses) != 0 {
			t.Error("the outlet outlives the engine")
		}
	})
}

// Turning egress off under a running exit stops the forwarding at once.
func TestEgressOffStopsForwarding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, _ := m0()
		withChain(t, a, s, "default -> chain:exit2")
		exitServer(s, true)
		s.closedOff = true
		for _, nd := range []*node{s, a} {
			nd.start(t, net)
		}
		internet := netip.MustParseAddr("192.0.2.80")
		ping(t, a, internet)
		s.section.Node.Egress = false
		s.apply(t)
		if s.engine.Status().Exit {
			t.Fatal("still an exit with egress off")
		}
		if tryPing(a, internet, time.Second) {
			t.Fatal("the exit forwarded with egress off")
		}
	})
}

// exitServer makes s a server that devices dial, with egress as given.
func exitServer(s *node, egress bool) {
	n := &s.section.Node
	n.Ingress, n.Egress = true, egress
}

// The map says who only comes for the exit, and the next map says otherwise, on engines that
// run: the mark holds from the moment it comes, in a section too that can't run here.
func TestAPeerThatOnlyComesForTheExitReachesItOnceTheyTalk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		net := memory.NewNetwork(memory.Datagram)
		a, s, b := m0()
		exitServer(s, true)
		for _, nd := range []*node{s, a, b} {
			nd.start(t, net)
		}
		reach := func(when string, want bool) {
			t.Helper()
			for _, dst := range []netip.Addr{s.v4, s.v6} {
				if got := tryPing(a, dst, time.Second); got != want {
					t.Errorf("%s: device-a reaches %s: %v, want %v", when, dst, got, want)
				}
			}
			for _, dst := range []netip.Addr{a.v4, a.v6} {
				if got := tryPing(s, dst, time.Second); got != want {
					t.Errorf("%s: the exit reaches %s: %v, want %v", when, dst, got, want)
				}
			}
			ping(t, b, s.v4)
			ping(t, a, b.v4) // through the exit's machine, to somebody else
		}
		mark := func(on bool) { s.section.Peers[0].ExitOnly = on }
		reach("they talk", true)
		mark(true)
		s.apply(t)
		reach("only for the exit", false)
		mark(false)
		s.apply(t)
		reach("they talk again", true)

		mark(true)
		whole := s.section.Node.MaxOverlayMTU
		s.section.Node.MaxOverlayMTU = 1
		if err := s.engine.Apply(t.Context(), s.section); err == nil {
			t.Fatal("the section ran")
		}
		reach("in a section that can't run", false)
		s.section.Node.MaxOverlayMTU = whole
		s.apply(t)
		reach("in the same section, whole", false)
	})
}
