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

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
	joinv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/join/v1"
)

// SealedSize is every sealed request's.
const SealedSize = 512

// maxText bounds each of a request's strings, in bytes.
const maxText = 64

var (
	ErrRequest = errors.New("join: not a request this key can open")
	// ErrNothingAsked: neither the overlay nor the tunnel.
	ErrNothingAsked = errors.New("join: neither the overlay nor the tunnel is asked for")
)

// Request is what a machine tells the admin app about itself. Its strings are at
// most 64 bytes, printable: the rest is cut, by both ends.
type Request struct {
	WireGuardKey netmap.WireGuardKey
	// MapKey is the key the machine's map section will be sealed to.
	MapKey netmap.NodePublicKey
	Host   string
	System string
	// Version is thinkpol's.
	Version string
	// Name is what the machine's user asks to be called; empty for no wish. It
	// may not be a name a map takes (netmap.CheckLabel).
	Name string
	// Overlay: reach the space's machines and be reached by them. Tunnel:
	// internet traffic through the space.
	Overlay, Tunnel bool
}

// Seal gives other bytes each time, always SealedSize of them.
func (r Request) Seal(admin netmap.NodePublicKey) ([]byte, error) {
	if !r.Overlay && !r.Tunnel {
		return nil, ErrNothingAsked
	}
	b, err := proto.Marshal(&joinv1.Request{
		WireguardPublicKey: r.WireGuardKey[:], MapPublicKey: r.MapKey[:],
		Host: clean(r.Host), System: clean(r.System), Version: clean(r.Version), Name: clean(r.Name),
		Overlay: r.Overlay, Tunnel: r.Tunnel,
	})
	if err != nil {
		return nil, err
	}
	return box.SealAnonymous(nil, pad(b, SealedSize-box.AnonymousOverhead), (*[32]byte)(&admin), rand.Reader)
}

// OpenRequest's request is a stranger's: only its keys are checked, and its
// strings made fit to show. Whether both switches are off is for the caller.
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
		Overlay: pb.GetOverlay(), Tunnel: pb.GetTunnel(),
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

// Code is the six digits both people compare, as `417 702`: of the machine's
// keys, the space and the place, which the place's credential stands for. It
// takes about a second and 64 MiB on purpose: a server that throws the real
// request away and sends its own can't quickly find keys with the same code.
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
