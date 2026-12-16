package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"time"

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
		return nil, err
	}
	c := r.FileConfig
	if !server {
		c.Server = ServerConfig{}
		return encodeConfigFile(c), nil
	}
	if c.Server.Isolation == string(supervisor.IsolationContainer) {
		if err := ci.confined(); err != nil {
			return nil, fmt.Errorf("a server on this host itself needs -isolation supervisor: %w", err)
		}
	}
	c.Device = DeviceConfig{}
	return encodeConfigFile(c), nil
}

// encodeConfigFile writes c as a ConfigFile, keys in FileConfig's order. A
// key left at no value (the platform's, none, an entry not listed, the
// other mode's section) is left out: up refuses it written empty.
func encodeConfigFile(c FileConfig) []byte {
	var out bytes.Buffer
	if err := json.Indent(&out, encodeSection(reflect.ValueOf(c)), "", "  "); err != nil {
		panic("agent: encoding config.json: " + err.Error())
	}
	out.WriteByte('\n')
	return out.Bytes()
}

func encodeSection(v reflect.Value) []byte {
	b := []byte{'{'}
	for i := range v.NumField() {
		f, fv := v.Type().Field(i), v.Field(i)
		name := jsonName(f)
		if name == "-" || fv.IsZero() && fv.Kind() != reflect.Bool {
			continue
		}
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(b, `"`+name+`":`...)
		b = append(b, encodeValue(f, reflect.Indirect(fv))...)
	}
	return append(b, '}')
}

func encodeValue(f reflect.StructField, v reflect.Value) []byte {
	value := v.Interface()
	switch t := value.(type) {
	case Redial:
		if t.Off {
			value = "off"
		}
	case time.Duration, OffDuration:
		// Init sets none, so it is the default: as its tag says it (2m,
		// not 2m0s).
		value = f.Tag.Get("default")
	}
	if v = reflect.ValueOf(value); isSection(v.Type()) {
		return encodeSection(v)
	}
	b, err := json.Marshal(value)
	if err != nil {
		panic("agent: encoding config.json's " + f.Name + ": " + err.Error())
	}
	return b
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
