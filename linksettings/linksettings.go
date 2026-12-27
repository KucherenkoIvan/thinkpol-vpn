package linksettings

import (
	"crypto/ecdh"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"google.golang.org/protobuf/proto"

	transportv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/transport/v1"
)

// The transports' names in the map.
const (
	UDP     = "udp"
	Reality = "reality"
	P2P     = "p2p"
)

// NeedsAddress reports whether a transport's endpoints and listeners are an IP
// and a port. One this package doesn't know may do without.
func NeedsAddress(transport string) bool { return transport == UDP || transport == Reality }

const (
	// MinSecretSize is of udp's credential, the secret both ends share.
	MinSecretSize = 32
	// ShortIDSize is the size of reality's credential: the short id a device
	// seals into its ClientHello, a shared secret.
	ShortIDSize = 8
	// KeySize is the size of a reality listener's X25519 keys.
	KeySize = 32
	// FingerprintChrome is the ClientHello reality's dialer imitates by default.
	FingerprintChrome = "chrome"
	// MinLinkMTU leaves the overlay its minimum of 576 on an unshaped udp link,
	// the built-in transport with the most overhead (dataplane's tests check it).
	MinLinkMTU = 756
)

// The bounds of a link's timings, in config.json and in the map.
const (
	MaxWakeupLimit    = 30 * time.Second
	MinIdleCheck      = 5 * time.Second
	MaxIdleCheck      = 10 * time.Minute
	MaxRedialInterval = time.Hour
)

func WakeupLimitFits(d time.Duration) bool {
	return d >= 0 && d <= MaxWakeupLimit && d%time.Second == 0
}

// IdleCheckFits is about a range that both ends of a link are given in whole seconds.
func IdleCheckFits(least, most time.Duration) bool {
	return MinIdleCheck <= least && least <= most && most <= MaxIdleCheck && least%time.Second == 0 && most%time.Second == 0
}

func RedialIntervalFits(d time.Duration) bool {
	return d >= 0 && d <= MaxRedialInterval && d%time.Millisecond == 0
}

var ErrReality = errors.New("reality: unusable settings")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrReality, fmt.Sprintf(format, args...))
}

// ParseEndpoint checks what a dialer dials: an IP literal and a port, neither
// unset. Not for listen addresses, which may be unspecified. An IPv4-mapped
// address is returned as IPv4.
func ParseEndpoint(endpoint string) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(endpoint)
	if err != nil {
		return ap, fmt.Errorf("%q is not an IP literal and port: %w", endpoint, err)
	}
	if ap.Port() == 0 || ap.Addr().IsUnspecified() {
		return ap, fmt.Errorf("%q: no address or port", endpoint)
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), nil
}

func CheckUDPDial(endpoint string, credential, settings []byte) error {
	if _, err := ParseEndpoint(endpoint); err != nil {
		return fmt.Errorf("udp: endpoint: %w", err)
	}
	if len(credential) < MinSecretSize {
		return fmt.Errorf("udp: credential is %d bytes, need at least %d", len(credential), MinSecretSize)
	}
	return proto.Unmarshal(settings, &transportv1.UdpDialSettings{})
}

func CheckUDPInbound(verifier, settings []byte) error {
	if len(verifier) < MinSecretSize {
		return fmt.Errorf("udp: verifier is %d bytes, need at least %d", len(verifier), MinSecretSize)
	}
	return proto.Unmarshal(settings, &transportv1.UdpInboundSettings{})
}

// P2PSettings are a p2p endpoint's: the node to ask for a way, by its address
// in the space.
func P2PSettings(peer netip.Addr) []byte { return []byte(peer.String()) }

// ParseP2PDial returns whom to ask.
func ParseP2PDial(endpoint string, credential, settings []byte) (netip.Addr, error) {
	if endpoint != "" {
		return netip.Addr{}, fmt.Errorf("p2p: endpoint %q: want none, the two ends find each other", endpoint)
	}
	peer, err := netip.ParseAddr(string(settings))
	if err != nil {
		return peer, fmt.Errorf("p2p: settings: whom to ask: %w", err)
	}
	return peer, CheckUDPInbound(credential, nil)
}

type RealityDial struct {
	Endpoint   netip.AddrPort
	ShortID    [ShortIDSize]byte
	ServerName string
	ServerKey  *ecdh.PublicKey
}

func ParseRealityDial(endpoint string, credential, settings []byte) (RealityDial, error) {
	var d RealityDial
	var err error
	if d.Endpoint, err = ParseEndpoint(endpoint); err != nil {
		return d, invalid("endpoint: %v", err)
	}
	if d.ShortID, err = ParseShortID(credential); err != nil {
		return d, err
	}
	var pb transportv1.RealityDialSettings
	if err := proto.Unmarshal(settings, &pb); err != nil {
		return d, invalid("dial settings: %v", err)
	}
	if d.ServerName = pb.GetServerName(); d.ServerName == "" {
		return d, invalid("no server name")
	}
	if len(pb.GetPublicKey()) != KeySize {
		return d, invalid("the public key is %d bytes, not %d", len(pb.GetPublicKey()), KeySize)
	}
	if d.ServerKey, err = ecdh.X25519().NewPublicKey(pb.GetPublicKey()); err != nil {
		return d, invalid("public key: %v", err)
	}
	if f := pb.GetFingerprint(); f != "" && f != FingerprintChrome {
		return d, invalid("fingerprint %q: only %q so far", f, FingerprintChrome)
	}
	return d, nil
}

func ParseShortID(b []byte) ([ShortIDSize]byte, error) {
	var id [ShortIDSize]byte
	if len(b) != ShortIDSize {
		return id, invalid("a short id is %d bytes, not %d", len(b), ShortIDSize)
	}
	copy(id[:], b)
	return id, nil
}

func CheckRealityInbound(verifier, settings []byte) error {
	if _, err := ParseShortID(verifier); err != nil {
		return err
	}
	if err := proto.Unmarshal(settings, &transportv1.RealityInboundSettings{}); err != nil {
		return invalid("inbound settings: %v", err)
	}
	return nil
}

// OverlayMTU is the overlay MTU an unshaped link leaves: what dataplane's
// OverlayBudget works out from the transport itself, whose tests compare the
// two. linkMTU is the map's link_mtu, 0 for none. TCP segments reality's packets
// to fit the path, so no link_mtu applies to it.
func OverlayMTU(transport string, linkMTU int) int {
	if transport == Reality {
		return 1370
	}
	if linkMTU == 0 {
		linkMTU = 1460
	}
	// Past 8134 the packet itself is as long as a link carries.
	return min(linkMTU-180, 8134)
}
