package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

// ConfigInit holds init's flags: four of config.json's own, so init takes and
// refuses what up does.
type ConfigInit struct {
	flags *ConfigFlags
	// confined is supervisor.CheckConfined, or a test's fake.
	confined func() error
}

func BindInitFlags(fs *flag.FlagSet) *ConfigInit {
	ci := &ConfigInit{flags: BindConfigFlags(flag.NewFlagSet("", flag.ContinueOnError)), confined: supervisor.CheckConfined}
	for _, f := range [...]struct{ name, key, help string }{
		{"mode", "mode", "the new config.json's mode: tunnel or lan"},
		{"isolation", "isolation", "in place of -mode, for a node that runs closed off and only serves: container (refused outside a container) or supervisor"},
		{"allow", "allow", "what the new config.json lets the map turn on, comma-separated: ingress, relay, egress; left out: none"},
		{"transports", "transports", "the new config.json's transports, comma-separated: " + strings.Join(transportNames(), ", ") + "; left out: all, but with -isolation they must be given"},
	} {
		fs.Var(ci.flags.byName[f.key], f.name, f.help)
	}
	return ci
}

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
		return nil, Config{}, &ConfigError{Err: err}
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
		return cfg, &ConfigError{Err: err}
	}
	return cfg, nil
}

func (ci *ConfigInit) render() ([]byte, error) {
	byName := ci.flags.byName
	closedOff := ci.flags.closedOff()
	switch {
	case !byName["mode"].set && !closedOff:
		return nil, errors.New("-mode tunnel or lan is required, or -isolation for a node that runs closed off")
	case closedOff && !byName["transports"].set:
		return nil, errors.New("a node that runs closed off needs -transports (" + strings.Join(transportNames(), ", ") + "): it listens only by what its owner lists")
	}
	r, err := resolveConfig(builtinConfig(ci.flags), ci.flags)
	if err != nil {
		return nil, err
	}
	c := r.FileConfig
	if c.Isolation == string(supervisor.IsolationContainer) {
		if err := ci.confined(); err != nil {
			return nil, fmt.Errorf("a node that runs closed off on this host itself needs -isolation supervisor: %w", err)
		}
	}
	return encodeConfigFile(c)
}

// encodeConfigFile leaves out what the space may set for the node (docs/design/configuration.md
// "Defaults from the space"), which init has no flag for: written down, the built-in values
// would be the owner's word against the space's.
func encodeConfigFile(c FileConfig) ([]byte, error) {
	type entry struct {
		TransportConfig
		WakeupLimitSeconds *int       `json:"wakeup_limit_seconds,omitzero"`
		IdleCheck          *IdleCheck `json:"idle_check,omitzero"`
	}
	file := struct {
		FileConfig
		Defaults             *MemberDefaults  `json:"defaults,omitzero"`
		LinkRedialIntervalMS *int             `json:"link_redial_interval_ms,omitzero"`
		SuspendIdleLinks     *bool            `json:"suspend_idle_links,omitzero"`
		FailClosedAfterCrash *bool            `json:"fail_closed_after_crash,omitzero"`
		Transports           map[string]entry `json:"transports"`
	}{FileConfig: c, Transports: map[string]entry{}}
	if c.Isolation == "" { // up refuses a member's key beside isolation
		file.FailClosedAfterCrash = &c.FailClosedAfterCrash
	}
	for name, t := range c.Transports {
		file.Transports[name] = entry{TransportConfig: *t}
	}
	data, err := json.MarshalIndent(file, "", "  ")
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
	d, err := folder.MakeDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	err = d.Create(filepath.Base(path), data)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: it is never overwritten: edit it, or remove it first", err)
	}
	return err
}
