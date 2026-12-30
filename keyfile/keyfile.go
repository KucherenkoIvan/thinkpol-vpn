package keyfile

import (
	"fmt"
	"slices"
	"strings"
)

// Field is one line of a key file. Compare fields with ==.
type Field struct {
	Name string // as in the file, such as node-id
	// Prefix names the value's kind; empty for a value that isn't a key
	// (the IPv6 network).
	Prefix string
	// Kind names it for people, such as "a node id".
	Kind string
}

// Unexported so no package can change the table; the functions below return
// copies.
var (
	nodeID              = Field{Name: "node-id", Prefix: "tpnid:", Kind: "a node id"}
	mapPrivateKey       = Field{Name: "map-private-key", Prefix: "tpmapsk:", Kind: "a map private key"}
	mapPublicKey        = Field{Name: "map-public-key", Prefix: "tpmappk:", Kind: "a map public key"}
	wireGuardPrivateKey = Field{Name: "wireguard-private-key", Prefix: "tpwgsk:", Kind: "a WireGuard private key"}
	wireGuardPublicKey  = Field{Name: "wireguard-public-key", Prefix: "tpwgpk:", Kind: "a WireGuard public key"}
	spaceID             = Field{Name: "space-id", Prefix: "tpsid:", Kind: "a space id"}
	ipv6Network         = Field{Name: "ipv6-network", Kind: "the space's IPv6 network"}
	signingPrivateKey   = Field{Name: "signing-private-key", Prefix: "tpsignsk:", Kind: "a signing private key"}
	signingPublicKey    = Field{Name: "signing-public-key", Prefix: "tpsignpk:", Kind: "a signing public key"}
	recoveryPrivateKey  = Field{Name: "recovery-private-key", Prefix: "tprecsk:", Kind: "a recovery private key"}
	recoveryPublicKey   = Field{Name: "recovery-public-key", Prefix: "tprecpk:", Kind: "a recovery public key"}
)

// NodeID is the field node-id.
func NodeID() Field { return nodeID }

// MapPrivateKey is map-private-key: it opens the node's part of the map.
func MapPrivateKey() Field { return mapPrivateKey }

// MapPublicKey is map-public-key: the node's part of the map is sealed to it.
func MapPublicKey() Field { return mapPublicKey }

// WireGuardPrivateKey is wireguard-private-key.
func WireGuardPrivateKey() Field { return wireGuardPrivateKey }

// WireGuardPublicKey is wireguard-public-key.
func WireGuardPublicKey() Field { return wireGuardPublicKey }

// SpaceID is space-id.
func SpaceID() Field { return spaceID }

// IPv6Network is ipv6-network, the one field whose value has no prefix.
func IPv6Network() Field { return ipv6Network }

// SigningPrivateKey is signing-private-key, which signs maps.
func SigningPrivateKey() Field { return signingPrivateKey }

// SigningPublicKey is signing-public-key.
func SigningPublicKey() Field { return signingPublicKey }

// RecoveryPrivateKey is recovery-private-key.
func RecoveryPrivateKey() Field { return recoveryPrivateKey }

// RecoveryPublicKey is recovery-public-key.
func RecoveryPublicKey() Field { return recoveryPublicKey }

var fields = []Field{
	nodeID, mapPrivateKey, mapPublicKey, wireGuardPrivateKey, wireGuardPublicKey,
	spaceID, ipv6Network, signingPrivateKey, signingPublicKey, recoveryPrivateKey, recoveryPublicKey,
}

// Fields returns every field there is.
func Fields() []Field { return slices.Clone(fields) }

// File is the layout of one kind of key file: its fields in the order they are written. A
// file holds each of them once and no other.
type File struct {
	Name   string // the file's usual name; for a node's public file, the pattern "<name>.pub"
	fields []Field
}

// Fields returns the file's fields in order.
func (f File) Fields() []Field { return slices.Clone(f.fields) }

// A node's NodeKey is <name>.key on the machine that makes keys and node.key in
// the node's space directory.
var (
	nodeKey     = File{"node.key", []Field{nodeID, mapPrivateKey, wireGuardPrivateKey}}
	nodePublic  = File{"<name>.pub", []Field{nodeID, mapPublicKey, wireGuardPublicKey}}
	spacePublic = File{"space.pub", []Field{spaceID, signingPublicKey, recoveryPublicKey}}
	spaceKey    = File{"space.key", []Field{spaceID, ipv6Network, signingPrivateKey}}
	recoveryKey = File{"recovery.key", []Field{spaceID, recoveryPrivateKey}}
)

// NodeKey is a node's private file.
func NodeKey() File { return nodeKey }

// NodePublic is a node's public file, for whoever builds the map.
func NodePublic() File { return nodePublic }

// SpacePublic is what a node checks a map with.
func SpacePublic() File { return spacePublic }

// SpaceKey is the admin's: it signs maps.
func SpaceKey() File { return spaceKey }

// RecoveryKey is the admin's to keep offline: it can name another signing key.
func RecoveryKey() File { return recoveryKey }

// format takes v as hex, or the network.
func (f Field) format(v string) string { return f.Prefix + v }

// Value returns s without f's prefix, and refuses one with another field's prefix or, where f
// has one, with none. It doesn't look at the rest: whether that is hex of the right length is
// for the caller. The error is the end of a sentence, to follow the file, line and field, as
// in "holds a map public key (tpmappk:), not a map private key (tpmapsk:)". It never quotes s,
// which may be a private key.
func (f Field) Value(s string) (string, error) {
	if f.Prefix != "" {
		if v, ok := strings.CutPrefix(s, f.Prefix); ok {
			return v, nil
		}
	}
	for _, o := range fields {
		if o.Prefix != "" && strings.HasPrefix(s, o.Prefix) {
			want := f.Kind
			if f.Prefix != "" {
				want += " (" + f.Prefix + ")"
			}
			return "", fmt.Errorf("holds %s (%s), not %s", o.Kind, o.Prefix, want)
		}
	}
	if f.Prefix == "" {
		return s, nil
	}
	return "", fmt.Errorf("must start with %s, naming its kind", f.Prefix)
}
