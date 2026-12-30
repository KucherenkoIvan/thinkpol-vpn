package join

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	joinv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/join/v1"
)

// SealedSize is the length in bytes of every sealed join request.
const SealedSize = 512

// maxText bounds each of a join request's strings, in bytes.
const maxText = 64

var (
	// ErrRequest is what [OpenRequest] returns for bytes that aren't a request sealed to this
	// key, or whose keys can't be used.
	ErrRequest = errors.New("join: not a join request this key can open")
	// ErrNothingAsked is what [Request.Seal] returns with both LAN and Tunnel off.
	ErrNothingAsked = errors.New("join: neither lan nor tunnel is asked for")
)

// Request is what a machine tells the admin app about itself. Its strings are for the admin to
// read: both ends drop what isn't printable and cut them to 64 bytes.
type Request struct {
	WireGuardKey netmap.WireGuardKey
	// MapKey is the public key that the machine's own part of the map will be sealed to.
	MapKey netmap.NodePublicKey
	Host   string // the machine's own name
	System string // its operating system
	// Version is that of the machine's thinkpol.
	Version string
	// Name is what the machine's user asks to be called in the space; empty for no wish. It
	// may be one that no map takes: check it with netmap.CheckLabel.
	Name string
	// LAN asks to reach the space's nodes and be reached by them, Tunnel to send the
	// machine's internet traffic through the space. At least one is on.
	LAN, Tunnel bool
}

// Seal returns the request sealed to the app's key: [SealedSize] bytes, other ones each time. It
// doesn't check the request's keys; [OpenRequest] does.
func (r Request) Seal(admin netmap.NodePublicKey) ([]byte, error) {
	if !r.LAN && !r.Tunnel {
		return nil, ErrNothingAsked
	}
	b, err := proto.Marshal(&joinv1.Request{
		WireguardPublicKey: r.WireGuardKey[:], MapPublicKey: r.MapKey[:],
		Host: clean(r.Host), System: clean(r.System), Version: clean(r.Version), Name: clean(r.Name),
		Lan: r.LAN, Tunnel: r.Tunnel,
	})
	if err != nil {
		return nil, err
	}
	return box.SealAnonymous(nil, pad(b, SealedSize-box.AnonymousOverhead), (*[32]byte)(&admin), rand.Reader)
}

// OpenRequest opens a sealed request with the private half of the app's key. Anybody who has
// the join link can make one, so believe nothing in it before the [Code] was compared. Its keys
// are checked, and its strings are fit to show. LAN and Tunnel may both be off.
func OpenRequest(admin netmap.NodePrivateKey, sealed []byte) (Request, error) {
	if len(sealed) != SealedSize {
		return Request{}, fmt.Errorf("%w: %d bytes", ErrRequest, len(sealed))
	}
	public := admin.Public()
	padded, ok := box.OpenAnonymous(nil, sealed, (*[32]byte)(&public), (*[32]byte)(&admin))
	if !ok {
		return Request{}, ErrRequest
	}
	var pb joinv1.Request
	if b, ok := unpad(padded); !ok || proto.Unmarshal(b, &pb) != nil {
		return Request{}, ErrRequest
	}
	r := Request{
		Host: clean(pb.GetHost()), System: clean(pb.GetSystem()), Version: clean(pb.GetVersion()), Name: clean(pb.GetName()),
		LAN: pb.GetLan(), Tunnel: pb.GetTunnel(),
	}
	if !fill(r.WireGuardKey[:], pb.GetWireguardPublicKey()) || r.WireGuardKey.IsZero() ||
		!fill(r.MapKey[:], pb.GetMapPublicKey()) || r.MapKey.Check() != nil {
		return Request{}, fmt.Errorf("%w: its keys", ErrRequest)
	}
	return r, nil
}

func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	for len(s) > maxText {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// The code's cost: about a second on one core of a laptop. Changing it changes
// every code, so both ends must agree on it.
const (
	codePasses = 24
	codeMemory = 64 << 10 // KiB
)

// Code is the six digits that both people compare, such as "417 702". credential is the secret
// in the link's Server, and the keys are the machine's, as in its [Request]. Both ends get the
// same digits from the same input. The digits are made with Argon2id and take about a second and
// 64 MiB on purpose, so that nobody on the way can quickly find other keys with the same ones.
// Don't call it where that would block a user interface.
func Code(space netmap.SpaceID, credential []byte, wireGuard netmap.WireGuardKey, mapKey netmap.NodePublicKey) string {
	return code(space, credential, wireGuard, mapKey, codePasses, codeMemory)
}

func code(space netmap.SpaceID, credential []byte, wireGuard netmap.WireGuardKey, mapKey netmap.NodePublicKey, passes, memory uint32) string {
	salt := sha256.New()
	salt.Write([]byte("thinkpol-vpn join code v1"))
	salt.Write(space[:])
	salt.Write(credential)
	sum := argon2.IDKey(append(wireGuard[:], mapKey[:]...), salt.Sum(nil), passes, memory, 1, 8)
	n := binary.BigEndian.Uint64(sum) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// Padding as a map section's: 0x80, then zeros.
func pad(b []byte, size int) []byte {
	out := make([]byte, size)
	out[copy(out, b)] = 0x80
	return out
}

func unpad(b []byte) ([]byte, bool) {
	return bytes.CutSuffix(bytes.TrimRight(b, "\x00"), []byte{0x80})
}
