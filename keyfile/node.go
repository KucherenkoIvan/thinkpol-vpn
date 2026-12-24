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

func NewNodeKeys() NodeKeys {
	k := NodeKeys{Map: netmap.GenerateNodeKey(), WireGuard: netmap.GenerateWireGuardKey()}
	for k.ID.IsZero() {
		_, _ = rand.Read(k.ID[:])
	}
	return k
}

// GenerateNodes makes each node's NodeKeyFile and NodePublicFile in dir, all or
// none of them, as Write does.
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

// Only the node gets its key file; the map builder reads the public one.
func NodeKeyFile(name string) string    { return name + ".key" }
func NodePublicFile(name string) string { return name + ".pub" }

// CheckName holds a node's name to overlay names' rules even when the space has
// no name; it names the node's key files too.
func CheckName(name string) error {
	if err := netmap.CheckLabel(name); err != nil {
		return fmt.Errorf("node %w", err)
	}
	if name == "space" || name == "recovery" {
		return fmt.Errorf("node name %q is reserved for the space's key files", name)
	}
	return nil
}
