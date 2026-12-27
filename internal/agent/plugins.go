package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/plugins"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// PluginDir, in the data directory, has the programs that `thinkpol plugin add` installed.
const PluginDir = "plugins"

func HostPlugins() (*usecases.PluginCommands, error) {
	if err := program.Supported(); err != nil {
		return nil, err
	}
	if !IsRoot() {
		return nil, &NeedsRootError{Why: "plugins are the machine's"}
	}
	return &usecases.PluginCommands{Programs: plugins.In(filepath.Join(DefaultDataDir, PluginDir)),
		Config: pluginConfig{DefaultConfigPath}, BuiltIn: transportNames()}, nil
}

// InstalledPlugins are the paths of the config's programs by their transports' names.
func InstalledPlugins() (map[string]string, error) {
	if err := program.Supported(); err != nil {
		return nil, err
	}
	return pluginConfig{DefaultConfigPath}.Programs()
}

// pluginConfig is ports.PluginConfig on the ConfigFile at path.
type pluginConfig struct{ path string }

func (p pluginConfig) Programs() (map[string]string, error) {
	data, ok, err := readConfigFile(p.path)
	if err != nil || !ok {
		return map[string]string{}, err
	}
	cfg, err := configOf(data)
	return cfg.Programs, err
}

func (pluginConfig) CheckOptions(options []byte) error {
	_, err := optionsObject(options)
	return err
}

func (p pluginConfig) Naming(name, path string, options []byte) (save func() error, err error) {
	return p.edited(func(all transportEntries) {
		if all[name] == nil {
			all[name] = map[string]json.RawMessage{}
		}
		all[name]["program"], _ = json.Marshal(path)
		if options != nil {
			all[name]["options"] = options
		}
	})
}

func (p pluginConfig) Without(name string) (save func() error, err error) {
	return p.edited(func(all transportEntries) { delete(all, name) })
}

func (p pluginConfig) edited(edit func(transportEntries)) (save func() error, err error) {
	config, ok, err := readConfigFile(p.path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &ConfigError{Err: noConfigError{p.path}}
	}
	if config, err = editTransports(config, edit); err != nil {
		return nil, err
	}
	return func() error {
		d, err := folder.OpenDir(filepath.Dir(p.path))
		if err != nil {
			return err
		}
		defer func() { _ = d.Close() }()
		return d.Write(filepath.Base(p.path), config)
	}, nil
}

type transportEntries map[string]map[string]json.RawMessage

// editTransports is config with its transports as edit leaves them and the rest as it
// was, laid out as `config init` does. One that a node would refuse is an error.
func editTransports(config []byte, edit func(transportEntries)) ([]byte, error) {
	if _, err := jsonObject(config); err != nil {
		return nil, &ConfigError{Err: err}
	}
	dec := json.NewDecoder(bytes.NewReader(config))
	_, _ = dec.Token()
	var key json.Token
	var value json.RawMessage
	for key != "transports" && dec.More() { // More moves the offset: not after the last one
		key, _ = dec.Token()
		_ = dec.Decode(&value)
	}
	entries := transportEntries{}
	if key != "transports" || json.Unmarshal(value, &entries) != nil || entries == nil {
		return nil, &ConfigError{Err: fmt.Errorf("key %q: want an object of objects", "transports")}
	}
	edit(entries)
	end := int(dec.InputOffset())
	var edited, out bytes.Buffer
	edited.Write(config[:end-len(value)])
	enc := json.NewEncoder(&edited)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entries); err != nil {
		return nil, err
	}
	edited.Write(config[end:])
	if err := json.Indent(&out, bytes.TrimSpace(edited.Bytes()), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	if out.Len() > configFileLimit {
		return nil, &ConfigError{Err: fmt.Errorf("%s would be larger than %d bytes", ConfigFile, configFileLimit)}
	}
	_, err := configOf(out.Bytes())
	return out.Bytes(), err
}
