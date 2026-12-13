package keyfile

import (
	"fmt"
	"strings"
)

// A Field is one line of a key file.
type Field struct {
	// Name is the field's name in the file.
	Name string
	// Was is the field's name before typed values, refused with a hint;
	// empty when the name didn't change.
	Was string
	// Prefix names the value's kind; empty for a value that isn't a key
	// (the IPv6 network).
	Prefix string
	// Kind says what the value is, for messages.
	Kind string
}

// The fields of every key file. node.key holds NodeID, MapPrivateKey and
// WireGuardPrivateKey; <name>.pub NodeID, MapPublicKey and
// WireGuardPublicKey; space.pub SpaceID, SigningPublicKey and
// RecoveryPublicKey; space.key SpaceID, IPv6Network and SigningPrivateKey;
// recovery.key SpaceID and RecoveryPrivateKey.
var (
	NodeID              = Field{Name: "node-id", Prefix: "tpnid:", Kind: "a node id"}
	MapPrivateKey       = Field{Name: "map-private-key", Was: "map-key", Prefix: "tpmapsk:", Kind: "a map private key"}
	MapPublicKey        = Field{Name: "map-public-key", Was: "map-key", Prefix: "tpmappk:", Kind: "a map public key"}
	WireGuardPrivateKey = Field{Name: "wireguard-private-key", Was: "wireguard-key", Prefix: "tpwgsk:", Kind: "a WireGuard private key"}
	WireGuardPublicKey  = Field{Name: "wireguard-public-key", Was: "wireguard-key", Prefix: "tpwgpk:", Kind: "a WireGuard public key"}
	SpaceID             = Field{Name: "space-id", Prefix: "tpsid:", Kind: "a space id"}
	IPv6Network         = Field{Name: "ipv6-network", Kind: "the space's IPv6 network"}
	SigningPrivateKey   = Field{Name: "signing-private-key", Was: "signing-key", Prefix: "tpsignsk:", Kind: "a signing private key"}
	SigningPublicKey    = Field{Name: "signing-public-key", Was: "signing-key", Prefix: "tpsignpk:", Kind: "a signing public key"}
	RecoveryPrivateKey  = Field{Name: "recovery-private-key", Was: "recovery-key", Prefix: "tprecsk:", Kind: "a recovery private key"}
	RecoveryPublicKey   = Field{Name: "recovery-public-key", Was: "recovery-key", Prefix: "tprecpk:", Kind: "a recovery public key"}
)

// Fields are every field, for lookups by prefix and old name.
var Fields = []Field{
	NodeID, MapPrivateKey, MapPublicKey, WireGuardPrivateKey, WireGuardPublicKey,
	SpaceID, IPv6Network, SigningPrivateKey, SigningPublicKey, RecoveryPrivateKey, RecoveryPublicKey,
}

// Format is v (hex, or the network) as f's value.
func (f Field) Format(v string) string { return f.Prefix + v }

// Value is the hex (or the network) of f's value s. A value typed as
// another field's, or untyped, is refused. Errors never quote the value:
// it may be a private key.
func (f Field) Value(s string) (string, error) {
	if f.Prefix == "" {
		return s, nil
	}
	if v, ok := strings.CutPrefix(s, f.Prefix); ok {
		return v, nil
	}
	for _, o := range Fields {
		if o.Prefix != "" && strings.HasPrefix(s, o.Prefix) {
			return "", fmt.Errorf("holds %s (%s), not %s (%s)", o.Kind, o.Prefix, f.Kind, f.Prefix)
		}
	}
	return "", fmt.Errorf("must start with %s, naming its kind; a value without it is from an older key file: write it as %s<hex>, or make new keys with thinkpol dev keygen", f.Prefix, f.Prefix)
}

// Renamed is the message for name when it is the old name of one of
// want, or "" if it isn't. It says how to keep the keys: each field of
// want, with its typed value.
func Renamed(name string, want ...Field) string {
	for _, f := range want {
		if f.Was != "" && f.Was == name {
			lines := make([]string, len(want))
			for i, w := range want {
				v := "<hex>"
				if w.Prefix == "" {
					v = "<network>"
				}
				lines[i] = fmt.Sprintf("%s: %q", w.Name, w.Format(v))
			}
			return fmt.Sprintf("%s is the old name of %s: a key file from before typed values is not read; to keep its keys, write its lines as %s with the same values, or make new keys with thinkpol dev keygen",
				name, f.Name, strings.Join(lines, ", "))
		}
	}
	return ""
}
