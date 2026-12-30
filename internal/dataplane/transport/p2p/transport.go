package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"sync/atomic"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

const Name = linksettings.P2P

// Request asks the far end for a p2p link. Nobody but the two ends may read it.
type Request struct {
	Secret [32]byte // of this attempt only
	Addrs  []netip.AddrPort
}

type Answer struct {
	Addrs []netip.AddrPort
}

// Observer tells a socket how it is seen from outside. The question goes out by the
// socket itself, because a router gives each socket an address of its own. An Observer
// is one attempt's.
type Observer interface {
	At() netip.AddrPort
	Question() []byte
	// Answer reads one; ok is false for any other datagram.
	Answer(d []byte) (seen netip.AddrPort, ok bool)
}

// Courier brings a request to the far end and its answer back. peer is the far end's
// overlay address.
type Courier interface {
	// Ready is whether it may reach peer now. It is asked every few seconds.
	Ready(peer netip.Addr) bool
	Ask(ctx context.Context, peer netip.Addr, r Request) (Answer, error)
}

// Router opens a port of the machine's router to everybody.
type Router interface {
	// Open returns the outside address of this machine's UDP port, or the zero AddrPort.
	// The port is open until life ends.
	Open(ctx, life context.Context, n Network, port uint16) netip.AddrPort
}

// Memory keeps what a node needs to find the far ends again after a restart. It
// names their addresses and holds secrets.
type Memory interface {
	Load() []byte // nil for nothing
	Save(b []byte)
}

// Network is where this machine's physical network leaves it: fields are zero
// where unknown.
type Network struct {
	Local   netip.Addr // this machine's own address there
	Gateway netip.Addr // its router, to be asked to open a port; zero: don't ask
}

type Options struct {
	// Listen opens one attempt's socket on the physical network, IPv4. Port 0 is any.
	Listen func(ctx context.Context, port uint16) (transport.BatchConn, error)
	// Network nil is one nothing is known of. One that differs from the last ends
	// the wait after failures.
	Network func() Network
	// Router nil: no port is opened.
	Router Router
	// Observers are asked how they see that socket, which must reach them without
	// Allow: each group only where nobody in the one before it saw it from outside.
	Observers func() [][]Observer
	// Tunnel is the courier wherever it is ready. Nil: nowhere.
	Tunnel Courier
	// TunnelMayCome is whether Tunnel could get ready for peer: where it can't, Others are
	// asked at once. Nil: it always could.
	TunnelMayCome func(peer netip.Addr) bool
	// Others are tried in turn once Tunnel hasn't been ready, or brought no answer, for
	// noTunnelFor.
	Others []Courier
	// Memory nil: a way that closed is forgotten.
	Memory Memory
	// Quiet: nothing is sent, for now, to keep the last way open for the far end. It then
	// opens only where this node's router lets that one in anyway, or in one house. Nil: never.
	Quiet func() bool
	// Allow lets the socket on local port from reach these addresses until release
	// is called. It refuses all or none, and is asked again, for one, when a packet
	// proves the secret from an address that wasn't on the list.
	Allow func(ctx context.Context, from uint16, to []netip.AddrPort) (release func(), err error)
	Log   *slog.Logger
}

// ErrNoTunnel ends an attempt that doesn't count as failed: nobody was asked.
var ErrNoTunnel = errors.New("p2p: no way to the far end is open yet")

type Transport struct {
	o   Options
	udp *udp.Transport

	listener atomic.Pointer[listener]
	failures failures
	memory   memory
}

var (
	_ transport.Transport        = (*Transport)(nil)
	_ transport.LinkMTUDefaulter = (*Transport)(nil)
	_ transport.SlowDialer       = (*Transport)(nil)
	_ transport.SelfListening    = (*Transport)(nil)
)

func New(o Options) *Transport {
	if o.Network == nil {
		o.Network = func() Network { return Network{} }
	}
	if o.TunnelMayCome == nil {
		o.TunnelMayCome = func(netip.Addr) bool { return true }
	}
	if o.Quiet == nil {
		o.Quiet = func() bool { return false }
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	t := &Transport{o: o, udp: udp.New(udp.Options{})}
	t.memory.load(o.Memory)
	return t
}

func (t *Transport) Name() string { return Name }

func (t *Transport) Configure(options json.RawMessage) error {
	return transport.DecodeOptions(options, &struct{}{})
}

func (t *Transport) SelfListening()                           {}
func (t *Transport) Network() string                          { return t.udp.Network() }
func (t *Transport) Dialer() transport.Dialer                 { return t }
func (t *Transport) DefaultLinkMTU() int                      { return t.udp.DefaultLinkMTU() }
func (t *Transport) Overhead(s transport.Shaping) int         { return t.udp.Overhead(s) }
func (t *Transport) CheckInbound(pl transport.PeerLink) error { return t.udp.CheckInbound(pl) }

// DefaultTiming is udp's, but two homes have no server that tells everybody of a new map.
func (t *Transport) DefaultTiming() transport.Timing {
	timing := t.udp.DefaultTiming()
	timing.TellsNewsAtOnce = true
	return timing
}

func (t *Transport) CheckEndpoint(endpoint string, cfg transport.DialConfig) error {
	if _, err := linksettings.ParseP2PDial(endpoint, cfg.Credential, cfg.Settings); err != nil {
		return err
	}
	return t.udp.CheckInbound(transport.PeerLink{Verifier: cfg.Credential, Shaping: cfg.Shaping})
}
