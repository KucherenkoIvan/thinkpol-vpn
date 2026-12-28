package agent

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
)

// What the admin app has thinkpol do on a machine it sets up over SSH
// (docs/design/control-plane.md, "A machine set up over SSH").

// MakeNodeKeys is folder.Folder.MakeKeys for cfg's node.
func MakeNodeKeys(cfg Config, trustFile []byte) ([]byte, error) {
	return cfg.folder().MakeKeys(trustFile)
}

const allowNone = "none"

// AllowInConfig has the ConfigFile at path let the map turn on the switches listed and
// no others, or with a plus before the list these too, or with an empty list changes nothing. It returns those allowed then, or for an
// empty list the mode of a node that doesn't run closed off, which never has egress.
func AllowInConfig(path, list string) (string, error) {
	d, err := folder.OpenDir(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	data, _, err := d.Read(filepath.Base(path), configFileLimit)
	if err != nil {
		return "", err
	}
	r, err := resolveConfig(data, nil)
	if err != nil {
		return "", &ConfigError{Err: fmt.Errorf("%s: %w", path, err)}
	}
	c := r.FileConfig
	if list == "" && c.Isolation == "" {
		return c.Mode, nil
	}
	if list != "" {
		want := map[string]bool{}
		names, more := strings.CutPrefix(list, "+")
		for _, name := range strings.Split(names, ",") {
			if !slices.Contains([]string{"ingress", "relay", "egress", allowNone}, name) || more && name == allowNone {
				return "", fmt.Errorf("%q is none of ingress, relay, egress", name)
			}
			want[name] = true
		}
		if c.Isolation == "" && want["egress"] {
			return "", fmt.Errorf("%s: this node doesn't run closed off, so it can't have egress", path)
		}
		// The file's own keys stay as they are, and none is added.
		file, err := jsonObject(data)
		if err != nil {
			return "", err
		}
		for _, name := range []string{"ingress", "relay", "egress"} {
			switch {
			case !want[name] && !more:
				delete(file, name)
			case want[name] && file[name] == nil:
				file[name] = json.RawMessage("{}")
			}
		}
		if data, err = json.MarshalIndent(file, "", "  "); err != nil {
			return "", err
		}
		if r, err = resolveConfig(data, nil); err != nil {
			return "", err
		}
		if err := d.Write(filepath.Base(path), append(data, '\n')); err != nil {
			return "", err
		}
	}
	var allowed []string
	for name, on := range map[string]bool{"ingress": r.Ingress != nil, "relay": r.Relay != nil, "egress": r.Egress != nil} {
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
