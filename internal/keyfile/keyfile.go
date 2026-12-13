package keyfile

import (
	"errors"
	"fmt"
	"slices"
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

// The fields of the key files; Files lays them out. The table is
// unexported so no package can change it; the functions below return
// copies.
var (
	nodeID              = Field{Name: "node-id", Prefix: "tpnid:", Kind: "a node id"}
	mapPrivateKey       = Field{Name: "map-private-key", Was: "map-key", Prefix: "tpmapsk:", Kind: "a map private key"}
	mapPublicKey        = Field{Name: "map-public-key", Was: "map-key", Prefix: "tpmappk:", Kind: "a map public key"}
	wireGuardPrivateKey = Field{Name: "wireguard-private-key", Was: "wireguard-key", Prefix: "tpwgsk:", Kind: "a WireGuard private key"}
	wireGuardPublicKey  = Field{Name: "wireguard-public-key", Was: "wireguard-key", Prefix: "tpwgpk:", Kind: "a WireGuard public key"}
	spaceID             = Field{Name: "space-id", Prefix: "tpsid:", Kind: "a space id"}
	ipv6Network         = Field{Name: "ipv6-network", Kind: "the space's IPv6 network"}
	signingPrivateKey   = Field{Name: "signing-private-key", Was: "signing-key", Prefix: "tpsignsk:", Kind: "a signing private key"}
	signingPublicKey    = Field{Name: "signing-public-key", Was: "signing-key", Prefix: "tpsignpk:", Kind: "a signing public key"}
	recoveryPrivateKey  = Field{Name: "recovery-private-key", Was: "recovery-key", Prefix: "tprecsk:", Kind: "a recovery private key"}
	recoveryPublicKey   = Field{Name: "recovery-public-key", Was: "recovery-key", Prefix: "tprecpk:", Kind: "a recovery public key"}
)

// The fields, each a copy of the table's.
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

// Fields returns every field of every key file.
func Fields() []Field { return slices.Clone(fields) }

// A File is one key file's layout: its fields, in the order keygen writes
// them. A reader takes each of them once and nothing else.
type File struct {
	// Name is the file's name, as messages and docs give it.
	Name   string
	fields []Field
}

// Fields returns f's fields, in order.
func (f File) Fields() []Field { return slices.Clone(f.fields) }

// The key files keygen writes. A node's NodeKey is <name>.key on the
// machine that makes keys and node.key in the node's state directory.
var (
	nodeKey     = File{"node.key", []Field{nodeID, mapPrivateKey, wireGuardPrivateKey}}
	nodePublic  = File{"<name>.pub", []Field{nodeID, mapPublicKey, wireGuardPublicKey}}
	spacePublic = File{"space.pub", []Field{spaceID, signingPublicKey, recoveryPublicKey}}
	spaceKey    = File{"space.key", []Field{spaceID, ipv6Network, signingPrivateKey}}
	recoveryKey = File{"recovery.key", []Field{spaceID, recoveryPrivateKey}}
)

// The files, each a copy of the table's (File.Fields copies its fields).
func NodeKey() File     { return nodeKey }
func NodePublic() File  { return nodePublic }
func SpacePublic() File { return spacePublic }
func SpaceKey() File    { return spaceKey }
func RecoveryKey() File { return recoveryKey }

var files = []File{nodeKey, nodePublic, spacePublic, spaceKey, recoveryKey}

// Files returns every key file's layout.
func Files() []File { return slices.Clone(files) }

// Format is v (hex, or the network) as f's value.
func (f Field) Format(v string) string { return f.Prefix + v }

// runbook is where an operator finds how to rewrite a key file from
// before typed values, keeping its keys.
const runbook = `docs/runbook-pre-controller.md, "Key files from before typed values"`

// Value is the hex (or the network) of f's value s. A value typed as
// another field's is refused, in a field without a prefix too, and so is
// an untyped value in a field with one. Errors are fragments, for the
// caller to put after the file, line and field, and never quote the
// value: it may be a private key.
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
	return "", fmt.Errorf("must start with %s, naming its kind (a key file from before typed values is rewritten as %s says)", f.Prefix, runbook)
}

// ErrOldName is what OldName's errors match (errors.Is).
var ErrOldName = errors.New("a field's name from before typed values")

type oldNameError string

func (e oldNameError) Error() string        { return string(e) }
func (e oldNameError) Is(target error) bool { return target == ErrOldName }

// OldName refuses name when it is the old name of one of f's fields, and
// is nil otherwise. The error says how to keep the keys: each of f's
// lines, with its typed value.
func (f File) OldName(name string) error {
	for _, w := range f.fields {
		if w.Was == "" || w.Was != name {
			continue
		}
		lines := make([]string, len(f.fields))
		for i, l := range f.fields {
			v := "<hex>"
			if l.Prefix == "" {
				v = "<network>"
			}
			lines[i] = fmt.Sprintf("%s: %q", l.Name, l.Format(v))
		}
		return oldNameError(fmt.Sprintf("%s is the old name of %s: a key file from before typed values is not read; to keep its keys, write its lines as %s with the same values (%s has the commands), or make new keys with thinkpol dev keygen",
			name, w.Name, strings.Join(lines, ", "), runbook))
	}
	return nil
}
