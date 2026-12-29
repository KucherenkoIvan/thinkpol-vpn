package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting/nostr"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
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

func relayBoard(r netmap.NostrRelay, dial func(ctx context.Context, network, address string) (net.Conn, error)) meeting.Board {
	return nostr.Relay{URL: r.URL, Address: r.Address, Dial: dial}
}

func testWays() *P2P {
	return newP2P(netmap.GenerateWireGuardKey(), nil, relayBoard, p2p.Options{})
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

func (d *P2P) run(s netmap.Section, up func(netmap.NodeID) bool) *p2pPlan {
	d.cur = &p2pPlan{section: s, outside: domain.OutsideOf(s), tunnel: tunnel.Paths{Peers: s.Peers, LinkUp: up},
		handshakes: func() map[netmap.NodeID]time.Time { return nil }, places: func() []netmap.Place { return s.Places }}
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
		if _, ok := c.(courier); !ok {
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
		choice domain.TransportChoice
		opens  bool
	}{{domain.TransportChoice{}, true}, {domain.TransportChoice{Order: []string{p2p.Name}}, true}, {domain.TransportChoice{Order: []string{udp.Name}}, false}, {domain.TransportChoice{Off: true}, false}} {
		dialed := domain.TransportChoices{b.ID: c.choice}.Dialed(s)
		p := d.run(dialed, func(netmap.NodeID) bool { return false })
		if got := slices.ContainsFunc(dialed.Links, domain.HasP2P); got != c.opens {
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
	if _, err := d.answerNote(t.Context(), meeting.Peer{ID: b}, p2p.Request{}); !errors.Is(err, errLinked) {
		t.Errorf("linked: %v", err)
	}
	if _, err := d.answer(t.Context(), meeting.Peer{ID: b}, p2p.Request{}); errors.Is(err, errLinked) {
		t.Error("a request by the tunnel is refused, which is how a better link opens")
	}
	up = false
	if _, err := d.answerNote(t.Context(), meeting.Peer{ID: b}, p2p.Request{}); errors.Is(err, errLinked) {
		t.Error("refused without a link")
	}
}

// Nobody outside the space is known to any part of a node while the keys are off, or
// where no link needs them.
func TestWhoIsAskedOutsideTheSpace(t *testing.T) {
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
			var want []learned.Way
			if tc.stun {
				want = append(want, learned.Way{To: testSTUN})
			}
			if tc.relay {
				want = append(want, learned.Way{TCP: true, To: testRelay.Address})
			}
			if got := d.outsideWays(); !slices.Equal(got, want) {
				t.Errorf("%s: a Mac opens %v, want %v", name, got, want)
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
		dial := func(ctx context.Context, _, address string) (net.Conn, error) {
			if address != testRelay.Address.String() {
				t.Errorf("dialed %s", address)
			}
			dialed.Add(1)
			dials.Add(1)
			defer dialed.Add(-1)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		d.board = func(r netmap.NostrRelay) meeting.Board { return relayBoard(r, dial) }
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
		set(state{section: on, up: b})
		listens("linked again", false)
		withPlace := on
		withPlace.Places = []netmap.Place{{Node: netmap.NodeID{9}, Transport: p2p.Name, Credential: make([]byte, 32)}}
		set(state{section: withPlace, up: b})
		listens("a place is open", true)
		set(state{section: on, up: b})
		listens("the place is over", false)
		set(state{section: withPlace, up: b})
		d.mapApplied()
		synctest.Wait()
		if dialed.Load() == 0 {
			t.Error("a new map with a place waits for the next look")
		}
		set(state{section: on, up: b})
		listens("the place is over", false)
		set(state{section: on})
		listens("missing once more", true)
		cancel()
		synctest.Wait()
		if dialed.Load() > 0 {
			t.Error("listens on")
		}
	})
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
	if got, err := NewDeviceP2P(netmap.GenerateWireGuardKey(), nil, relayBoard, DeviceWays{Attached: learned.Attached}, func() bool { return false }, nil).usable(asked); err != nil || !slices.Equal(got, at(other)) {
		t.Errorf("a device uses %v of %v (%v), want the other machine's alone", got, asked, err)
	}
	if got, err := newP2P(netmap.GenerateWireGuardKey(), nil, relayBoard, p2p.Options{}).usable(asked); err != nil || len(got) > 0 {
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

// Who lets others in is found at any time. Any other device may be a phone.
func TestWhoKeepsTheWaysOfP2PLinksOpen(t *testing.T) {
	reg, err := transport.NewRegistry(p2p.New(p2p.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	device := NewDeviceP2P(netmap.GenerateWireGuardKey(), nil, relayBoard, DeviceWays{}, func() bool { return false }, nil)
	for _, c := range []struct {
		what    string
		d       *P2P
		ingress bool
		keeps   bool
	}{
		{"a device", device, false, false},
		{"a device with ingress", device, true, true},
		{"a device whose ingress went", device, false, false},
		{"a server", testWays(), false, true},
	} {
		s := p2pSection(false)
		s.Node.Ingress = c.ingress
		c.d.follow(netmap.SpaceID{}, s, reg, new(dataplane.Engine), new(blobs.Service))
		if got := !c.d.options.Quiet(); got != c.keeps {
			t.Errorf("%s keeps its ways open: %v", c.what, got)
		}
		c.d.follow(netmap.SpaceID{}, s, reg, nil, nil)
		if !c.d.options.Quiet() {
			t.Errorf("%s, stopped, keeps its ways open", c.what)
		}
	}
}
