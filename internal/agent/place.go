package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// PlaceSpace copies a node's key, trust file and map from a folder someone
// handed over to cfg's space directory, made as a node takes it. It checks that
// they belong together first, so a wrong file replaces no good one.
func PlaceSpace(cfg Config, from string) error {
	files := map[string][]byte{}
	for _, name := range []string{NodeKeyFile, TrustFile, MapFileName} {
		data, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			return err
		}
		files[name] = data
	}
	keys, err := parseNodeKeys(filepath.Join(from, NodeKeyFile), files[NodeKeyFile])
	if err != nil {
		return err
	}
	trust, err := parseTrust(filepath.Join(from, TrustFile), files[TrustFile])
	if err != nil {
		return err
	}
	m, err := netmap.Verify(files[MapFileName], trust)
	if err == nil {
		_, err = openSection(m, keys)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(from, MapFileName), err)
	}
	d, err := makeTrustedDir(cfg.spaceDir())
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	var errs []error
	for name, data := range files {
		errs = append(errs, d.write(name, data))
	}
	return errors.Join(errs...)
}
