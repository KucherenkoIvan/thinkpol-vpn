package udp

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

const Name = linksettings.UDP

const MinSecretSize = linksettings.MinSecretSize

// DefaultLinkMTU is a network MTU budgeted as IPv6 (docs/design/transports.md
// "MTU"): it leaves an unshaped link's overlay IPv6's minimum of 1280, and fits any
// IPv4 path of 1440 bytes or more, below the 1500 of Ethernet by what tunnels,
// PPPoE and mobile networks commonly take.
const DefaultLinkMTU = 1460

// DefaultTiming's (docs/design/path-liveness.md, owner's decision 2).
const (
	DefaultWakeupLimit  = 0
	DefaultIdleCheckMin = 5 * time.Second
	DefaultIdleCheckMax = 14 * time.Second
)

type Options struct {
	// Control, if set, is called on every socket before it is bound or
	// connected, e.g. to set a firewall mark so it bypasses the tunnel.
	Control func(network, address string, c syscall.RawConn) error
	// Now nil means time.Now.
	Now func() time.Time
}

type Transport struct {
	control func(network, address string, c syscall.RawConn) error
	now     func() time.Time
	// elapsed subtracts by the monotonic reading, so a step of the wall clock
	// doesn't count; tests replace it to stand in for such a step.
	elapsed    func(start, now time.Time) time.Duration
	maxSendMTU int
}

var (
	_ transport.Transport        = (*Transport)(nil)
	_ transport.PacketRoutable   = (*Transport)(nil)
	_ transport.LinkMTUDefaulter = (*Transport)(nil)
	_ transport.SendMTULimiter   = (*Transport)(nil)
	_ transport.BatchWriter      = (*writer)(nil)
)

func New(o Options) *Transport {
	t := &Transport{control: o.Control, now: o.Now, elapsed: func(start, now time.Time) time.Duration { return now.Sub(start) }}
	if t.now == nil {
		t.now = time.Now
	}
	return t
}

func (t *Transport) Name() string { return Name }

func (t *Transport) Dialer() transport.Dialer { return t }

func (t *Transport) DefaultTiming() transport.Timing {
	return transport.Timing{WakeupLimit: DefaultWakeupLimit, IdleCheckMin: DefaultIdleCheckMin, IdleCheckMax: DefaultIdleCheckMax}
}

func (t *Transport) DefaultLinkMTU() int { return DefaultLinkMTU }

func (t *Transport) Network() string { return "udp" }

func (t *Transport) Overhead(s transport.Shaping) int { return Overhead + s.Padding.Growth() }

func (t *Transport) CheckEndpoint(endpoint string, cfg transport.DialConfig) error {
	if err := linksettings.CheckUDPDial(endpoint, cfg.Credential, cfg.Settings); err != nil {
		return err
	}
	return checkShaping(cfg.Shaping)
}

func (t *Transport) CheckInbound(pl transport.PeerLink) error { return checkInbound(pl) }

func checkInbound(pl transport.PeerLink) error {
	if err := linksettings.CheckUDPInbound(pl.Verifier, pl.Settings); err != nil {
		return err
	}
	return checkShaping(pl.Shaping)
}

func parseListenAddress(address string) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return ap, fmt.Errorf("udp: listen address %q is not an IP literal and port: %w", address, err)
	}
	return ap, nil
}

func (t *Transport) Listen(ctx context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	pc, err := t.ListenPacket(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return t.ListenOn(transport.NewBatchConn(pc), admission), nil
}

func (t *Transport) ListenPacket(ctx context.Context, cfg transport.ListenConfig) (*net.UDPConn, error) {
	ap, err := parseListenAddress(cfg.Address)
	if err != nil {
		return nil, err
	}
	if err := proto.Unmarshal(cfg.Settings, &transportv1.UdpListenSettings{}); err != nil {
		return nil, fmt.Errorf("udp: listener settings: %w", err)
	}
	lc := net.ListenConfig{Control: t.control}
	pc, err := lc.ListenPacket(ctx, listenNetwork(ap), cfg.Address)
	if err != nil {
		return nil, fmt.Errorf("udp: listen: %w", err)
	}
	return pc.(*net.UDPConn), nil
}

// ListenForwarded has no start rule: the supervisor's Router started before it
// and refuses what was sealed before then. The rule here would refuse no replay
// the Router lets through, only a dialer whose clock runs behind and the datagrams
// queued before it started.
func (t *Transport) ListenForwarded(pc transport.BatchConn, admission transport.Admission) (transport.Listener, error) {
	return newListener(t, pc, admission.Peers, admission.Camouflage, transport.StartRule{}), nil
}

// listenNetwork binds one address family: on plain "udp", Go makes a wildcard
// address one dual-stack socket, so 0.0.0.0:p and [::]:p would collide.
func listenNetwork(ap netip.AddrPort) string {
	if ap.Addr().Is4() || ap.Addr().Is4In6() {
		return "udp4"
	}
	return "udp6"
}

// ListenOn owns pc from now on. A worker behind a shared listener uses
// ListenForwarded instead.
func (t *Transport) ListenOn(pc transport.BatchConn, admission transport.Admission) *Listener {
	return newListener(t, pc, admission.Peers, admission.Camouflage, startedAt(t))
}

func (t *Transport) PacketRouter(peers transport.Peers) transport.PacketRouter {
	return newRouter(t, peers)
}

// Counters count stale timestamps apart because they point at a clock that is
// off.
type Counters struct {
	Delivered       uint64 // packets
	Cover           uint64 // authenticated datagrams that carried no packet
	Unauthenticated uint64 // unknown connection id, bad tag, malformed
	StaleTimestamp  uint64 // outside transport.MaxClockSkew, or sealed before the receiver started
	StaleSender     uint64 // an older sender while a newer one is active
	Replayed        uint64 // a counter seen before, or behind the window
	NoLink          uint64 // no link is open, and the datagram opens none
}

type counters struct {
	delivered, cover, unauthenticated, staleTimestamp, staleSender, replayed, noLink atomic.Uint64
}

func (c *counters) received(packets int) {
	if packets == 0 {
		c.cover.Add(1)
	}
	c.delivered.Add(uint64(packets))
}

func (c *counters) snapshot() Counters {
	return Counters{
		Delivered:       c.delivered.Load(),
		Cover:           c.cover.Load(),
		Unauthenticated: c.unauthenticated.Load(),
		StaleTimestamp:  c.staleTimestamp.Load(),
		StaleSender:     c.staleSender.Load(),
		Replayed:        c.replayed.Load(),
		NoLink:          c.noLink.Load(),
	}
}

type backoff struct{ d time.Duration }

func (b *backoff) wait() {
	b.d = min(max(2*b.d, time.Millisecond), 100*time.Millisecond)
	time.Sleep(b.d)
}

func (b *backoff) reset() { b.d = 0 }

func writeError(err error) error {
	if isMessageSize(err) {
		return fmt.Errorf("udp: write: %w: %w", transport.ErrPacketTooLong, err)
	}
	return fmt.Errorf("udp: write: %w", err)
}
