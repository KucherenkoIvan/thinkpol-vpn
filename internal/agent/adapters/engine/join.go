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
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// JoinServer reaches the server from a machine that has no map.
type JoinServer struct {
	Transports func() (*transport.Registry, error)
	Network    JoinNetwork
	BlobNet    blobs.Net // zero: the machine's own sockets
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
	// RouteTo gives the link to a server the route it needs, until forget.
	RouteTo(ctx context.Context, server netip.Addr) (forget func(), err error)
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
	reg, err := s.Transports()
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
	return watchedDialer{t.Transport.Dialer(), t.news}
}

type watchedDialer struct {
	transport.Dialer
	news chan<- ports.JoinNews
}

func (d watchedDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	l, err := d.Dialer.Dial(ctx, endpoint, cfg)
	select {
	case d.news <- ports.JoinNews{Refused: errors.Is(err, transport.ErrRefused)}:
	default:
	}
	return l, err
}

func (s *JoinServer) FirstMap(ctx context.Context, l join.Link, r domain.JoinRecord, a join.Approval) (*netmap.Map, error) {
	m, err := s.firstMap(ctx, l, keyfile.NodeKeys{ID: a.Node, Map: r.Map, WireGuard: r.WireGuard}, a)
	if err != nil {
		return nil, errors.New(redact.Error(err))
	}
	return m, nil
}

// firstMap opens a tunnel to the link's server and to nothing else, and fetches
// the map through it: the link's key signed the map, or it isn't taken.
func (s *JoinServer) firstMap(ctx context.Context, l join.Link, keys keyfile.NodeKeys, a join.Approval) (*netmap.Map, error) {
	reg, err := s.Transports()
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
	section := netmap.Section{
		Node: netmap.NodeSettings{ID: a.Node, Switches: netmap.Switches{LAN: true, Tunnel: true}, IPv4: a.IPv4.Addr(), IPv6: a.IPv6.Addr(),
			IPv4Network: a.IPv4.Masked(), IPv6Network: a.IPv6.Masked()},
		Links: []netmap.Link{{Peer: a.Server, Endpoints: []netmap.Endpoint{server}}},
		Peers: []netmap.Peer{{ID: a.Server, WireGuardKey: a.ServerKey, Addresses: a.ServerAddresses, Paths: []netmap.Path{{FirstHop: a.Server}}}},
	}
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
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(firstMapRetry/2 + rand.N(firstMapRetry)): //nolint:gosec // spread, not a secret
		}
	}
}
