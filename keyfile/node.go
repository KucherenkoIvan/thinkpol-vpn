package keyfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

type NodeKeys struct {
	ID        netmap.NodeID
	Map       netmap.NodePrivateKey
	WireGuard netmap.WireGuardPrivateKey
}

// NewNodeKeys reads crypto/rand when random is nil.
func NewNodeKeys(random io.Reader) (NodeKeys, error) {
	if random == nil {
		random = rand.Reader
	}
	var k NodeKeys
	for k.ID.IsZero() {
		if _, err := io.ReadFull(random, k.ID[:]); err != nil {
			return NodeKeys{}, err
		}
	}
	for _, b := range [][]byte{k.Map[:], k.WireGuard[:]} {
		if _, err := io.ReadFull(random, b); err != nil {
			return NodeKeys{}, err
		}
	}
	k.WireGuard[0] &= 248 // clamped, as `wg genkey` does
	k.WireGuard[31] = k.WireGuard[31]&127 | 64
	return k, nil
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
		k, err := NewNodeKeys(nil)
		if err != nil {
			return nil, err
		}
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
