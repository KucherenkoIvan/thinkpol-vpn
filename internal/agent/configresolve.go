package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// ApplySettings takes the node's settings into cfg: each is cf's flag if
// given, else the state directory's ConfigFile's, else the built-in
// default. With cfg.NoConfig builtinConfig is read in the file's place.
func ApplySettings(cfg *Config, cf *ConfigFlags) error {
	r, err := readSettings(cfg.StateDir, cfg.NoConfig, cf)
	if err != nil {
		return err
	}
	return r.applyTo(cfg)
}

// builtinConfig is the built-in defaults as a ConfigFile, what -no-config
// runs on and `config init` starts from: a tunnel device with every
// transport. A server (-mode server) still has to be given its transports
// and roles: a machine forwards nothing unless its operator said so.
func builtinConfig(cf *ConfigFlags) []byte {
	if cf != nil && cf.byName["mode"].text == string(ModeServer) {
		return []byte(`{"mode": "server"}`)
	}
	return []byte(`{"mode": "tunnel", "transports": {"reality": {}, "udp": {}}}`)
}

// resolvedConfig is a config.json resolved (resolveConfig).
type resolvedConfig struct {
	FileConfig
	// options are the listed transports' options objects, each checked by
	// its transport, and lossThreshold reality's (configureTransports).
	options       map[string]json.RawMessage
	lossThreshold float64
}

// noConfigError is a state directory (dir) without a ConfigFile.
type noConfigError struct{ dir string }

func (e noConfigError) Error() string {
	state := ""
	if e.dir != DefaultStateDir {
		state = " -state " + e.dir
	}
	return fmt.Sprintf("no %s: write one with `thinkpol config init%s -mode tunnel|network|server`, or run on the built-in defaults with `thinkpol up%s -no-config`",
		filepath.Join(e.dir, ConfigFile), state, state)
}

// readSettings resolves ConfigFile in the state directory dir, or with
// noConfig builtinConfig, under the flags given (cf; nil: none). No file
// (noConfigError) and one beside noConfig are each a *ConfigError.
func readSettings(dir string, noConfig bool, cf *ConfigFlags) (resolvedConfig, error) {
	data, ok, err := readConfigFile(dir)
	if err != nil {
		return resolvedConfig{}, err
	}
	from := filepath.Join(dir, ConfigFile)
	switch {
	case ok && noConfig:
		return resolvedConfig{}, &ConfigError{fmt.Errorf("%s exists, and -no-config would ignore it: leave the flag out, or remove the file", from)}
	case noConfig:
		data, from = builtinConfig(cf), "-no-config, the flags over the defaults"
	case !ok:
		return resolvedConfig{}, &ConfigError{noConfigError{dir}}
	}
	r, err := resolveConfig(data, cf)
	if err != nil {
		return r, &ConfigError{fmt.Errorf("%s: %w", from, err)}
	}
	return r, nil
}

// CheckIsolation refuses cfg where a server is to be isolated by its
// container and confined (supervisor.CheckConfined) says the process runs in
// none, as up's supervisor does: a *ConfigError (up itself exits 1 on it).
func CheckIsolation(cfg Config, confined func() error) error {
	if cfg.Mode != ModeServer || cfg.Isolation != supervisor.IsolationContainer {
		return nil
	}
	if err := confined(); err != nil {
		return &ConfigError{fmt.Errorf("key %q: %w", "server.isolation", err)}
	}
	return nil
}

// readOperatorSettings reads the settings of the node of state directory
// dir as `thinkpol up` would with no flag given (ApplySettings), as the
// service runs it. Its errors are up's.
func readOperatorSettings(dir string) (Config, error) {
	cfg := Config{StateDir: dir}
	err := ApplySettings(&cfg, nil)
	return cfg, err
}

// resolveConfig is config.json's data under the flags given (cf; nil:
// none) over the built-in defaults, each value checked, the transports'
// options by their transports, and what a node can't start with refused
// (FileConfig.check). Errors name the key path, or the flag.
func resolveConfig(data []byte, cf *ConfigFlags) (resolvedConfig, error) {
	r := resolvedConfig{FileConfig: defaultFileConfig()}
	inFile := map[string]bool{}
	if err := decodeConfigFile(data, &r.FileConfig, inFile); err != nil {
		return r, err
	}
	set := maps.Clone(inFile)
	if cf != nil {
		if err := cf.apply(&r.FileConfig, set); err != nil {
			return r, err
		}
	}
	if err := r.check(inFile, set); err != nil {
		return r, err
	}
	var err error
	r.options, r.lossThreshold, err = configureTransports(r.FileConfig)
	return r, err
}

// check refuses what config.json can't start with: no mode in the
// file, a section of the other mode, a device's DNS upstream on a
// server, no transport listed, a server with no role, and the kill switch
// in network mode. inFile are the keys the file holds, set those the file
// or a flag set.
func (c FileConfig) check(inFile, set map[string]bool) error {
	var errs []error
	if !inFile["mode"] {
		errs = append(errs, fmt.Errorf("key %q: required in %s", "mode", ConfigFile))
	}
	anySet := func(prefix string) bool {
		for k, ok := range set {
			if ok && (k == prefix || strings.HasPrefix(k, prefix+".")) {
				return true
			}
		}
		return false
	}
	server := c.Mode == string(ModeServer)
	switch {
	case server && anySet("device"):
		errs = append(errs, fmt.Errorf("key %q: a device's section, and the mode is %s", "device", c.Mode))
	case !server && c.Mode != "" && anySet("server"):
		errs = append(errs, fmt.Errorf("key %q: a server's section, and the mode is %s", "server", c.Mode))
	}
	if server && set["dns.upstream"] {
		errs = append(errs, fmt.Errorf("key %q: a device's; a server's resolvers are server.egress.dns_upstream", "dns.upstream"))
	}
	if len(c.Transports.listed()) == 0 {
		errs = append(errs, fmt.Errorf("key %q: no transport listed: list reality, udp or both (in the file or with -transports)", "transports"))
	}
	if server && c.Server.Ingress == nil && c.Server.Relay == nil && c.Server.Egress == nil {
		errs = append(errs, fmt.Errorf("key %q: a server with no role listed: list ingress, relay or egress (in the file or with -server.roles)", "server"))
	}
	if c.Mode == "network" && c.Device.Defaults.KillSwitch {
		errs = append(errs, fmt.Errorf("key %q: true in network mode, which has no kill switch: it would refuse everything outside the overlay", "device.defaults.kill_switch"))
	}
	return errors.Join(errs...)
}

// configureTransports passes each listed transport's options object,
// unread, to that transport's Configure, which refuses a bad key, and
// returns the objects by transport name, for the transports the node
// builds (TransportOptions.Options, WorkerConfig.TransportOptions). It
// also returns reality's loss threshold, a share, which reality hands
// back for the path layer's judge: an in-tree stopgap until link health's
// H3b removes the judge.
func configureTransports(c FileConfig) (map[string]json.RawMessage, float64, error) {
	listed := c.Transports.listed()
	reg, err := Transports(TransportOptions{Options: listed})
	if te := (*TransportConfigError)(nil); errors.As(err, &te) {
		key := "transports." + te.Name + ".options"
		if oe := (*transport.OptionError)(nil); errors.As(te.Err, &oe) {
			return nil, 0, fmt.Errorf("key %q: %w", key+"."+oe.Key, oe.Err)
		}
		return nil, 0, fmt.Errorf("key %q: %w", key, te.Err)
	}
	if err != nil {
		return nil, 0, err
	}
	t, _ := reg.Get(reality.Name)
	r, ok := t.(*reality.Transport)
	if !ok {
		panic(fmt.Sprintf("agent: transport %s is a %T: the loss threshold's stopgap reads *reality.Transport", reality.Name, t))
	}
	return listed, r.LossThreshold(), nil
}

// applyTo carries r into cfg, the settings the node runs with. links.*,
// skip_when_degraded, udp's redial and the device defaults but the kill
// switch's and LAN's have nowhere to go yet: checked, not acted on, until
// the tickets that use them.
func (r resolvedConfig) applyTo(cfg *Config) error {
	cfg.Mode, cfg.RouteScope = ModeDevice, routetable.RouteScopeAll
	upstreams, allowed := r.DNS.Upstream, []string(nil)
	switch r.Mode {
	case "network":
		cfg.RouteScope = routetable.RouteScopeOverlay
	case string(ModeServer):
		cfg.Mode, cfg.Isolation = ModeServer, supervisor.Isolation(r.Server.Isolation)
		upstreams = nil
		if e := r.Server.Egress; e != nil {
			upstreams, allowed = e.DNSUpstream, e.PrivatePrefixes
		}
	}
	var err error
	if cfg.DNSUpstreams, err = parseAll(upstreams, parseUpstream); err != nil {
		return err
	}
	if cfg.EgressAllowed, err = parseAll(allowed, parseEgressPrefix); err != nil {
		return err
	}
	cfg.Interface, cfg.LogLevel, cfg.DNS = r.InterfaceName, r.LogLevel, r.DNS.Enabled
	cfg.KillSwitch, cfg.AllowLAN = r.Device.Defaults.KillSwitch, r.Device.Defaults.AllowLAN
	cfg.FailClosedAfterCrash = r.Device.FailClosedAfterCrash
	redial := defaultRealityConfig().Redial
	if c := r.Transports.Reality; c != nil {
		redial = c.Redial
	}
	cfg.LossRedial = path.LossRedial{Off: redial.Off, Threshold: r.lossThreshold, MinWait: redial.MinWait, MaxPerHour: redial.MaxAttemptsH}
	cfg.TransportOptions = r.options
	return nil
}

// parseAll parses each of in, which its check tag accepted.
func parseAll[T any](in []string, parse func(string) (T, error)) ([]T, error) {
	var out []T
	for _, s := range in {
		v, err := parse(s)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func defaultRealityConfig() RealityConfig {
	return *newEntry(reflect.TypeFor[*RealityConfig]()).Interface().(*RealityConfig)
}
