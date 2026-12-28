package folder

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// AwaitsMap: the machine has a node's keys and no map yet.
func (f Folder) AwaitsMap() bool {
	there := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	_, err := os.Lstat(f.Map)
	return errors.Is(err, fs.ErrNotExist) && there(filepath.Join(f.space(), NodeKeyFile)) && there(filepath.Join(f.space(), TrustFile))
}

// MakeKeys makes the machine a node of the space whose TrustFile trustFile is, but for a
// map, and returns its public file. Keys that are there stay; a node of another space is
// refused.
func (f Folder) MakeKeys(trustFile []byte) ([]byte, error) {
	trust, err := ParseTrustFile(trustFile)
	if err != nil {
		return nil, err
	}
	d, err := MakeDir(f.space())
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	path := func(name string) string { return filepath.Join(d.path, name) }

	theirs, _, err := d.Read(TrustFile, keyFileLimit)
	noTrust := errors.Is(err, fs.ErrNotExist)
	if err != nil && !noTrust {
		return nil, err
	}
	if !noTrust {
		if t, err := parseTrust(path(TrustFile), theirs); err != nil {
			return nil, err
		} else if !sameTrust(t, trust) {
			return nil, fmt.Errorf("this machine is a node of another space (%s)", path(TrustFile))
		}
	}
	keys := keyfile.NewNodeKeys()
	text, _, err := d.Read(NodeKeyFile, keyFileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		err = d.Create(NodeKeyFile, nodeKeyText(keys))
	} else if err == nil {
		keys, err = parseNodeKeys(path(NodeKeyFile), text)
	}
	if err == nil && noTrust {
		err = d.Create(TrustFile, trustText(trust))
	}
	if err != nil {
		return nil, err
	}
	return PublicFile(keys), nil
}

// PublicFile is what the admin's folder has of a node.
func PublicFile(keys keyfile.NodeKeys) []byte {
	return keyfile.NodePublic().Text("Id and public keys of a node, for the map builder", map[keyfile.Field]string{
		keyfile.NodeID(): keys.ID.String(), keyfile.MapPublicKey(): keys.Map.Public().String(), keyfile.WireGuardPublicKey(): keys.WireGuard.Public().String(),
	})
}

// ParseTrustFile takes the text of a space's TrustFile that somebody hands over.
func ParseTrustFile(text []byte) (netmap.Trust, error) {
	return parseTrust("the space's public file", text)
}

func sameTrust(a, b netmap.Trust) bool {
	return a.SpaceID == b.SpaceID && a.SigningKey.Equal(b.SigningKey) && a.RecoveryKey.Equal(b.RecoveryKey)
}
