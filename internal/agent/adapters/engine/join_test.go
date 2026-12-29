package engine

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/tun/tuntest"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/meeting"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

func TestMain(m *testing.M) {
	// A WireGuard device's finalizers receive from its channels, outside their bubble.
	debug.SetGCPercent(-1)
	os.Exit(m.Run())
}

// street is one network that all homes are in, with one Nostr relay, in memory.
type street struct {
	mu     sync.Mutex
	port   uint16
	conns  map[netip.AddrPort]*streetConn
	boards map[*boardConn]bool
}

type streetConn struct {
	s     *street
	at    netip.AddrPort
	in    chan transport.Datagram
	close func()
	done  <-chan struct{}
}

const streetDelay = 20 * time.Millisecond

func (s *street) listen(ip netip.Addr) transport.BatchConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.port++
	ctx, cancel := context.WithCancel(context.Background())
	c := &streetConn{s: s, at: netip.AddrPortFrom(ip, 40000+s.port), in: make(chan transport.Datagram, 256), close: cancel, done: ctx.Done()}
	s.conns[c.at] = c
	return c
}

func (c *streetConn) LocalAddr() net.Addr { return net.UDPAddrFromAddrPort(c.at) }

func (c *streetConn) Close() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	delete(c.s.conns, c.at)
	c.close()
	return nil
}

func (c *streetConn) ReadBatch() ([]transport.Datagram, error) {
	select {
	case d := <-c.in:
		return []transport.Datagram{d}, nil
	case <-c.done:
		return nil, net.ErrClosed
	}
}

func (c *streetConn) WriteBatch(ds [][]byte, to net.Addr) error {
	c.s.mu.Lock()
	far := c.s.conns[to.(*net.UDPAddr).AddrPort()]
	c.s.mu.Unlock()
	if far == nil {
		return nil
	}
	for _, d := range ds {
		sent := transport.Datagram{B: append([]byte{}, d...), From: net.UDPAddrFromAddrPort(c.at)}
		time.AfterFunc(streetDelay, func() {
			select {
			case far.in <- sent:
			default:
			}
		})
	}
	return nil
}

// relayFor is the relay as the machine at an address sees it.
type relayFor struct {
	*street
	at netip.Addr
}

type boardConn struct {
	s     *street
	at    netip.Addr
	names map[string]bool
	notes chan []byte
	close func()
	done  <-chan struct{}
}

func (relayFor) String() string { return "the relay" }

// Open takes a while: a dial over p2p needs more time than others.
func (s relayFor) Open(ctx context.Context) (meeting.Conn, error) {
	select {
	case <-time.After(5 * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	c := &boardConn{s: s.street, at: s.at, notes: make(chan []byte, 16), close: cancel, done: ctx.Done()}
	s.boards[c] = true
	return c, nil
}

func (s *street) atRelay(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.boards {
		if c.at.String() == ip {
			return true
		}
	}
	return false
}

func (c *boardConn) Listen(names []string) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.names = map[string]bool{}
	for _, n := range names {
		c.names[n] = true
	}
	return nil
}

func (c *boardConn) Post(name string, note []byte) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	for o := range c.s.boards {
		if o.names[name] {
			o.notes <- note
		}
	}
	return nil
}

func (c *boardConn) Read() ([]byte, error) {
	select {
	case n := <-c.notes:
		return n, nil
	case <-c.done:
		return nil, net.ErrClosed
	}
}

func (c *boardConn) Close() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	delete(c.s.boards, c)
	c.close()
	return nil
}

func (s *street) ways(own netmap.WireGuardPrivateKey, ip string, kept p2p.Memory) *P2P {
	at := netip.MustParseAddr(ip)
	d := newP2P(own, nil, func(netmap.NostrRelay, func(context.Context, string, string) (net.Conn, error)) meeting.Board {
		return relayFor{s, at}
	}, p2p.Options{
		Memory:  kept,
		Listen:  func(context.Context, uint16) (transport.BatchConn, error) { return s.listen(at), nil },
		Network: func() p2p.Network { return p2p.Network{Local: at} },
		Allow:   func(context.Context, uint16, []netip.AddrPort) (func(), error) { return func() {}, nil },
	})
	d.attached = func() ([]netip.Prefix, error) { return nil, nil }
	return d
}

type noRoutes struct{ Network }

func (noRoutes) RouteTo(context.Context, netip.Addr) (func(), error) { return func() {}, nil }

// asks has a new machine open the link. It ends once it hears that it was used.
func (s *street) asks(t *testing.T, l join.Link, ip string) (netmap.WireGuardKey, chan join.Outcome) {
	t.Helper()
	kept := &Ways{}
	server := &JoinServer{Network: noRoutes{}, Ways: kept, Open: func(own netmap.WireGuardPrivateKey) (*P2P, *transport.Registry, error) {
		ways := s.ways(own, ip, kept)
		reg, err := transport.NewRegistry(ways.Transport())
		return ways, reg, err
	}}
	keys := domain.JoinKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	ctx, cancel := context.WithCancel(context.Background())
	news, ended, answers := make(chan ports.JoinNews), make(chan error, 1), make(chan join.Outcome, 64)
	go func() {
		ended <- server.Ask(ctx, l, domain.JoinRecord{JoinRequest: domain.JoinRequest{LAN: true}, JoinKeys: keys}, news)
		close(news)
	}()
	go func() {
		for n := range news {
			if n.Answer != nil {
				answers <- n.Answer.Outcome
				if n.Answer.Outcome == join.Used {
					cancel()
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-ended; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	return keys.WireGuard.Public(), answers
}

// A link to a home computer: the machine finds it by the link's key, on a phone as on any
// computer, asks, and hears what the admin said. A second one with the link hears that it
// was used. Once the place is gone the home computer stays away from the relay.
func TestAMachineAsksAtAHomeComputer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &street{conns: map[netip.AddrPort]*streetConn{}, boards: map[*boardConn]bool{}}
		key, secret := netmap.GenerateWireGuardKey(), netmap.GenerateWireGuardKey()
		outside := netmap.Outside{STUN: []netip.AddrPort{testSTUN}, NostrRelays: []netmap.NostrRelay{testRelay}}
		section := netmap.Section{
			Node: netmap.NodeSettings{ID: netmap.NodeID{2}, Switches: netmap.Switches{LAN: true, Ingress: true}, IPv4: netip.MustParseAddr("100.64.0.1"), IPv6: netip.MustParseAddr("fd00:1:2::1"),
				IPv4Network: netip.MustParsePrefix("100.64.0.0/16"), IPv6Network: netip.MustParsePrefix("fd00:1:2::/48")},
			Places:  []netmap.Place{{Node: netmap.NodeID{7}, Transport: p2p.Name, Credential: secret[:], Until: time.Now().Add(7 * 24 * time.Hour).Truncate(time.Second)}},
			Outside: outside,
		}
		link := join.Link{
			Server:    netmap.Endpoint{Transport: p2p.Name, Credential: secret[:], Settings: linksettings.P2PSettings(section.Node.IPv4)},
			ServerKey: key.Public(), Outside: outside, Space: netmap.SpaceID{1}, SigningKey: ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey),
			Admin: netmap.GenerateNodeKey().Public(), Until: section.Places[0].Until,
		}

		const homeIP = "198.51.100.10"
		ways := s.ways(key, homeIP, nil)
		reg, err := transport.NewRegistry(ways.Transport())
		if err != nil {
			t.Fatal(err)
		}
		home, err := dataplane.NewEngine(dataplane.EngineConfig{ID: section.Node.ID, Space: transport.SpaceID(link.Space), WireGuardKey: key, Registry: reg, TUN: tuntest.NewChannelTUN().TUN()})
		if err != nil {
			t.Fatal(err)
		}
		apply := func() {
			t.Helper()
			ways.follow(link.Space, section, reg, home, new(blobs.Service))
			if err := home.Apply(t.Context(), section); err != nil {
				t.Fatal(err)
			}
		}
		apply()
		open := ways.listener(section, reg)
		if len(open) != 1 {
			t.Fatalf("%d listeners for a place", len(open))
		}
		l, err := open[0].Open(t.Context(), home.Inbound(p2p.Name))
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan struct{})
		go func() { defer close(served); _ = home.Serve(p2p.Name, l) }()
		t.Cleanup(func() {
			ways.follow(link.Space, section, reg, nil, nil)
			_ = l.Close()
			_ = home.Close()
			<-served
		})

		hears := func(what string, from chan join.Outcome, want join.Outcome) {
			t.Helper()
			select {
			case got := <-from:
				if got != want {
					t.Fatalf("%s hears %v, want %v", what, got, want)
				}
			case <-time.After(3 * time.Minute):
				t.Fatalf("%s hears nothing", what)
			}
		}
		first, told := s.asks(t, link, "198.51.100.11")
		hears("the first", told, join.Kept)
		_, second := s.asks(t, link, "198.51.100.12")
		hears("the second", second, join.Used)
		hears("the first, again", told, join.Kept)

		bubble.Pass(2 * missingFor)
		if !s.atRelay(homeIP) {
			t.Error("nobody else could ask any more")
		}
		section.Inbound = []netmap.InboundLink{{Peer: netmap.NodeID{7}, Transport: p2p.Name, Credential: make([]byte, 32)}}
		section.Peers = []netmap.Peer{{ID: netmap.NodeID{7}, WireGuardKey: first, Paths: []netmap.Path{{FirstHop: netmap.NodeID{7}}},
			Addresses: []netip.Addr{section.Node.IPv4.Next(), section.Node.IPv6.Next()}}}
		apply()
		hears("the first, approved", told, join.Approved)

		section.Inbound, section.Peers, section.Places = nil, nil, nil
		apply()
		bubble.Pass(2 * missingFor)
		if s.atRelay(homeIP) {
			t.Error("still at the relay after the place's end")
		}
	})
}

type learnsRoutes struct {
	noRoutes
	learned chan []learned.Way
}

func (n learnsRoutes) Learn(_ context.Context, ways []learned.Way) { n.learned <- ways }

// On a Mac each address needs its route before a packet may go there, and a machine in no
// space has no data plane to lay it.
func TestAJoiningMacLaysTheRoutesOfItsLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := learnsRoutes{learned: make(chan []learned.Way, 8)}
		ways := NewDeviceP2P(netmap.GenerateWireGuardKey(), nil, relayBoard, DeviceWays{Awaited: true, Attached: func() ([]netip.Prefix, error) { return nil, nil }}, func() bool { return false }, nil)
		link := join.Link{Server: netmap.Endpoint{Transport: p2p.Name}, Outside: netmap.Outside{STUN: []netip.AddrPort{testSTUN}, NostrRelays: []netmap.NostrRelay{testRelay}}}
		stop := (&JoinServer{Network: n, Ways: &Ways{}}).keepWays(t.Context(), ways, link, sectionOf(link, link.Server))
		defer stop()
		outside := []learned.Way{{To: testSTUN}, {TCP: true, To: testRelay.Address}}
		if got := <-n.learned; !slices.Equal(got, outside) {
			t.Errorf("first %v, want %v", got, outside)
		}
		far := netip.MustParseAddrPort("192.0.2.7:5000")
		release, err := ways.Allow(t.Context(), 40000, []netip.AddrPort{far})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := <-n.learned, append(slices.Clone(outside), learned.Way{From: 40000, To: far}); !slices.Equal(got, want) {
			t.Errorf("with a link %v, want %v", got, want)
		}
		release()
		if got := <-n.learned; !slices.Equal(got, outside) {
			t.Errorf("without it %v, want %v", got, outside)
		}
	})
}
