package keyfile

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Key files are a few `field: "value"` lines under comments, as
// Write lays them out.

// keyFields refuses an untyped value, or one typed as another field's, and returns
// the values without their type prefix.
func keyFields(path string, data []byte, layout File) (map[string]string, error) {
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
		w := slices.IndexFunc(want, func(f Field) bool { return f.Name == name })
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

// Text returns the text of the node's private file, node.key.
func (k NodeKeys) Text() []byte {
	return NodeKey().Text("This node's own: private, they never leave it", map[Field]string{
		NodeID(): k.ID.String(), MapPrivateKey(): hex.EncodeToString(k.Map[:]), WireGuardPrivateKey(): hex.EncodeToString(k.WireGuard[:]),
	})
}

// TrustText returns the text of space.pub.
func TrustText(t netmap.Trust) []byte {
	return SpacePublic().Text("The space's public ones: every map is verified with them", map[Field]string{
		SpaceID(): t.SpaceID.String(), SigningPublicKey(): hex.EncodeToString(t.SigningKey), RecoveryPublicKey(): hex.EncodeToString(t.RecoveryKey),
	})
}

// PublicText returns the text of the node's public file.
func (k NodeKeys) PublicText() []byte {
	return NodePublic().Text("Id and public keys of a node, for the map builder", map[Field]string{
		NodeID(): k.ID.String(), MapPublicKey(): k.Map.Public().String(), WireGuardPublicKey(): k.WireGuard.Public().String(),
	})
}

// ParseNodeKeys reads the text of a node.key. path is for its errors alone. It refuses an
// unknown field, a missing, repeated or empty one, a value of another kind or length, and an
// id of zeros.
func ParseNodeKeys(path string, data []byte) (NodeKeys, error) {
	f, err := keyFields(path, data, NodeKey())
	if err != nil {
		return NodeKeys{}, err
	}
	var k NodeKeys
	if k.ID, err = netmap.ParseNodeID(f[NodeID().Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: node-id: %w", path, err)
	}
	if k.ID.IsZero() {
		return NodeKeys{}, fmt.Errorf("%s: node-id is zero", path)
	}
	// Parse errors name the field, never the value.
	if k.Map, err = netmap.ParseNodePrivateKey(f[MapPrivateKey().Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: %s: must be 32 hex bytes", path, MapPrivateKey().Name)
	}
	if k.WireGuard, err = netmap.ParseWireGuardPrivateKey(f[WireGuardPrivateKey().Name]); err != nil {
		return NodeKeys{}, fmt.Errorf("%s: %s: must be 32 hex bytes", path, WireGuardPrivateKey().Name)
	}
	return k, nil
}

// ParseTrust reads the text of a space.pub as [ParseNodeKeys] does a node.key.
func ParseTrust(path string, data []byte) (netmap.Trust, error) {
	f, err := keyFields(path, data, SpacePublic())
	if err != nil {
		return netmap.Trust{}, err
	}
	var t netmap.Trust
	if t.SpaceID, err = netmap.ParseSpaceID(f[SpaceID().Name]); err != nil {
		return netmap.Trust{}, fmt.Errorf("%s: space-id: %w", path, err)
	}
	if t.SpaceID.IsZero() {
		return netmap.Trust{}, fmt.Errorf("%s: space-id is zero", path)
	}
	for _, k := range []struct {
		field Field
		to    *ed25519.PublicKey
	}{{SigningPublicKey(), &t.SigningKey}, {RecoveryPublicKey(), &t.RecoveryKey}} {
		b, err := hex.DecodeString(f[k.field.Name])
		if err != nil || len(b) != ed25519.PublicKeySize {
			return netmap.Trust{}, fmt.Errorf("%s: %s: must be %d hex bytes", path, k.field.Name, ed25519.PublicKeySize)
		}
		*k.to = b
	}
	return t, nil
}
