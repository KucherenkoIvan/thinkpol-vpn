package direct

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"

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

// Observer is a server's udp endpoint, and how this machine dials it.
type Observer struct {
	Address string
	Config  transport.DialConfig
}

type Options struct {
	// Listen opens one attempt's socket on the physical network.
	Listen func(ctx context.Context) (*net.UDPConn, error)
	// Observers are asked how they see that socket.
	Observers func() []Observer
	// Ask brings the request to the far end by the tunnel; peer is its overlay
	// address.
	Ask func(ctx context.Context, peer netip.Addr, r Request) (Answer, error)
	// Allow lets the socket reach these addresses until release is called. It
	// refuses all or none.
	Allow func(ctx context.Context, to []netip.AddrPort) (release func(), err error)
	Log   *slog.Logger
}

type Transport struct {
	o   Options
	udp *udp.Transport
}

var (
	_ transport.Transport        = (*Transport)(nil)
	_ transport.LinkMTUDefaulter = (*Transport)(nil)
)

var errNotBuilt = errors.New("direct: not built yet")

func New(o Options) *Transport { return &Transport{o: o, udp: udp.New(udp.Options{})} }

// EncodeSettings is an endpoint's settings: whom to ask.
func EncodeSettings(peer netip.Addr) []byte { return []byte(peer.String()) }

// Answer is where the far end's Ask ends.
func (t *Transport) Answer(ctx context.Context, from transport.Identity, r Request) (Answer, error) {
	return Answer{}, errNotBuilt
}

func (t *Transport) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	return nil, errNotBuilt
}

func (t *Transport) Listen(ctx context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	return nil, errNotBuilt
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

func decodeSettings(b []byte) (netip.Addr, error) {
	peer, err := netip.ParseAddr(string(b))
	if err != nil {
		return peer, fmt.Errorf("direct: settings: whom to ask: %w", err)
	}
	return peer, nil
}
