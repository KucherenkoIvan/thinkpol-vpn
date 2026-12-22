package keyfile

import (
	"fmt"
	"slices"
	"strings"
)

type Field struct {
	Name string
	// Prefix names the value's kind; empty for a value that isn't a key
	// (the IPv6 network).
	Prefix string
	// Kind is for messages.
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

func NodeID() Field              { return nodeID }
func MapPrivateKey() Field       { return mapPrivateKey }
func MapPublicKey() Field        { return mapPublicKey }
func WireGuardPrivateKey() Field { return wireGuardPrivateKey }
func WireGuardPublicKey() Field  { return wireGuardPublicKey }
func SpaceID() Field             { return spaceID }
func IPv6Network() Field         { return ipv6Network }
func SigningPrivateKey() Field   { return signingPrivateKey }
func SigningPublicKey() Field    { return signingPublicKey }
func RecoveryPrivateKey() Field  { return recoveryPrivateKey }
func RecoveryPublicKey() Field   { return recoveryPublicKey }

var fields = []Field{
	nodeID, mapPrivateKey, mapPublicKey, wireGuardPrivateKey, wireGuardPublicKey,
	spaceID, ipv6Network, signingPrivateKey, signingPublicKey, recoveryPrivateKey, recoveryPublicKey,
}

func Fields() []Field { return slices.Clone(fields) }

// A File is one key file's layout: its fields, in the order keygen writes them.
// A reader takes each of them once and nothing else.
type File struct {
	Name   string
	fields []Field
}

func (f File) Fields() []Field { return slices.Clone(f.fields) }

// A node's NodeKey is <name>.key on the machine that makes keys and node.key in
// the node's state directory.
var (
	nodeKey     = File{"node.key", []Field{nodeID, mapPrivateKey, wireGuardPrivateKey}}
	nodePublic  = File{"<name>.pub", []Field{nodeID, mapPublicKey, wireGuardPublicKey}}
	spacePublic = File{"space.pub", []Field{spaceID, signingPublicKey, recoveryPublicKey}}
	spaceKey    = File{"space.key", []Field{spaceID, ipv6Network, signingPrivateKey}}
	recoveryKey = File{"recovery.key", []Field{spaceID, recoveryPrivateKey}}
)

func NodeKey() File     { return nodeKey }
func NodePublic() File  { return nodePublic }
func SpacePublic() File { return spacePublic }
func SpaceKey() File    { return spaceKey }
func RecoveryKey() File { return recoveryKey }

var files = []File{nodeKey, nodePublic, spacePublic, spaceKey, recoveryKey}

func Files() []File { return slices.Clone(files) }

// Format takes v as hex, or the network.
func (f Field) Format(v string) string { return f.Prefix + v }

// Value strips f's prefix off s. A value typed as another field's is refused, in
// a field without a prefix too. Errors are fragments, for the caller to put after
// the file, line and field, and never quote the value: it may be a private key.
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
