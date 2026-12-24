package agent

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Key files are a few `field: "value"` lines under comments, as `thinkpol dev
// keygen` writes them.

// keyFields refuses an untyped value, or one typed as another field's, and returns
// the values without their type prefix.
func keyFields(path string, data []byte, layout keyfile.File) (map[string]string, error) {
	want := layout.Fields()
	fields := make(map[string]string, len(want))
	for i, text := range strings.Split(string(data), "\n") {
		text = strings.TrimSpace(text)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		at := fmt.Sprintf("%s:%d", path, i+1)
		name, value, ok := strings.Cut(text, ":")
		if !ok {
			return nil, fmt.Errorf("%s: not a `field: value` line", at)
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		w := slices.IndexFunc(want, func(f keyfile.Field) bool { return f.Name == name })
		if w < 0 {
			return nil, fmt.Errorf("%s: unknown field %q", at, name)
		}
		if _, seen := fields[name]; seen {
			return nil, fmt.Errorf("%s: %s given twice", at, name)
		}
		if value == "" {
			return nil, fmt.Errorf("%s: %s is empty", at, name)
		}
		v, err := want[w].Value(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", at, name, err)
		}
		fields[name] = v
	}
	for _, f := range want {
		if _, seen := fields[f.Name]; !seen {
			return nil, fmt.Errorf("%s: %s is missing", path, f.Name)
		}
	}
	return fields, nil
}

// NodeKeys never leave the node, except to its own sandboxed workers over their
// sockets.
type NodeKeys struct {
	ID        netmap.NodeID
	Map       netmap.NodePrivateKey
	WireGuard netmap.WireGuardPrivateKey
}

// String keeps the keys out of logs and error messages.
func (k NodeKeys) String() string   { return "NodeKeys(" + k.ID.String() + ", redacted)" }
func (k NodeKeys) GoString() string { return k.String() }

func nodeKeyText(k NodeKeys) []byte {
	return keyText("# This node's keys: private, they never leave it", keyfile.NodeKey(), map[keyfile.Field]string{
		keyfile.NodeID(): k.ID.String(), keyfile.MapPrivateKey(): hex.EncodeToString(k.Map[:]), keyfile.WireGuardPrivateKey(): hex.EncodeToString(k.WireGuard[:]),
	})
}

func trustText(t netmap.Trust) []byte {
	return keyText("# The space's public keys: every map is verified with them", keyfile.SpacePublic(), map[keyfile.Field]string{
		keyfile.SpaceID(): t.SpaceID.String(), keyfile.SigningPublicKey(): hex.EncodeToString(t.SigningKey), keyfile.RecoveryPublicKey(): hex.EncodeToString(t.RecoveryKey),
	})
}

func keyText(comment string, layout keyfile.File, values map[keyfile.Field]string) []byte {
	out := []byte(comment + "\n")
	for _, f := range layout.Fields() {
		out = fmt.Appendf(out, "%s: %q\n", f.Name, f.Format(values[f]))
	}
	return out
}

func parseNodeKeys(path string, data []byte) (NodeKeys, error) {
	f, err := keyFields(path, data, keyfile.NodeKey())
	if err != nil {
		return NodeKeys{}, err
	}
	var k NodeKeys
	if k.ID, err = netmap.ParseNodeID(f[keyfile.NodeID().Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: node-id: %w", path, err)
	}
	if k.ID.IsZero() {
		return NodeKeys{}, fmt.Errorf("%s: node-id is zero", path)
	}
	// Parse errors name the field, never the value.
	if k.Map, err = netmap.ParseNodePrivateKey(f[keyfile.MapPrivateKey().Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: %s: must be 32 hex bytes", path, keyfile.MapPrivateKey().Name)
	}
	if k.WireGuard, err = netmap.ParseWireGuardPrivateKey(f[keyfile.WireGuardPrivateKey().Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: %s: must be 32 hex bytes", path, keyfile.WireGuardPrivateKey().Name)
	}
	return k, nil
}

func parseTrust(path string, data []byte) (netmap.Trust, error) {
	f, err := keyFields(path, data, keyfile.SpacePublic())
	if err != nil {
		return netmap.Trust{}, err
	}
	var t netmap.Trust
	if t.SpaceID, err = netmap.ParseSpaceID(f[keyfile.SpaceID().Name]); err != nil {
		return netmap.Trust{}, fmt.Errorf("%s: space-id: %w", path, err)
	}
	if t.SpaceID.IsZero() {
		return netmap.Trust{}, fmt.Errorf("%s: space-id is zero", path)
	}
	for _, k := range []struct {
		field keyfile.Field
		to    *ed25519.PublicKey
	}{{keyfile.SigningPublicKey(), &t.SigningKey}, {keyfile.RecoveryPublicKey(), &t.RecoveryKey}} {
		b, err := hex.DecodeString(f[k.field.Name])
		if err != nil || len(b) != ed25519.PublicKeySize {
			return netmap.Trust{}, fmt.Errorf("%s: %s: must be %d hex bytes", path, k.field.Name, ed25519.PublicKeySize)
		}
		*k.to = b
	}
	return t, nil
}
