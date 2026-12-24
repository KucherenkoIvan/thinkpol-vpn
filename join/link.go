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

var ErrLink = errors.New("join: not a whole thinkpol link")

// Link reserves a place in a space for one machine, on one server.
type Link struct {
	// Server is how to reach the server. Its LinkMTU and Previous aren't in the
	// text.
	Server netmap.Endpoint
	Space  netmap.SpaceID
	// SigningKey is the space's: the machine takes only a map it signed.
	SigningKey ed25519.PublicKey
	// Admin is the admin app's key, which requests are sealed to.
	Admin netmap.NodePublicKey
	// Until has whole seconds. ParseLink reads a link that has ended too.
	Until time.Time
}

func (l Link) check() error {
	a := l.Server.Address
	switch {
	case !a.Addr().IsValid() || a.Addr().IsUnspecified() || a.Addr().Zone() != "" || a.Addr().Is4In6() || a.Port() == 0:
		return fmt.Errorf("%w: the server's address", ErrLink)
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
	}
	return fmt.Errorf("transport %q", e.Transport)
}

// Encode returns the link's text.
func (l Link) Encode() (string, error) {
	if err := l.check(); err != nil {
		return "", err
	}
	addr, err := l.Server.Address.MarshalBinary()
	if err != nil {
		return "", err
	}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(&joinv1.Link{
		Address: addr, Transport: l.Server.Transport, Credential: l.Server.Credential,
		Settings: l.Server.Settings, Shaping: l.Server.Shaping,
		SpaceId: l.Space[:], SigningPublicKey: l.SigningKey, AdminPublicKey: l.Admin[:], Until: l.Until.Unix(),
	})
	if err != nil {
		return "", err
	}
	text := linkPrefix + linkEncoding.EncodeToString(b)
	if len(text) > maxLink {
		return "", fmt.Errorf("%w: %d characters", ErrLink, len(text))
	}
	return text, nil
}

// ParseLink takes the text as pasted, with space around it or line breaks in it.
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
	var addr netip.AddrPort
	if addr.UnmarshalBinary(pb.GetAddress()) != nil ||
		!fill(l.Space[:], pb.GetSpaceId()) || !fill(l.Admin[:], pb.GetAdminPublicKey()) {
		return Link{}, ErrLink
	}
	l.Server.Address = addr
	return l, l.check()
}

func fill(to, from []byte) bool {
	return len(to) == len(from) && copy(to, from) == len(to)
}
