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
	trust, err := keyfile.ParseTrust("the space's public file", trustFile)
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
		if t, err := keyfile.ParseTrust(path(TrustFile), theirs); err != nil {
			return nil, err
		} else if !sameTrust(t, trust) {
			return nil, fmt.Errorf("this machine is a node of another space (%s)", path(TrustFile))
		}
	}
	keys := keyfile.NewNodeKeys()
	text, _, err := d.Read(NodeKeyFile, keyFileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		err = d.Create(NodeKeyFile, keys.Text())
	} else if err == nil {
		keys, err = keyfile.ParseNodeKeys(path(NodeKeyFile), text)
	}
	if err == nil && noTrust {
		err = d.Create(TrustFile, keyfile.TrustText(trust))
	}
	if err != nil {
		return nil, err
	}
	return keys.PublicText(), nil
}

// sameTrust: the signing key is another one after a recovery.
func sameTrust(a, b netmap.Trust) bool {
	return a.SpaceID == b.SpaceID && a.RecoveryKey.Equal(b.RecoveryKey)
}
