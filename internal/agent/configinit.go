package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

// ConfigInit holds init's flags: four of config.json's own under short names,
// so init takes and refuses what up does.
type ConfigInit struct {
	flags *ConfigFlags
	// confined is supervisor.CheckConfined, or a test's fake.
	confined func() error
}

func BindInitFlags(fs *flag.FlagSet) *ConfigInit {
	ci := &ConfigInit{flags: BindConfigFlags(flag.NewFlagSet("", flag.ContinueOnError)), confined: supervisor.CheckConfined}
	for _, f := range [...]struct{ name, key, help string }{
		{"mode", "mode", "the new config.json's mode: tunnel, network or server"},
		{"roles", "server.roles", "the new config.json's server roles, comma-separated: ingress, relay, egress; a server needs them given"},
		{"transports", "transports", "the new config.json's transports, comma-separated: " + strings.Join(transportNames(), ", ") + "; left out: all, but a server needs them given"},
		{"isolation", "server.isolation", "the new config.json's server isolation: container (the default, refused outside a container) or supervisor"},
	} {
		fs.Var(ci.flags.byName[f.key], f.name, f.help)
	}
	return ci
}

// initFlagNames turns up's flags in an error into init's.
var initFlagNames = strings.NewReplacer("-server.roles", "-roles", "-server.isolation", "-isolation")

func (ci *ConfigInit) given() bool {
	if ci == nil {
		return false
	}
	for _, f := range ci.flags.byName {
		if f.set {
			return true
		}
	}
	return false
}

func (ci *ConfigInit) file() ([]byte, Config, error) {
	data, err := ci.render()
	if err != nil {
		return nil, Config{}, &ConfigError{err}
	}
	cfg, err := configOf(data)
	return data, cfg, err
}

// configOf is what a ConfigFile of data makes of the built-in defaults.
func configOf(data []byte) (cfg Config, err error) {
	r, err := resolveConfig(data, nil)
	if err == nil {
		err = r.applyTo(&cfg)
	}
	if err != nil {
		return cfg, &ConfigError{err}
	}
	return cfg, nil
}

func (ci *ConfigInit) render() ([]byte, error) {
	byName := ci.flags.byName
	server := byName["mode"].text == string(ModeServer)
	switch {
	case !byName["mode"].set:
		return nil, errors.New("-mode is required: tunnel, network or server")
	case server && (!byName["server.roles"].set || !byName["transports"].set):
		return nil, errors.New("a server needs -roles (ingress, relay, egress) and -transports (" + strings.Join(transportNames(), ", ") + "): it does only what its operator lists")
	}
	r, err := resolveConfig(builtinConfig(ci.flags), ci.flags)
	if err != nil {
		return nil, errors.New(initFlagNames.Replace(err.Error()))
	}
	c := r.FileConfig
	if !server {
		c.Server = ServerConfig{}
		return encodeConfigFile(c)
	}
	if c.Server.Isolation == string(supervisor.IsolationContainer) {
		if err := ci.confined(); err != nil {
			return nil, fmt.Errorf("a server on this host itself needs -isolation supervisor: %w", err)
		}
	}
	c.Device = DeviceConfig{}
	return encodeConfigFile(c)
}

func encodeConfigFile(c FileConfig) ([]byte, error) {
	data, err := json.MarshalIndent(c, "", "  ")
	return append(data, '\n'), err
}

// InitConfig never replaces an existing ConfigFile.
func InitConfig(path string, ci *ConfigInit) error {
	data, _, err := ci.file()
	if err != nil {
		return err
	}
	return createConfigFile(path, data)
}

func createConfigFile(path string, data []byte) error {
	d, err := makeTrustedDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	err = d.create(filepath.Base(path), data)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: it is never overwritten: edit it, or remove it first", err)
	}
	return err
}
