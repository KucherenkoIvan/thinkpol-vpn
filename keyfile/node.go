package keyfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// NodeKeys are a node's id and private keys. They stay on the node.
type NodeKeys struct {
	ID        netmap.NodeID
	Map       netmap.NodePrivateKey
	WireGuard netmap.WireGuardPrivateKey
}

// String shows the id alone, so that the keys stay out of logs.
func (k NodeKeys) String() string { return "NodeKeys(" + k.ID.String() + ", redacted)" }

// GoString is String, for %#v.
func (k NodeKeys) GoString() string { return k.String() }

// NewNodeKeys makes a new node's id and keys and writes nothing.
func NewNodeKeys() NodeKeys {
	k := NodeKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	for k.ID.IsZero() {
		_, _ = rand.Read(k.ID[:])
	}
	return k
}

// GenerateNodes makes the keys of one new node per name and writes <name>.key and <name>.pub
// for each into dir, which it creates if there is none. It returns the keys in the order of
// names. It writes all the files or none, as [Write] does. No names, one named twice, or one
// that [CheckName] refuses are an error.
func GenerateNodes(dir string, names []string) ([]NodeKeys, error) {
	if len(names) == 0 {
		return nil, errors.New("no node names")
	}
	for i, name := range names {
		if err := CheckName(name); err != nil {
			return nil, err
		}
		if slices.Contains(names[:i], name) {
			return nil, fmt.Errorf("node %s is named twice", name)
		}
	}
	keys := make([]NodeKeys, len(names))
	var files []Contents
	for i, name := range names {
		k := NewNodeKeys()
		keys[i] = k
		id := k.ID.String()
		files = append(files,
			Contents{filepath.Join(dir, NodeKeyFile(name)), fmt.Sprintf("Keys of node %s: private, only %s gets this file", name, name), nodeKey,
				map[Field]string{nodeID: id, mapPrivateKey: hex.EncodeToString(k.Map[:]), wireGuardPrivateKey: hex.EncodeToString(k.WireGuard[:])}},
			Contents{filepath.Join(dir, NodePublicFile(name)), fmt.Sprintf("Id and public keys of node %s, for the map builder", name), nodePublic,
				map[Field]string{nodeID: id, mapPublicKey: k.Map.Public().String(), wireGuardPublicKey: k.WireGuard.Public().String()}})
	}
	return keys, Write(files...)
}

// NodeKeyFile is the name [GenerateNodes] gives a node's private file. On the node itself the
// file is called node.key.
func NodeKeyFile(name string) string { return name + ".key" }

// NodePublicFile is the name [GenerateNodes] gives a node's public file.
func NodePublicFile(name string) string { return name + ".pub" }

// CheckName says why name can't be a node's: it must be 1 to 63 lowercase letters, digits and
// dashes that begin and end with a letter or digit, and not "space" or "recovery", whose key
// files are the space's.
func CheckName(name string) error {
	if err := netmap.CheckLabel(name); err != nil {
		return fmt.Errorf("node %w", err)
	}
	if name == "space" || name == "recovery" {
		return fmt.Errorf("node name %q is reserved for the space's key files", name)
	}
	return nil
}
