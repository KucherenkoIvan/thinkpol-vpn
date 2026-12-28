package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p/tunnel"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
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
		b.tunnel(t, ConnectionRunning)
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

func testWays() *p2pLinks {
	return newP2PLinks(netmap.GenerateWireGuardKey(), nil, p2p.Options{})
}

var (
	testSTUN  = netip.MustParseAddrPort("198.51.100.1:3478")
	testRelay = netmap.NostrRelay{URL: "wss://relay.example.net", Address: netip.MustParseAddrPort("198.51.100.2:443")}
)

// p2pSection is a's, whose link to b by udp and p2p a dials (or b does), in a
// space that has both keys on.
func p2pSection(dials bool) netmap.Section {
	b := netmap.NodeID{2}
	s := netmap.Section{
		Node: netmap.NodeSettings{IPv4Network: netip.MustParsePrefix("10.213.77.0/24")},
		Peers: []netmap.Peer{{ID: b, WireGuardKey: netmap.GenerateWireGuardKey().Public(), Addresses: []netip.Addr{netip.MustParseAddr("10.213.77.2")},
			Paths: []netmap.Path{{FirstHop: b}, {FirstHop: netmap.NodeID{1}}}}},
		Outside: netmap.Outside{STUN: []netip.AddrPort{testSTUN}, NostrRelays: []netmap.NostrRelay{testRelay}},
	}
	if dials {
		s.Links = []netmap.Link{{Peer: b, Endpoints: []netmap.Endpoint{{Transport: p2p.Name}, {Transport: udp.Name, Address: netip.MustParseAddrPort("192.0.2.1:443")}}}}
	} else {
		s.Inbound = []netmap.InboundLink{{Peer: b, Transport: p2p.Name}}
	}
	return s
}

func (d *p2pLinks) run(s netmap.Section, up func(netmap.NodeID) bool) *p2pPlan {
	d.cur = &p2pPlan{section: s, outside: outsideOf(s), tunnel: tunnel.Paths{Peers: s.Peers, LinkUp: up},
		handshakes: func() map[netmap.NodeID]time.Time { return nil }}
	return d.cur
}

func TestAFarEndsAnswerIsChecked(t *testing.T) {
	d := testWays()
	d.run(p2pSection(true), func(netmap.NodeID) bool { return true }).tunnel.Ask = func(context.Context, netip.Addr, p2p.Request) (p2p.Answer, error) {
		return p2p.Answer{Addrs: aps("10.213.77.9:5000", "192.0.2.7:5000", "127.0.0.1:5000", "192.0.2.7:22")}, nil
	}
	a, err := d.options.Tunnel.Ask(t.Context(), netip.MustParseAddr("10.213.77.2"), p2p.Request{})
	if err != nil || !slices.Equal(a.Addrs, aps("192.0.2.7:5000")) {
		t.Errorf("%v, %v", a.Addrs, err)
	}
	for _, c := range d.options.Others {
		if _, ok := c.(usableOnly); !ok {
			t.Errorf("%T's answers aren't checked", c)
		}
	}
}

// Nobody would come: a peer that may sleep listens at no meeting place.
func TestASleepingPeerIsNotLookedForAtAMeetingPlace(t *testing.T) {
	d, s := testWays(), p2pSection(true)
	for _, sleeps := range []bool{false, true} {
		s.Peers[0].Sleeps = sleeps
		d.run(s, func(netmap.NodeID) bool { return false })
		if ready := d.options.Others[0].Ready(s.Peers[0].Addresses[0]); ready == sleeps {
			t.Errorf("sleeps %v: looked for %v", sleeps, ready)
		}
	}
}

// Without p2p in the member's order, or with the server off, nothing dials it over p2p,
// which the last way needs, it isn't looked for at a meeting place, and nobody outside
// the space is asked.
func TestAP2PLinkTheMemberDoesntWantIsNotOpened(t *testing.T) {
	d, s := testWays(), p2pSection(true)
	b := s.Peers[0]
	s.Links = append(s.Links, netmap.Link{Peer: netmap.NodeID{1}, Endpoints: []netmap.Endpoint{{Transport: udp.Name}}})
	for _, c := range []struct {
		choice TransportChoice
		opens  bool
	}{{TransportChoice{}, true}, {TransportChoice{Order: []string{p2p.Name}}, true}, {TransportChoice{Order: []string{udp.Name}}, false}, {TransportChoice{Off: true}, false}} {
		dialed := domain.TransportChoices{b.ID: c.choice}.Dialed(s)
		p := d.run(dialed, func(netmap.NodeID) bool { return false })
		if got := slices.ContainsFunc(dialed.Links, hasP2P); got != c.opens {
			t.Errorf("%+v: dialed over p2p %v", c.choice, got)
		}
		if got := d.options.Others[0].Ready(b.Addresses[0]); got != c.opens {
			t.Errorf("%+v: looked for at a meeting place %v", c.choice, got)
		}
		if got := len(p.outside.STUN)+len(p.outside.NostrRelays) > 0; got != c.opens {
			t.Errorf("%+v: turns outside the space %v", c.choice, got)
		}
	}
}

// A Nostr relay may hold a note back for minutes.
func TestALateNoteLeavesALinkAlone(t *testing.T) {
	d, b := testWays(), netmap.NodeID{2}
	up := true
	d.run(p2pSection(false), func(n netmap.NodeID) bool { return up && n == b })
	if _, err := d.answerNote(t.Context(), b, p2p.Request{}); !errors.Is(err, errLinked) {
		t.Errorf("linked: %v", err)
	}
	if _, err := d.answer(t.Context(), b, p2p.Request{}); errors.Is(err, errLinked) {
		t.Error("a request by the tunnel is refused, which is how a better link opens")
	}
	up = false
	if _, err := d.answerNote(t.Context(), b, p2p.Request{}); errors.Is(err, errLinked) {
		t.Error("refused without a link")
	}
}

// Nobody outside the space is known to any part of a node while the keys are off, or
// where no link needs them.
func TestWhoIsAskedOutsideTheSpace(t *testing.T) {
	reg := buildTransports()
	peer := netip.MustParseAddr("10.213.77.2")
	for name, tc := range map[string]struct {
		change      func(s *netmap.Section)
		stun, relay bool
	}{
		"both on":   {func(*netmap.Section) {}, true, true},
		"both off":  {func(s *netmap.Section) { s.Outside = netmap.Outside{} }, false, false},
		"only STUN": {func(s *netmap.Section) { s.Outside.NostrRelays = nil }, true, false},
		"no p2p link": {func(s *netmap.Section) {
			s.Inbound = nil
			for i := range s.Links {
				s.Links[i].Endpoints = s.Links[i].Endpoints[1:]
			}
		}, false, false},
		"a link dials the Nostr relay by the egress interface": {func(s *netmap.Section) {
			s.Links = append(s.Links, netmap.Link{Peer: netmap.NodeID{3}, Endpoints: []netmap.Endpoint{{Transport: reality.Name, Address: testRelay.Address, ByEgressInterface: true}}})
		}, true, false},
	} {
		for _, dialing := range []bool{true, false} {
			s := p2pSection(dialing)
			tc.change(&s)
			d := testWays()
			d.run(s, func(netmap.NodeID) bool { return false })
			var want []firewall.LearnedWay
			if tc.stun {
				want = append(want, firewall.LearnedWay{To: testSTUN})
			}
			if tc.relay {
				want = append(want, firewall.LearnedWay{TCP: true, To: testRelay.Address})
			}
			if got := d.outsideWays(); !slices.Equal(got, want) {
				t.Errorf("%s: a Mac opens %v, want %v", name, got, want)
			}
			var allowed []firewall.LearnedWay
			for _, x := range workerDials(s, reg, true) {
				if !x.ByEgressInterface && x.Address.Addr() != netip.MustParseAddr("192.0.2.1") {
					allowed = append(allowed, firewall.LearnedWay{TCP: x.Network == "tcp", To: x.Address})
				}
			}
			if !slices.Equal(allowed, want) {
				t.Errorf("%s: a worker may dial %v, want %v", name, allowed, want)
			}
			if n := len(d.observers()[1]); (n > 0) != tc.stun {
				t.Errorf("%s: %d STUN servers asked", name, n)
			}
			if got, want := d.options.Others[0].Ready(peer), tc.relay && dialing; got != want {
				t.Errorf("%s, dialing %v: a meeting place is ready: %v", name, dialing, got)
			}
		}
	}
}

func TestAServerListensWhileANodeIsMissing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dialed, dials atomic.Int32
		d := testWays()
		d.dial = func(ctx context.Context, _, address string) (net.Conn, error) {
			if address != testRelay.Address.String() {
				t.Errorf("dialed %s", address)
			}
			dialed.Add(1)
			dials.Add(1)
			defer dialed.Add(-1)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithCancel(t.Context())
		go d.listenWhileMissing(ctx)
		b, relay := netmap.NodeID{2}, netmap.NodeID{1}
		type state struct {
			up        netmap.NodeID
			handshake time.Duration // ago; 0: never
			section   netmap.Section
		}
		set := func(s state) {
			d.mu.Lock()
			defer d.mu.Unlock()
			at := time.Now().Add(-s.handshake)
			d.run(s.section, func(n netmap.NodeID) bool { return n == s.up }).handshakes = func() map[netmap.NodeID]time.Time {
				if s.handshake == 0 {
					return nil
				}
				return map[netmap.NodeID]time.Time{b: at}
			}
		}
		listens := func(what string, want bool) {
			t.Helper()
			bubble.Pass(6 * time.Second)
			// A hanging dial is given up and made again.
			if !want {
				bubble.Pass(missingFor)
			}
			if got := dialed.Load() > 0; got != want {
				t.Errorf("%s: listens %v", what, got)
			}
		}
		on := p2pSection(false)
		off := on
		off.Outside = netmap.Outside{}
		listens("stopped", false)
		set(state{section: on})
		listens("no link at all", true)
		dials.Store(0)
		bubble.Pass(time.Minute)
		if n := dials.Load(); n > 6 {
			t.Errorf("dialed %d times in a minute: it begins anew at each look", n)
		}
		set(state{section: on, up: b})
		listens("linked", false)
		set(state{section: on, up: relay, handshake: 4 * time.Minute})
		listens("nothing heard of it through the servers", true)
		set(state{section: on, up: relay, handshake: time.Second})
		bubble.Pass(2 * missingEvery)
		if dialed.Load() == 0 {
			t.Error("stopped at once")
		}
		listens("connected through the servers", false)
		set(state{section: off})
		listens("off", false)
		set(state{section: p2pSection(true)})
		listens("this end dials", false)
		set(state{section: on})
		listens("no link again", true)
		cancel()
		synctest.Wait()
		if dialed.Load() > 0 {
			t.Error("listens on")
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
		dp.membership = membershipOf(t, s.verified(t, 1), s.b, false, allowed)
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
					c.Allowed = Allowed{Transports: []string{memory.Name, p2p.Name}, Ingress: allowed, Relay: allowed}
					plat.BlobNet = blobs.Net{Listen: tn.Listen, Dial: tn.Dial}
				},
				node: func(n *Node) {
					n.p2p.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
						dials.Add(1)
						<-ctx.Done()
						return nil, ctx.Err()
					}
				},
			})
			serves := func(what string, want bool) {
				t.Helper()
				bubble.Pass(time.Second)
				dials.Store(0)
				bubble.Pass(missingFor)
				if got := dials.Load() > 0; got != want {
					t.Errorf("allowed %v, %s: listens at the meeting place %v", allowed, what, got)
				}
				if got := !b.node.p2p.options.Quiet(); got != want {
					t.Errorf("allowed %v, %s: keeps its ways open %v", allowed, what, got)
				}
			}
			for version, ingress := range []bool{2: false, 3: true, 4: false, 5: true} {
				if version < 2 {
					continue
				}
				b.maps <- s.buildEditing(t, uint64(version), s.b, func(sec *netmap.Section) {
					sec.Node.Ingress, sec.Node.Relay = ingress, ingress
					sec.Inbound = []netmap.InboundLink{{Peer: s.a.ID, WithoutIngress: true, Transport: p2p.Name, Credential: s.secret}}
					sec.Outside.NostrRelays = []netmap.NostrRelay{testRelay}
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

// Two devices behind one router meet in the house, where a server's way never leads.
func TestADevicesP2PLinkMayStayInTheHouse(t *testing.T) {
	attached, err := learned.Attached()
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
	asked := at(other, self.Addr(), last)
	if got, err := deviceP2PLinks(netmap.GenerateWireGuardKey(), nil, func() bool { return false }, nil).usable(asked); err != nil || !slices.Equal(got, at(other)) {
		t.Errorf("a device uses %v of %v (%v), want the other machine's alone", got, asked, err)
	}
	if got, err := newP2PLinks(netmap.GenerateWireGuardKey(), nil, p2p.Options{}).usable(asked); err != nil || len(got) > 0 {
		t.Errorf("a server uses %v (%v)", got, err)
	}
}

// Another VPN's interface may say that its network is all of 100.0.0.0/8, which has the
// operators' inner networks, where a peer's way that stays open may be.
func TestADeviceRefusesOnlyItselfInAnAttachedNetwork(t *testing.T) {
	own := selfAndBroadcast([]netip.Prefix{netip.MustParsePrefix("100.106.1.2/8"), netip.MustParsePrefix("192.0.2.8/31"), netip.MustParsePrefix("2001:db8::1/64")})
	got, err := learned.Usable(aps("100.0.0.0:5000", "100.95.1.2:5000", "100.106.1.2:5000", "100.255.255.255:5000", "192.0.2.8:5000", "192.0.2.9:5000"), own)
	if err != nil || !slices.Equal(got, aps("100.95.1.2:5000", "192.0.2.9:5000")) {
		t.Errorf("uses %v (%v)", got, err)
	}
}

// A link by p2p alone that is down is no problem only where the peer has another path.
func TestALinkThatMayNotOpenIsNoProblemBesideAnotherPath(t *testing.T) {
	home, relay := netmap.NodeID{1}, netmap.NodeID{2}
	for name, tc := range map[string]struct {
		transport string
		paths     []netmap.Path
		want      []transport.NodeID
	}{
		"through a relay too": {p2p.Name, []netmap.Path{{FirstHop: home}, {FirstHop: relay}}, []transport.NodeID{transport.NodeID(home)}},
		"the only path":       {p2p.Name, []netmap.Path{{FirstHop: home}}, nil},
		"over udp":            {"udp", []netmap.Path{{FirstHop: home}, {FirstHop: relay}}, nil},
	} {
		got := spareNeighbors(netmap.Section{Peers: []netmap.Peer{{ID: home, Paths: tc.paths}},
			Links: []netmap.Link{{Peer: home, Endpoints: []netmap.Endpoint{{Transport: tc.transport}}}}})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
