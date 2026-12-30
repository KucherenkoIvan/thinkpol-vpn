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

// The names of the built-in transports.
const (
	UDP     = "udp"
	Reality = "reality"
	P2P     = "p2p"
)

// NeedsAddress reports whether the transport's endpoints and listeners are an IP address and a
// port: true for [UDP] and [Reality], false for [P2P] and for a name this package doesn't know,
// which may need none.
func NeedsAddress(transport string) bool { return transport == UDP || transport == Reality }

const (
	// MinSecretSize is the least length in bytes of udp's credential, a random secret that
	// both ends share.
	MinSecretSize = 32
	// ShortIDSize is the length in bytes of reality's credential, the short id: a random
	// secret that both ends share. The dialing end sends it encrypted in its first message.
	ShortIDSize = 8
	// KeySize is the length in bytes of a reality listener's X25519 keys, private and public.
	KeySize = 32
	// FingerprintChrome names the browser whose first TLS message reality's dialing end sends.
	// It is the default and the only one.
	FingerprintChrome = "chrome"
	// MinLinkMTU is the least MTU to give the network under a link. It leaves the packets
	// inside a udp link 576 bytes, the least that IPv4 may be given.
	MinLinkMTU = 756
)

// The bounds of a link's timings, which [WakeupLimitFits], [IdleCheckFits] and
// [RedialIntervalFits] check.
const (
	MaxWakeupLimit    = 30 * time.Second
	MinIdleCheck      = 5 * time.Second
	MaxIdleCheck      = 10 * time.Minute
	MaxRedialInterval = time.Hour
)

// WakeupLimitFits reports whether d can be a link's wakeup limit: how much longer than usual an
// answer may take, as from a phone that has to wake up, before the link counts as dead. Whole
// seconds, from 0 to [MaxWakeupLimit].
func WakeupLimitFits(d time.Duration) bool {
	return d >= 0 && d <= MaxWakeupLimit && d%time.Second == 0
}

// IdleCheckFits reports whether a wait between least and most can be a link's idle check: how
// long a link is quiet, drawn anew each time, before one end asks the other whether it is still
// there. Whole seconds, from [MinIdleCheck] to [MaxIdleCheck], least not above most.
func IdleCheckFits(least, most time.Duration) bool {
	return MinIdleCheck <= least && least <= most && most <= MaxIdleCheck && least%time.Second == 0 && most%time.Second == 0
}

// RedialIntervalFits reports whether d can be a redial interval: an endpoint is dialed at most
// once in that time. Whole milliseconds, from 0, which is no limit, to [MaxRedialInterval].
func RedialIntervalFits(d time.Duration) bool {
	return d >= 0 && d <= MaxRedialInterval && d%time.Millisecond == 0
}

// ErrReality is what the checks of a reality link return for settings that no link can have.
var ErrReality = errors.New("reality: unusable settings")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrReality, fmt.Sprintf(format, args...))
}

// ParseEndpoint reads an address to dial: an IP address, never a name, and a port, as in
// "192.0.2.1:443" or "[2001:db8::1]:443". The unspecified address and port 0 are errors, so it
// isn't for addresses to listen on. An IPv4 address in IPv6's notation is returned as IPv4.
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

// CheckUDPDial checks the dialing end of a [UDP] link: its endpoint, a credential of at least
// [MinSecretSize] bytes, and settings that decode as a UdpDialSettings; nil settings are fine.
func CheckUDPDial(endpoint string, credential, settings []byte) error {
	if _, err := ParseEndpoint(endpoint); err != nil {
		return fmt.Errorf("udp: endpoint: %w", err)
	}
	if len(credential) < MinSecretSize {
		return fmt.Errorf("udp: credential is %d bytes, need at least %d", len(credential), MinSecretSize)
	}
	return proto.Unmarshal(settings, &transportv1.UdpDialSettings{})
}

// CheckUDPInbound checks what the listening end has of one [UDP] link: a verifier of at least
// [MinSecretSize] bytes, and settings that decode as a UdpInboundSettings; nil ones are fine.
func CheckUDPInbound(verifier, settings []byte) error {
	if len(verifier) < MinSecretSize {
		return fmt.Errorf("udp: verifier is %d bytes, need at least %d", len(verifier), MinSecretSize)
	}
	return proto.Unmarshal(settings, &transportv1.UdpInboundSettings{})
}

// P2PSettings returns the settings of the dialing end of a [P2P] link: the address inside the
// VPN of the machine that it leads to.
func P2PSettings(peer netip.Addr) []byte { return []byte(peer.String()) }

// ParseP2PDial checks the dialing end of a [P2P] link and returns the address that [P2PSettings]
// was given. The endpoint must be empty, and the credential at least [MinSecretSize] bytes.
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

// RealityDial is the dialing end of a [Reality] link, as [ParseRealityDial] reads it.
type RealityDial struct {
	Endpoint   netip.AddrPort
	ShortID    [ShortIDSize]byte
	ServerName string          // the site's name in the TLS handshake
	ServerKey  *ecdh.PublicKey // the listener's X25519 key
}

// ParseRealityDial checks and reads the dialing end of a [Reality] link: its endpoint, a short id
// as the credential, and settings that are a RealityDialSettings with a server name, a public
// key of [KeySize] bytes and no fingerprint but [FingerprintChrome].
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

// ParseShortID reads a [Reality] link's credential, which is [ShortIDSize] bytes.
func ParseShortID(b []byte) ([ShortIDSize]byte, error) {
	var id [ShortIDSize]byte
	if len(b) != ShortIDSize {
		return id, invalid("a short id is %d bytes, not %d", len(b), ShortIDSize)
	}
	copy(id[:], b)
	return id, nil
}

// CheckRealityInbound checks what the listening end has of one [Reality] link: the short id and
// settings that decode as a RealityInboundSettings; nil ones are fine.
func CheckRealityInbound(verifier, settings []byte) error {
	if _, err := ParseShortID(verifier); err != nil {
		return err
	}
	if err := proto.Unmarshal(settings, &transportv1.RealityInboundSettings{}); err != nil {
		return invalid("inbound settings: %v", err)
	}
	return nil
}

// OverlayMTU returns the longest packet, in bytes, that fits into a link: what is left of
// linkMTU, the MTU of the network under it, after the transport's and WireGuard's headers, and at
// most 8134. It is
// for a link without shaping, the padding and delays that a link may add. linkMTU is 0 where
// nobody set one: then udp counts with 1460. A reality link leaves 1370 whatever linkMTU is, as
// TCP cuts the packets to fit. It counts every other transport as udp.
func OverlayMTU(transport string, linkMTU int) int {
	// dataplane's OverlayBudget works the same out from the transport itself, and its tests
	// compare the two.
	if transport == Reality {
		return 1370
	}
	if linkMTU == 0 {
		linkMTU = 1460
	}
	// Past 8134 the packet itself is as long as a link carries.
	return min(linkMTU-180, 8134)
}
