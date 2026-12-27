package reality

import (
	"crypto/x509"
	"log/slog"
	"net"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

// DefaultTiming's (docs/design/path-liveness.md, owner's decision 2).
const (
	DefaultWakeupLimit  = 0
	DefaultIdleCheckMin = 8 * time.Second
	DefaultIdleCheckMax = 24 * time.Second
)

type Options struct {
	// Control, if set, is called on the adapter's own sockets before they
	// are bound or connected, e.g. to set a firewall mark so they bypass the
	// tunnel. REALITY's detection of the target's records at Listen dials
	// with a plain net.Dial, without it.
	Control func(network, address string, c syscall.RawConn) error
	// Now nil means time.Now. REALITY's own freshness check, behind the
	// listener's, uses the real clock.
	Now func() time.Time
	// TrustTargetRoots, for tests and the lab only, replaces the system
	// roots Listen verifies the target's certificate against.
	TrustTargetRoots *x509.CertPool
	// ConnectTimeout bounds each TCP connect of a dial; zero:
	// DefaultConnectTimeout.
	ConnectTimeout time.Duration
	// NotSentLowat bounds, in bytes, what a link's TCP connection holds
	// not yet sent (transport.SetTCPNotSentLowat); zero leaves the kernel's
	// default. A socket that refuses it fails the dial, or is closed instead
	// of becoming a link.
	NotSentLowat int
	// NotSentAuto, in place of NotSentLowat, sets each link's bound from
	// the path layer's view of it (NotSentFor). A socket that refuses it
	// keeps the kernel's own bound.
	NotSentAuto bool
	// Log gets what the adapter can report to no caller: an accepted
	// connection closed because its socket refused NotSentLowat.
	Log *slog.Logger
}

type Transport struct {
	control func(network, address string, c syscall.RawConn) error
	now     func() time.Time
	// now.Sub(start), but for tests that move a fake clock.
	elapsed     func(start, now time.Time) time.Duration
	targetRoots *x509.CertPool // nil: the system roots
	checks      *targetChecks
	sent        *transport.SendMeter
	connect     time.Duration // per TCP connect attempt
	notSent     int
	notSentAuto bool
	// transport.SetTCPNotSentLowat, which tests replace.
	setNotSent func(net.Conn, int) (bool, error)
	// lossWindow is the default's but in tests; readResends is
	// transport.TCPResends, which tests replace.
	lossThreshold float64
	lossWindow    uint64
	readResends   func(net.Conn) (transport.Resends, bool)
	coalesce      bool
	log           *slog.Logger
}

var _ transport.Transport = (*Transport)(nil)

func New(o Options) *Transport {
	t := &Transport{control: o.Control, now: o.Now, targetRoots: o.TrustTargetRoots, checks: newTargetChecks(), sent: &transport.SendMeter{}, elapsed: func(start, now time.Time) time.Duration { return now.Sub(start) }, coalesce: true}
	if t.now == nil {
		t.now = time.Now
	}
	t.connect, t.notSent, t.notSentAuto, t.log = o.ConnectTimeout, o.NotSentLowat, o.NotSentAuto, o.Log
	t.setNotSent = transport.SetTCPNotSentLowat
	t.readResends = transport.TCPResends
	if t.log == nil {
		t.log = slog.New(slog.DiscardHandler)
	}
	if t.connect <= 0 {
		t.connect = DefaultConnectTimeout
	}
	t.checks.now = t.now
	return t
}

func (t *Transport) Name() string { return Name }

func (t *Transport) Network() string { return "tcp" }

func (t *Transport) Dialer() transport.Dialer { return t }

func (t *Transport) DefaultTiming() transport.Timing {
	return transport.Timing{WakeupLimit: DefaultWakeupLimit, IdleCheckMin: DefaultIdleCheckMin, IdleCheckMax: DefaultIdleCheckMax}
}

func (t *Transport) Overhead(s transport.Shaping) int {
	return Overhead + effectiveShaping(s).Padding.Growth()
}

func (t *Transport) SendStats() transport.SendStats { return t.sent.Stats() }

func (t *Transport) CheckEndpoint(endpoint string, cfg transport.DialConfig) error {
	_, err := checkDial(endpoint, cfg)
	return err
}

func checkDial(endpoint string, cfg transport.DialConfig) (linksettings.RealityDial, error) {
	d, err := linksettings.ParseRealityDial(endpoint, cfg.Credential, cfg.Settings)
	if err != nil {
		return d, err
	}
	return d, checkShaping(cfg.Shaping)
}

func (t *Transport) CheckInbound(pl transport.PeerLink) error {
	if err := linksettings.CheckRealityInbound(pl.Verifier, pl.Settings); err != nil {
		return err
	}
	return checkShaping(pl.Shaping)
}

var support = transport.ShapingSupport{Padding: true}

func checkShaping(s transport.Shaping) error {
	return support.CheckBounds(Name, s, MaxRandomPadding, maxUnit)
}
