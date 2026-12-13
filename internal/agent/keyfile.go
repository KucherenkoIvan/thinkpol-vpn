package agent

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// Key files are a few `field: "value"` lines under comments, the layout
// `thinkpol dev keygen` writes: node.key holds node-id,
// map-private-key and wireguard-private-key, space.pub holds space-id,
// signing-public-key and recovery-public-key, each value typed
// (internal/keyfile). This reader takes exactly that and nothing else.

// keyFields reads a key file's fields; every field in want must be there,
// once, and nothing else may be. Names are checked before values, so an
// old key file is reported by its renamed fields. The values come back
// untyped: a value typed as another field's is refused.
func keyFields(path string, data []byte, want ...keyfile.Field) (map[string]string, error) {
	type line struct {
		at    string
		field keyfile.Field
		value string
	}
	var lines []line
	seen := map[string]bool{}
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
		switch {
		case w < 0 && keyfile.Renamed(name, want...) != "":
			return nil, fmt.Errorf("%s: %s", at, keyfile.Renamed(name, want...))
		case w < 0:
			return nil, fmt.Errorf("%s: unknown field %q", at, name)
		case seen[name]:
			return nil, fmt.Errorf("%s: %s given twice", at, name)
		case value == "":
			return nil, fmt.Errorf("%s: %s is empty", at, name)
		}
		seen[name] = true
		lines = append(lines, line{at, want[w], value})
	}
	for _, f := range want {
		if !seen[f.Name] {
			return nil, fmt.Errorf("%s: %s is missing", path, f.Name)
		}
	}
	fields := make(map[string]string, len(want))
	for _, l := range lines {
		v, err := l.field.Value(l.value)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", l.at, l.field.Name, err)
		}
		fields[l.field.Name] = v
	}
	return fields, nil
}

// NodeKeys are a node's id and private keys in its space. They never leave
// the node, except to its own sandboxed workers over their sockets.
type NodeKeys struct {
	ID        netmap.NodeID
	Map       netmap.NodePrivateKey
	WireGuard netmap.WireGuardPrivateKey
}

// String keeps the keys out of logs and error messages.
func (k NodeKeys) String() string   { return "NodeKeys(" + k.ID.String() + ", redacted)" }
func (k NodeKeys) GoString() string { return k.String() }

func parseNodeKeys(path string, data []byte) (NodeKeys, error) {
	f, err := keyFields(path, data, keyfile.NodeID, keyfile.MapPrivateKey, keyfile.WireGuardPrivateKey)
	if err != nil {
		return NodeKeys{}, err
	}
	var k NodeKeys
	if k.ID, err = netmap.ParseNodeID(f[keyfile.NodeID.Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: node-id: %w", path, err)
	}
	if k.ID.IsZero() {
		return NodeKeys{}, fmt.Errorf("%s: node-id is zero", path)
	}
	// Parse errors name the field, never the value.
	if k.Map, err = netmap.ParseNodePrivateKey(f[keyfile.MapPrivateKey.Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: %s: must be 32 hex bytes", path, keyfile.MapPrivateKey.Name)
	}
	if k.WireGuard, err = netmap.ParseWireGuardPrivateKey(f[keyfile.WireGuardPrivateKey.Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: %s: must be 32 hex bytes", path, keyfile.WireGuardPrivateKey.Name)
	}
	return k, nil
}

func parseTrust(path string, data []byte) (netmap.Trust, error) {
	f, err := keyFields(path, data, keyfile.SpaceID, keyfile.SigningPublicKey, keyfile.RecoveryPublicKey)
	if err != nil {
		return netmap.Trust{}, err
	}
	var t netmap.Trust
	if t.SpaceID, err = netmap.ParseSpaceID(f[keyfile.SpaceID.Name]); err != nil {
		return netmap.Trust{}, fmt.Errorf("%s: space-id: %w", path, err)
	}
	if t.SpaceID.IsZero() {
		return netmap.Trust{}, fmt.Errorf("%s: space-id is zero", path)
	}
	for _, k := range []struct {
		field keyfile.Field
		to    *ed25519.PublicKey
	}{{keyfile.SigningPublicKey, &t.SigningKey}, {keyfile.RecoveryPublicKey, &t.RecoveryKey}} {
		b, err := hex.DecodeString(f[k.field.Name])
		if err != nil || len(b) != ed25519.PublicKeySize {
			return netmap.Trust{}, fmt.Errorf("%s: %s: must be %d hex bytes", path, k.field.Name, ed25519.PublicKeySize)
		}
		*k.to = b
	}
	return t, nil
}
