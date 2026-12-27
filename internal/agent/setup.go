package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/keyfile"
)

// What the admin app has thinkpol do on a machine it sets up over SSH
// (docs/design/control-plane.md, "A machine set up over SSH").

// MakeNodeKeys makes cfg's node one of the space whose TrustFile trustFile is, and
// returns its public file. Keys that are there stay; a machine that is a node of
// another space is refused.
func MakeNodeKeys(cfg Config, trustFile []byte) ([]byte, error) {
	trust, err := parseTrust("the space's public file", trustFile)
	if err != nil {
		return nil, err
	}
	data, err := makeTrustedDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	_ = data.Close()
	d, err := makeTrustedDir(cfg.spaceDir())
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	path := func(name string) string { return filepath.Join(d.path, name) }

	theirs, _, err := d.read(TrustFile, keyFileLimit)
	noTrust := errors.Is(err, fs.ErrNotExist)
	if err != nil && !noTrust {
		return nil, err
	}
	if !noTrust {
		if t, err := parseTrust(path(TrustFile), theirs); err != nil {
			return nil, err
		} else if t.SpaceID != trust.SpaceID || !t.SigningKey.Equal(trust.SigningKey) || !t.RecoveryKey.Equal(trust.RecoveryKey) {
			return nil, fmt.Errorf("this machine is a node of another space (%s)", path(TrustFile))
		}
	}
	keys := keyfile.NewNodeKeys()
	text, _, err := d.read(NodeKeyFile, keyFileLimit)
	if errors.Is(err, fs.ErrNotExist) {
		err = d.create(NodeKeyFile, nodeKeyText(keys))
	} else if err == nil {
		keys, err = parseNodeKeys(path(NodeKeyFile), text)
	}
	if err == nil && noTrust {
		err = d.create(TrustFile, trustText(trust))
	}
	if err != nil {
		return nil, err
	}
	return keyfile.NodePublic().Text("Id and public keys of a node, for the map builder", map[keyfile.Field]string{
		keyfile.NodeID(): keys.ID.String(), keyfile.MapPublicKey(): keys.Map.Public().String(), keyfile.WireGuardPublicKey(): keys.WireGuard.Public().String(),
	}), nil
}

const allowNone = "none"

// AllowInConfig has the ConfigFile at path let the map turn on the switches listed and
// no others, or with an empty list changes nothing. It returns those allowed then, or
// the mode of a node that doesn't run closed off: the map turns none of them on there.
func AllowInConfig(path, list string) (string, error) {
	d, err := openTrustedDir(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	data, _, err := d.read(filepath.Base(path), configFileLimit)
	if err != nil {
		return "", err
	}
	r, err := resolveConfig(data, nil)
	if err != nil {
		return "", &ConfigError{fmt.Errorf("%s: %w", path, err)}
	}
	c := r.FileConfig
	if list == "" && c.Isolation == "" {
		return c.Mode, nil
	}
	if list != "" {
		want := map[string]bool{}
		for _, name := range strings.Split(list, ",") {
			if !slices.Contains([]string{"ingress", "relay", "egress", allowNone}, name) {
				return "", fmt.Errorf("%q is none of ingress, relay, egress", name)
			}
			want[name] = true
		}
		if c.Isolation == "" {
			return "", fmt.Errorf("%s: this node doesn't run closed off, so the map turns none of them on", path)
		}
		c.Ingress, c.Relay = granted(c.Ingress, want["ingress"]), granted(c.Relay, want["relay"])
		c.Egress = granted(c.Egress, want["egress"])
		if data, err = encodeConfigFile(c); err == nil {
			_, err = configOf(data)
		}
		if err == nil {
			err = d.write(filepath.Base(path), data)
		}
		if err != nil {
			return "", err
		}
	}
	var allowed []string
	for name, on := range map[string]bool{"ingress": c.Ingress != nil, "relay": c.Relay != nil, "egress": c.Egress != nil} {
		if on {
			allowed = append(allowed, name)
		}
	}
	if len(allowed) == 0 {
		return allowNone, nil
	}
	slices.Sort(allowed)
	return strings.Join(allowed, ","), nil
}

// granted keeps the options of what was allowed already.
func granted[T any](was *T, on bool) *T {
	switch {
	case !on:
		return nil
	case was == nil:
		return new(T)
	}
	return was
}
