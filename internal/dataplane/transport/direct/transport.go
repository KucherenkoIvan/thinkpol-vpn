package direct

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync/atomic"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
)

const Name = "direct"

// Request asks the far end for a direct way. It travels inside the tunnel.
type Request struct {
	Secret [32]byte // of this attempt only
	Addrs  []netip.AddrPort
}

type Answer struct {
	Addrs []netip.AddrPort
}

// Observer is a server's udp endpoint, at a public address, and how this machine
// dials it.
type Observer struct {
	Address string
	Config  transport.DialConfig
}

// Network is where this machine's physical network leaves it: fields are zero
// where unknown.
type Network struct {
	Local   netip.Addr // this machine's own address there
	Gateway netip.Addr // its router, to be asked to open a port; zero: don't ask
}

type Options struct {
	// Listen opens one attempt's socket on the physical network, IPv4.
	Listen func(ctx context.Context) (*net.UDPConn, error)
	// Network nil is one nothing is known of. One that differs from the last ends
	// the wait after failures.
	Network func() Network
	// Control, if set, keeps the connections to the router on the physical
	// network.
	Control func(network, address string, c syscall.RawConn) error
	// Observers are asked how they see that socket, which must reach them without
	// Allow.
	Observers func() []Observer
	// Ask brings the request to the far end by the tunnel; peer is its overlay
	// address. It fails at once, with ErrNoTunnel, where no way there is open yet.
	Ask func(ctx context.Context, peer netip.Addr, r Request) (Answer, error)
	// Allow lets the socket on local port from reach these addresses until release
	// is called. It refuses all or none, and is asked again, for one, when a packet
	// proves the secret from an address that wasn't on the list.
	Allow func(ctx context.Context, from uint16, to []netip.AddrPort) (release func(), err error)
	Log   *slog.Logger
}

// ErrNoTunnel is Ask's: an attempt that ends with it doesn't count as failed.
var ErrNoTunnel = errors.New("direct: no way to the far end is open yet")

type Transport struct {
	o   Options
	udp *udp.Transport
	// Tests have a network of their own: open is o.Listen, mapPort asks the router.
	open    func(ctx context.Context) (transport.BatchConn, error)
	mapPort func(ctx context.Context, s *socket, n Network) netip.AddrPort

	listener atomic.Pointer[listener]
	failures failures
}

var (
	_ transport.Transport        = (*Transport)(nil)
	_ transport.LinkMTUDefaulter = (*Transport)(nil)
)

func New(o Options) *Transport {
	if o.Network == nil {
		o.Network = func() Network { return Network{} }
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	t := &Transport{o: o, udp: udp.New(udp.Options{})}
	t.open = func(ctx context.Context) (transport.BatchConn, error) {
		c, err := o.Listen(ctx)
		if err != nil {
			return nil, err
		}
		return transport.NewBatchConn(c), nil
	}
	t.mapPort = newRouter(o).open
	return t
}

// EncodeSettings is an endpoint's settings: whom to ask.
func EncodeSettings(peer netip.Addr) []byte { return []byte(peer.String()) }

func decodeSettings(b []byte) (netip.Addr, error) {
	peer, err := netip.ParseAddr(string(b))
	if err != nil {
		return peer, fmt.Errorf("direct: settings: whom to ask: %w", err)
	}
	return peer, nil
}

func (t *Transport) Name() string { return Name }

func (t *Transport) Configure(options json.RawMessage) error {
	return transport.DecodeOptions(options, &struct{}{})
}

func (t *Transport) Network() string                          { return t.udp.Network() }
func (t *Transport) Dialer() transport.Dialer                 { return t }
func (t *Transport) DefaultTiming() transport.Timing          { return t.udp.DefaultTiming() }
func (t *Transport) DefaultLinkMTU() int                      { return t.udp.DefaultLinkMTU() }
func (t *Transport) Overhead(s transport.Shaping) int         { return t.udp.Overhead(s) }
func (t *Transport) CheckInbound(pl transport.PeerLink) error { return t.udp.CheckInbound(pl) }

func (t *Transport) CheckEndpoint(endpoint string, cfg transport.DialConfig) error {
	if endpoint != "" {
		return fmt.Errorf("direct: endpoint %q: want none, the two ends find each other", endpoint)
	}
	if _, err := decodeSettings(cfg.Settings); err != nil {
		return err
	}
	return t.udp.CheckInbound(transport.PeerLink{Verifier: cfg.Credential, Shaping: cfg.Shaping})
}
