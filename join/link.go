package join

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	joinv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/join/v1"
)

const linkPrefix = "thinkpol://join/"

var linkEncoding = base64.RawURLEncoding

// maxLink is several times a real link's length.
const maxLink = 2048

// ErrLink is what [ParseLink] and [Link.Encode] return for a link with a part missing, damaged or
// out of bounds.
var ErrLink = errors.New("join: not a whole join link")

// Link is an invitation for one machine: how to reach a server of the space and ask there. All
// fields must be set, ServerKey and Outside only as they say.
type Link struct {
	// Server is how to reach the server: one of the transports of package linksettings, its
	// address, settings and secret. LinkMTU and Previous don't get into the text. With the
	// transport linksettings.P2P there is no address, and the secret is a WireGuard private
	// key made for this link.
	Server netmap.Endpoint
	// ServerKey, the server's WireGuard key, and Outside, public servers that help two
	// machines find each other, are set with the transport linksettings.P2P and no other.
	ServerKey netmap.WireGuardKey
	Outside   netmap.Outside
	Space     netmap.SpaceID
	// SigningKey is the space's public signing key: the machine takes only a map it signed.
	SigningKey ed25519.PublicKey
	// Admin is the app's key: what [Request.Seal] takes.
	Admin netmap.NodePublicKey
	// Until is the end date, to the second.
	Until time.Time
}

func (l Link) check() error {
	a, p2p := l.Server.Address, l.Server.Transport == linksettings.P2P
	switch {
	case p2p && a != netip.AddrPort{}, p2p == l.ServerKey.IsZero(),
		p2p != (len(l.Outside.STUN) > 0), p2p != (len(l.Outside.NostrRelays) > 0), l.Outside.Validate() != nil:
		return fmt.Errorf("%w: what finds the server", ErrLink)
	case p2p:
	case !a.Addr().IsValid() || a.Addr().IsUnspecified() || a.Addr().Zone() != "" || a.Addr().Is4In6() || a.Port() == 0:
		return fmt.Errorf("%w: the server's address", ErrLink)
	}
	switch {
	case checkDial(l.Server) != nil:
		return fmt.Errorf("%w: how to reach the server: %w", ErrLink, checkDial(l.Server))
	case l.Space.IsZero():
		return fmt.Errorf("%w: the space", ErrLink)
	case len(l.SigningKey) != ed25519.PublicKeySize || l.Admin.Check() != nil:
		return fmt.Errorf("%w: a key", ErrLink)
	case l.Until.Unix() <= 0:
		return fmt.Errorf("%w: the end date", ErrLink)
	}
	return nil
}

// checkDial knows the built-in transports: this machine can't dial another one.
func checkDial(e netmap.Endpoint) error {
	switch e.Transport {
	case linksettings.UDP:
		return linksettings.CheckUDPDial(e.Address.String(), e.Credential, e.Settings)
	case linksettings.Reality:
		_, err := linksettings.ParseRealityDial(e.Address.String(), e.Credential, e.Settings)
		return err
	case linksettings.P2P:
		if len(e.Credential) != len(netmap.WireGuardPrivateKey{}) {
			return fmt.Errorf("a secret of %d bytes, not a WireGuard key", len(e.Credential))
		}
		_, err := linksettings.ParseP2PDial("", e.Credential, e.Settings)
		return err
	}
	return fmt.Errorf("transport %q", e.Transport)
}

// Encode returns the link's text, or [ErrLink] if [ParseLink] wouldn't take it back.
func (l Link) Encode() (string, error) {
	if err := l.check(); err != nil {
		return "", err
	}
	pb := &joinv1.Link{
		Transport: l.Server.Transport, Credential: l.Server.Credential, Settings: l.Server.Settings, Shaping: l.Server.Shaping,
		SpaceId: l.Space[:], SigningPublicKey: l.SigningKey, AdminPublicKey: l.Admin[:], Until: l.Until.Unix(),
	}
	if l.Server.Transport == linksettings.P2P {
		pb.ServerWireguardPublicKey = l.ServerKey[:]
		for _, a := range l.Outside.STUN {
			pb.StunServers = append(pb.StunServers, addrBytes(a))
		}
		for _, r := range l.Outside.NostrRelays {
			pb.NostrRelays = append(pb.NostrRelays, &joinv1.NostrRelay{Url: r.URL, Address: addrBytes(r.Address)})
		}
	} else {
		pb.Address = addrBytes(l.Server.Address)
	}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(pb)
	if err != nil {
		return "", err
	}
	text := linkPrefix + linkEncoding.EncodeToString(b)
	if len(text) > maxLink {
		return "", fmt.Errorf("%w: %d characters", ErrLink, len(text))
	}
	return text, nil
}

// ParseLink reads a link's text as somebody pasted it, with spaces around it or line breaks in
// it. It doesn't compare Until with the clock: the caller does.
func ParseLink(text string) (Link, error) {
	text = strings.Join(strings.Fields(text), "")
	body, ok := strings.CutPrefix(text, linkPrefix)
	if !ok || len(text) > maxLink {
		return Link{}, ErrLink
	}
	b, err := linkEncoding.DecodeString(body)
	if err != nil {
		return Link{}, ErrLink
	}
	var pb joinv1.Link
	if err := proto.Unmarshal(b, &pb); err != nil {
		return Link{}, ErrLink
	}
	l := Link{
		Server:     netmap.Endpoint{Transport: pb.GetTransport(), Credential: pb.GetCredential(), Settings: pb.GetSettings(), Shaping: pb.GetShaping()},
		SigningKey: pb.GetSigningPublicKey(), Until: time.Unix(pb.GetUntil(), 0),
	}
	if !fill(l.Space[:], pb.GetSpaceId()) || !fill(l.Admin[:], pb.GetAdminPublicKey()) || findingFromProto(&l, &pb) != nil {
		return Link{}, ErrLink
	}
	return l, l.check()
}

// findingFromProto reads what the machine finds the server by.
func findingFromProto(l *Link, pb *joinv1.Link) error {
	if l.Server.Transport != linksettings.P2P {
		return l.Server.Address.UnmarshalBinary(pb.GetAddress())
	}
	if !fill(l.ServerKey[:], pb.GetServerWireguardPublicKey()) {
		return ErrLink
	}
	l.Outside.STUN = make([]netip.AddrPort, len(pb.GetStunServers()))
	for i, b := range pb.GetStunServers() {
		if err := l.Outside.STUN[i].UnmarshalBinary(b); err != nil {
			return err
		}
	}
	l.Outside.NostrRelays = make([]netmap.NostrRelay, len(pb.GetNostrRelays()))
	for i, r := range pb.GetNostrRelays() {
		l.Outside.NostrRelays[i].URL = r.GetUrl()
		if err := l.Outside.NostrRelays[i].Address.UnmarshalBinary(r.GetAddress()); err != nil {
			return err
		}
	}
	return nil
}

func addrBytes(a netip.AddrPort) []byte {
	b, _ := a.MarshalBinary() // never fails
	return b
}

func fill(to, from []byte) bool {
	return len(to) == len(from) && copy(to, from) == len(to)
}
