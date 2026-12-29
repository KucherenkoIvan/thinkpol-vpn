package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/learned"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// JoinServer reaches the server from a machine that has no map.
type JoinServer struct {
	// Open makes the links of a machine with this WireGuard key, whose p2p links Ways keeps.
	Open    func(own netmap.WireGuardPrivateKey) (*P2P, *transport.Registry, error)
	Ways    *Ways
	Network JoinNetwork
	BlobNet blobs.Net // zero: the machine's own sockets
	// Interface empty is tun.DefaultName.
	Interface  string
	LossRedial map[string]path.LossRedial
	Links      map[string]netmap.LinkTiming
	// Version is this binary's, told to the admin.
	Version string
	// MakeCode is join.Code.
	MakeCode func(netmap.SpaceID, []byte, netmap.WireGuardKey, netmap.NodePublicKey) string
	Log      *slog.Logger
}

type JoinNetwork interface {
	Network
	// RouteTo gives the link to a server the route it needs, until forget, and Learn may
	// add others. Over p2p the server has no address yet.
	RouteTo(ctx context.Context, server netip.Addr) (forget func(), err error)
}

// Ways is a joining's p2p.Memory: one way serves for the question, the first map and the
// node.
type Ways struct {
	mu sync.Mutex
	b  []byte
}

func (w *Ways) Load() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b
}

func (w *Ways) Save(b []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.b = b
}

const (
	// firstMapWait is for one approval; then the server is asked again, whose
	// answer may be another by now.
	firstMapWait  = 2 * time.Minute
	firstMapRetry = 2 * time.Second
)

func (s *JoinServer) Ask(ctx context.Context, link join.Link, r domain.JoinRecord, news chan<- ports.JoinNews) error {
	err := s.ask(ctx, link, r, news)
	if err != nil {
		err = errors.New(redact.Error(err))
	}
	return err
}

func (s *JoinServer) ask(ctx context.Context, link join.Link, r domain.JoinRecord, news chan<- ports.JoinNews) error {
	ask, err := askOf(link, r, s.Version)
	if err != nil {
		return err
	}
	s.Ways.Save(nil) // another link's, or what didn't work
	own, section := r.WireGuard, sectionOf(link, link.Server)
	if link.Server.Transport == p2p.Name {
		at, err := linksettings.ParseP2PDial("", link.Server.Credential, link.Server.Settings)
		if err != nil {
			return err
		}
		own = netmap.WireGuardPrivateKey(link.Server.Credential)
		section.Peers = []netmap.Peer{{ID: section.Links[0].Peer, WireGuardKey: link.ServerKey, Addresses: []netip.Addr{at}}}
	}
	ways, reg, err := s.Open(own)
	if err != nil {
		return err
	}
	tr, ok := reg.Get(link.Server.Transport)
	if !ok {
		return fmt.Errorf("no transport %s", link.Server.Transport)
	}
	if reg, err = transport.NewRegistry(watchedTransport{tr, news}); err != nil {
		return err
	}
	forget, err := s.Network.RouteTo(ctx, link.Server.Address.Addr())
	if err != nil {
		return err
	}
	defer forget() // FirstMap has a route table of its own
	defer s.keepWays(ctx, ways, link, section)()
	opts := path.Options{Log: s.Log, Links: linkOptions(s.LossRedial, s.Links)}
	return dataplane.AskToJoin(ctx, reg, link, ask, opts, func(a join.Answer) {
		select {
		case news <- ports.JoinNews{Answer: &a}:
		case <-ctx.Done():
		}
	})
}

func (s *JoinServer) Code(link join.Link, r domain.JoinRecord) string {
	return s.MakeCode(link.Space, link.Server.Credential, r.WireGuard.Public(), r.Map.Public())
}

func askOf(link join.Link, machine domain.JoinRecord, version string) (join.Ask, error) {
	r := join.Request{
		WireGuardKey: machine.WireGuard.Public(), MapKey: machine.Map.Public(), Name: machine.Name,
		System: runtime.GOOS + "/" + runtime.GOARCH, Version: version, LAN: machine.LAN, Tunnel: machine.Tunnel,
	}
	r.Host, _ = os.Hostname()
	sealed, err := r.Seal(link.Admin)
	if err != nil {
		return join.Ask{}, err
	}
	return join.Ask{Machine: join.MachineTag(r.WireGuardKey), Sealed: [join.SealedSize]byte(sealed)}, nil
}

// watchedTransport tells how each dial went.
type watchedTransport struct {
	transport.Transport
	news chan<- ports.JoinNews
}

func (t watchedTransport) Dialer() transport.Dialer {
	d := watchedDialer{t.Transport.Dialer(), t.news}
	if slow, ok := d.Dialer.(transport.SlowDialer); ok {
		return watchedSlowDialer{d, slow}
	}
	return d
}

type watchedSlowDialer struct {
	watchedDialer
	transport.SlowDialer
}

type watchedDialer struct {
	transport.Dialer
	news chan<- ports.JoinNews
}

func (d watchedDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.Dialer.Dial(ctx, endpoint, cfg)
	select {
	case d.news <- ports.JoinNews{Failed: err != nil, Refused: errors.Is(err, transport.ErrRefused)}:
	default:
	}
	return l, err
}

func (s *JoinServer) FirstMap(ctx context.Context, l join.Link, r domain.JoinRecord, a join.Approval, failed func(linked bool)) (*netmap.Map, error) {
	m, err := s.firstMap(ctx, l, keyfile.NodeKeys{ID: a.Node, Map: r.Map, WireGuard: r.WireGuard}, a, failed)
	if err != nil {
		return nil, errors.New(redact.Error(err))
	}
	return m, nil
}

// sectionOf is a section with nothing but the link to l's server, at the end e.
func sectionOf(l join.Link, e netmap.Endpoint) netmap.Section {
	return netmap.Section{Links: []netmap.Link{{Peer: netmap.NodeID{1}, Endpoints: []netmap.Endpoint{e}}}, Outside: l.Outside}
}

// keepWays has s's link over p2p, if it is one, open what it needs until stop: what a
// [Plane]'s loop does on a node.
func (s *JoinServer) keepWays(ctx context.Context, ways *P2P, l join.Link, section netmap.Section) (stop func()) {
	ways.followOnly(l.Space, section)
	if l.Server.Transport != p2p.Name || ways.changed() == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	lay := func() { ways.layWays(func(to []learned.Way) { s.Network.Learn(ctx, to) }) }
	lay()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ways.changed():
				lay()
			}
		}
	}()
	return func() { cancel(); <-done }
}

// firstMap opens a tunnel to the link's server and to nothing else, and fetches
// the map through it: the link's key signed the map, or it isn't taken.
func (s *JoinServer) firstMap(ctx context.Context, l join.Link, keys keyfile.NodeKeys, a join.Approval, failed func(linked bool)) (*netmap.Map, error) {
	ways, reg, err := s.Open(keys.WireGuard)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, firstMapWait)
	defer cancel()
	r := New(DataPlane{Keys: keys, Registry: reg, Interface: s.Interface, LossRedial: s.LossRedial, Log: s.Log, Network: s.Network})
	r.settings = domain.Settings{Mode: domain.ModeLAN, Links: s.Links}
	s.Network.Begin(domain.ModeLAN)
	var undo undoStack
	ports, err := r.openPorts(&undo)
	if err != nil {
		undo.run()
		return nil, err
	}
	ec := r.engineConfig(ports, nil)
	ec.Space = transport.SpaceID(l.Space)
	engine, err := dataplane.NewEngine(ec)
	if err != nil {
		undo.run()
		return nil, err
	}
	defer func() { _ = engine.Close() }()
	server := l.Server
	if server.Credential, err = a.Credential(keys.WireGuard); err != nil {
		return nil, err
	}
	section := sectionOf(l, server)
	section.Links[0].Peer = a.Server
	section.Node = netmap.NodeSettings{ID: a.Node, Switches: netmap.Switches{LAN: true, Tunnel: true}, IPv4: a.IPv4.Addr(), IPv6: a.IPv6.Addr(),
		IPv4Network: a.IPv4.Masked(), IPv6Network: a.IPv6.Masked()}
	section.Peers = []netmap.Peer{{ID: a.Server, WireGuardKey: a.ServerKey, Addresses: a.ServerAddresses, Paths: []netmap.Path{{FirstHop: a.Server}}}}
	if at, err := linksettings.ParseP2PDial("", server.Credential, server.Settings); server.Transport == p2p.Name && err == nil {
		ways.Transport().HandOver(at, server.Credential)
	}
	defer s.keepWays(ctx, ways, l, section)()
	if err := engine.Apply(ctx, section); err != nil {
		return nil, err
	}
	local := []netip.Addr{section.Node.IPv4}
	if engine.Status().IPv6 {
		local = append(local, section.Node.IPv6)
	}
	service := blobs.NewOnNet(blobs.Options{Log: s.Log}, s.BlobNet)
	for {
		envelope, err := service.FirstMap(ctx, engine.TUNName(), local, blobs.Peer{ID: a.Server, Addrs: a.ServerAddresses})
		if err == nil {
			m, _, err := domain.OpenMap(envelope, netmap.Trust{SpaceID: l.Space, SigningKey: l.SigningKey}, keys.Map, keys.ID)
			return m, err
		}
		failed(engine.LinkUp(a.Server))
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(firstMapRetry/2 + rand.N(firstMapRetry)): //nolint:gosec // spread, not a secret
		}
	}
}
