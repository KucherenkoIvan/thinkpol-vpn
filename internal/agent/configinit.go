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

// ConfigInit is the ConfigFile `thinkpol config init` writes, as its flags
// (BindInitFlags) say: config.json's own flags, four of them, under short
// names, so init takes and refuses what up does.
type ConfigInit struct {
	flags *ConfigFlags
	// confined is supervisor.CheckConfined (a test's: a fake).
	confined func() error
}

// BindInitFlags adds init's flags to fs.
func BindInitFlags(fs *flag.FlagSet) *ConfigInit {
	ci := &ConfigInit{flags: BindConfigFlags(flag.NewFlagSet("", flag.ContinueOnError)), confined: supervisor.CheckConfined}
	for _, f := range [...]struct{ name, key, help string }{
		{"mode", "mode", "the new config.json's mode: tunnel, network or server"},
		{"roles", "server.roles", "the new config.json's server roles, comma-separated: ingress, relay, egress; a server needs them given"},
		{"transports", "transports", "the new config.json's transports, comma-separated: reality, udp; left out: both, but a server needs them given"},
		{"isolation", "server.isolation", "the new config.json's server isolation: container (the default, refused outside a container) or supervisor"},
	} {
		fs.Var(ci.flags.byName[f.key], f.name, f.help)
	}
	return ci
}

// initFlagNames turns up's flags in an error into init's.
var initFlagNames = strings.NewReplacer("-server.roles", "-roles", "-server.isolation", "-isolation")

// given is whether any of init's flags was.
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

// file is the ConfigFile to write and the settings up reads from it.
func (ci *ConfigInit) file() ([]byte, Config, error) {
	var cfg Config
	data, err := ci.render()
	if err == nil {
		var r resolvedConfig
		if r, err = resolveConfig(data, nil); err == nil {
			err = r.applyTo(&cfg)
		}
	}
	if err != nil {
		return nil, cfg, &ConfigError{err}
	}
	return data, cfg, nil
}

func (ci *ConfigInit) render() ([]byte, error) {
	byName := ci.flags.byName
	server := byName["mode"].text == string(ModeServer)
	switch {
	case !byName["mode"].set:
		return nil, errors.New("-mode is required: tunnel, network or server")
	case server && (!byName["server.roles"].set || !byName["transports"].set):
		return nil, errors.New("a server needs -roles (ingress, relay, egress) and -transports (reality, udp): it does only what its operator lists")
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

// encodeConfigFile writes c as a ConfigFile, keys in FileConfig's order.
func encodeConfigFile(c FileConfig) ([]byte, error) {
	data, err := json.MarshalIndent(c, "", "  ")
	return append(data, '\n'), err
}

// InitConfig writes the ConfigFile ci describes into the state directory
// dir, 0600, and returns its path. It never replaces one.
func InitConfig(dir string, ci *ConfigInit) (string, error) {
	path := filepath.Join(dir, ConfigFile)
	data, _, err := ci.file()
	if err != nil {
		return path, err
	}
	return path, createConfigFile(dir, data)
}

func createConfigFile(dir string, data []byte) error {
	d, err := openTrustedDir(dir)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	err = d.create(ConfigFile, data, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: it is never overwritten: edit it, or remove it first", err)
	}
	return err
}
