package netmap

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"golang.org/x/crypto/curve25519"
)

// SpaceID names a space. It is random and never changes.
type SpaceID [16]byte

// NodeID names a node in one space. It is random and says nothing about the machine, which has
// another one in every space.
type NodeID [8]byte

// WireGuardKey is a WireGuard public key.
type WireGuardKey [32]byte

// NodePublicKey is a node's map key, the X25519 public key that its section is sealed to. It is
// not the node's WireGuard key.
type NodePublicKey [32]byte

// NodePrivateKey opens the node's section. Make it on the node and never copy it off.
type NodePrivateKey [32]byte

// NewSpaceID returns a new random id.
func NewSpaceID() SpaceID {
	var id SpaceID
	_, _ = rand.Read(id[:]) // never fails
	return id
}

// NewNodeID returns a new random id.
func NewNodeID() NodeID {
	var id NodeID
	_, _ = rand.Read(id[:])
	return id
}

// GenerateNodeKey returns a new map key.
func GenerateNodeKey() NodePrivateKey {
	var k NodePrivateKey
	_, _ = rand.Read(k[:])
	return k
}

// Public returns the public half.
func (k NodePrivateKey) Public() NodePublicKey {
	pub, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		// X25519 with the base point never yields the all-zero output.
		panic(fmt.Sprintf("netmap: deriving a node public key: %v", err))
	}
	return NodePublicKey(pub)
}

// String doesn't show the key.
func (NodePrivateKey) String() string { return "NodePrivateKey(redacted)" }

// GoString is String, for %#v.
func (k NodePrivateKey) GoString() string { return k.String() }

// String is the id in lowercase hex.
func (id SpaceID) String() string { return hex.EncodeToString(id[:]) }

// IsZero reports whether the id is unset.
func (id SpaceID) IsZero() bool { return id == SpaceID{} }

// String is the id in lowercase hex.
func (id NodeID) String() string { return hex.EncodeToString(id[:]) }

// IsZero reports whether the id is unset.
func (id NodeID) IsZero() bool { return id == NodeID{} }

// String is the key in lowercase hex.
func (k WireGuardKey) String() string { return hex.EncodeToString(k[:]) }

// IsZero reports whether the key is unset.
func (k WireGuardKey) IsZero() bool { return k == WireGuardKey{} }

// String is the key in lowercase hex.
func (k NodePublicKey) String() string { return hex.EncodeToString(k[:]) }

// IsZero reports whether the key is unset.
func (k NodePublicKey) IsZero() bool { return k == NodePublicKey{} }

// ParseSpaceID reads 32 hex digits.
func ParseSpaceID(s string) (SpaceID, error) { return parseHex[SpaceID]("space id", s) }

// ParseNodeID reads 16 hex digits.
func ParseNodeID(s string) (NodeID, error) { return parseHex[NodeID]("node id", s) }

// ParseNodePublicKey reads 64 hex digits and checks the key with [NodePublicKey.Check].
func ParseNodePublicKey(s string) (NodePublicKey, error) {
	k, err := parseHex[NodePublicKey]("node public key", s)
	if err != nil {
		return k, err
	}
	return k, k.Check()
}

// probeScalar is any fixed non-zero scalar: X25519 with it fails exactly
// for the low-order points, whose product with every clamped scalar is zero.
var probeScalar = [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

// Check returns an error for 32 bytes that aren't the public half of any [NodePrivateKey], such
// as all zeros. What is sealed to some of those, anybody can open.
func (k NodePublicKey) Check() error {
	if k[31]&0x80 != 0 {
		return fmt.Errorf("netmap: node public key %v: top bit set", k)
	}
	// p = 2^255 - 19, little-endian: ed ff … ff 7f.
	if k[31] == 0x7f && k[0] >= 0xed && allFF(k[1:31]) {
		return fmt.Errorf("netmap: node public key %v: not reduced modulo 2^255-19", k)
	}
	if _, err := curve25519.X25519(probeScalar[:], k[:]); err != nil {
		return fmt.Errorf("netmap: node public key %v: low-order point", k)
	}
	return nil
}

func allFF(b []byte) bool {
	for _, c := range b {
		if c != 0xff {
			return false
		}
	}
	return true
}

// ParseWireGuardKey reads a public key from 64 hex digits, not the base64 that WireGuard's own
// tools write.
func ParseWireGuardKey(s string) (WireGuardKey, error) {
	return parseHex[WireGuardKey]("WireGuard key", s)
}

func parseHex[T ~[8]byte | ~[16]byte | ~[32]byte](what, s string) (T, error) {
	var v T
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(v) {
		return v, fmt.Errorf("netmap: %s must be %d hex bytes", what, len(v))
	}
	return T(b), nil
}

// ParseNodePrivateKey reads 64 hex digits. The error doesn't quote them.
func ParseNodePrivateKey(s string) (NodePrivateKey, error) {
	return parseHex[NodePrivateKey]("node private key", s)
}

// WireGuardPrivateKey is a node's WireGuard key. Make it on the node and never copy it off.
type WireGuardPrivateKey [32]byte

// GenerateWireGuardKey returns a new key, as `wg genkey` makes one.
func GenerateWireGuardKey() WireGuardPrivateKey {
	var k WireGuardPrivateKey
	_, _ = rand.Read(k[:])
	k[0] &= 248
	k[31] = k[31]&127 | 64
	return k
}

// Public returns the public half.
func (k WireGuardPrivateKey) Public() WireGuardKey {
	pub, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		// X25519 with the base point never yields the all-zero output.
		panic(fmt.Sprintf("netmap: deriving a WireGuard public key: %v", err))
	}
	return WireGuardKey(pub)
}

// String doesn't show the key.
func (WireGuardPrivateKey) String() string { return "WireGuardPrivateKey(redacted)" }

// GoString is String, for %#v.
func (k WireGuardPrivateKey) GoString() string { return k.String() }

// ParseWireGuardPrivateKey reads 64 hex digits. The error doesn't quote them.
func ParseWireGuardPrivateKey(s string) (WireGuardPrivateKey, error) {
	return parseHex[WireGuardPrivateKey]("WireGuard private key", s)
}
