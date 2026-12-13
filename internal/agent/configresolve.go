package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
)

// legacyConfigFlags are the config.json flags a node without a config.json
// still reads, under the same names as before: -mode (device or server)
// and -log-level.
var legacyConfigFlags = []string{"mode", "log-level"}

// ApplySettings takes the node's settings files into cfg, which holds the
// environment's and the defaults (LoadConfig, ApplyOSDefaults) and the
// flags of `up`, parsed: fs holds Config's own (config.BindFlags), cf
// config.json's (BindConfigFlags).
//
// With ConfigFile in the state directory, the settings are config.json's
// alone: a flag, then the file, then the built-in default (ResolveFileConfig),
// carried into cfg. A setting variable (THINKPOL_MODE and the others
// Config tags with key:) or a flag of Config's own setting, either of which
// would sit beside the file with no place in that order, is refused
// naming the key to use, and so is a NodeFile beside it. Without
// ConfigFile, NodeFile and the variables apply as before (ApplyNodeFile);
// of config.json's flags only -mode and -log-level are read, over them,
// and the rest are refused.
func ApplySettings(cfg *Config, fs *flag.FlagSet, cf *ConfigFlags) error {
	data, ok, err := readOperatorFile(cfg.StateDir, ConfigFile, configFileLimit)
	if err != nil {
		return err
	}
	if !ok {
		return applyLegacySettings(cfg, fs, cf)
	}
	path := filepath.Join(cfg.StateDir, ConfigFile)
	if err := refuseLegacySources(cfg.StateDir, fs); err != nil {
		return &ConfigError{fmt.Errorf("%s: %w", path, err)}
	}
	fc, err := ResolveFileConfig(data, cf)
	if err != nil {
		return &ConfigError{fmt.Errorf("%s: %w", path, err)}
	}
	options, lossPercent, err := configureTransports(fc)
	if err != nil {
		return &ConfigError{fmt.Errorf("%s: %w", path, err)}
	}
	fc.applyTo(cfg, options, lossPercent)
	return nil
}

func applyLegacySettings(cfg *Config, fs *flag.FlagSet, cf *ConfigFlags) error {
	var refused []error
	for _, name := range cf.Given() {
		if !slices.Contains(legacyConfigFlags, name) {
			refused = append(refused, fmt.Errorf("flag -%s: a config.json key's flag, and the state directory has no %s", name, ConfigFile))
		}
	}
	if err := errors.Join(refused...); err != nil {
		return &ConfigError{err}
	}
	if err := ApplyNodeFile(cfg, fs); err != nil {
		return err
	}
	if cf.Set("mode") {
		cfg.Mode = Mode(cf.byName["mode"].text)
	}
	if cf.Set("log-level") {
		cfg.LogLevel = cf.byName["log-level"].text
	}
	return nil
}

// refuseLegacySources refuses what a node with a config.json can't read
// beside it: NodeFile, a setting variable, a flag of Config's own setting.
func refuseLegacySources(dir string, fs *flag.FlagSet) error {
	var errs []error
	if _, ok, err := readOperatorFile(dir, NodeFile, nodeFileLimit); err != nil || ok {
		errs = append(errs, fmt.Errorf("%s is there too: move its settings into %s and remove it", NodeFile, ConfigFile))
	}
	set := map[string]bool{}
	if fs != nil {
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	}
	t := reflect.TypeFor[Config]()
	for i := range t.NumField() {
		f := t.Field(i)
		key, ok := f.Tag.Lookup("key")
		if !ok {
			continue
		}
		use := fmt.Sprintf("its key %q, or the flag -%s", key, keyFlag(key))
		if env := f.Tag.Get("env"); env != "" {
			if _, ok := os.LookupEnv(env); ok {
				errs = append(errs, fmt.Errorf("%s is set: with a config.json, use %s", env, use))
			}
		}
		if name := f.Tag.Get("flag"); name != "" && set[name] {
			errs = append(errs, fmt.Errorf("flag -%s: with a config.json, use %s", name, use))
		}
	}
	return errors.Join(errs...)
}

// keyFlag is the flag that sets key: a transport option's is its
// options flag.
func keyFlag(key string) string {
	if before, _, ok := strings.Cut(key, ".options."); ok {
		return flagName(before + ".options")
	}
	return flagName(key)
}

// ResolveFileConfig is config.json's data under the flags given (cf; nil:
// none) over the built-in defaults, each value checked, and the file's
// start refusals (FileConfig.check). Errors name the key path, or the
// flag. A transport's options are checked by the transport
// (configureTransports), not here.
func ResolveFileConfig(data []byte, cf *ConfigFlags) (FileConfig, error) {
	fc := defaultFileConfig()
	inFile := map[string]bool{}
	if err := decodeConfigFile(data, &fc, inFile); err != nil {
		return fc, err
	}
	set := maps.Clone(inFile)
	if cf != nil {
		if err := cf.apply(&fc, set); err != nil {
			return fc, err
		}
	}
	return fc, fc.check(inFile, set)
}

// check refuses what config.json can't start with: a required key the
// file lacks, a section of the other mode, a device's DNS upstream on a
// server, no transport listed, a server with no role, and the kill switch
// in network mode. inFile are the keys the file holds, set those the file
// or a flag set.
func (c FileConfig) check(inFile, set map[string]bool) error {
	var errs []error
	for _, k := range configKeys() {
		if k.field.Tag.Get("required") == "true" && !inFile[k.path] {
			errs = append(errs, fmt.Errorf("key %q: required in %s", k.path, ConfigFile))
		}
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
	if c.Transports.Reality == nil && c.Transports.UDP == nil {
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
// also returns reality's loss threshold in percent, which reality hands
// back for the path layer's judge: an in-tree stopgap until link health's
// H3b removes the judge.
func configureTransports(c FileConfig) (map[string]json.RawMessage, float64, error) {
	listed := map[string]json.RawMessage{}
	if c.Transports.Reality != nil {
		listed[reality.Name] = c.Transports.Reality.Options
	}
	if c.Transports.UDP != nil {
		listed["udp"] = c.Transports.UDP.Options
	}
	reg, err := Transports(TransportOptions{})
	if err != nil {
		return nil, 0, err
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		t, ok := reg.Get(name)
		if !ok {
			return nil, 0, fmt.Errorf("key %q: no such transport in this build", "transports."+name)
		}
		if err := t.Configure(listed[name]); err != nil {
			var oe *transport.OptionError
			if errors.As(err, &oe) {
				return nil, 0, fmt.Errorf("key %q: %w", "transports."+name+".options."+oe.Key, oe.Err)
			}
			return nil, 0, fmt.Errorf("key %q: %w", "transports."+name+".options", err)
		}
	}
	loss := float64(reality.DefaultLossThresholdPercent)
	if t, ok := reg.Get(reality.Name); ok {
		if lt, ok := t.(interface{ LossThreshold() float64 }); ok {
			loss = lt.LossThreshold() * 100
		}
	}
	return listed, loss, nil
}

// applyTo carries the resolved config.json into cfg, the settings the
// node runs with; options and lossPercent are configureTransports'.
// links.*, skip_when_degraded, udp's redial and the device defaults but
// the kill switch's and LAN's have nowhere to go yet: checked, not acted
// on, until the tickets that use them.
func (c FileConfig) applyTo(cfg *Config, options map[string]json.RawMessage, lossPercent float64) {
	cfg.Mode, cfg.RouteScope, cfg.Isolation = ModeDevice, routetable.RouteScopeAll, supervisor.IsolationNamespaces
	switch c.Mode {
	case "network":
		cfg.RouteScope = routetable.RouteScopeOverlay
	case string(ModeServer):
		cfg.Mode = ModeServer
		if c.Server.Isolation == "container" {
			cfg.Isolation = supervisor.IsolationContainer
		}
	}
	cfg.Interface, cfg.LogLevel, cfg.DNS = c.InterfaceName, c.LogLevel, c.DNS.Enabled
	cfg.DNSUpstream, cfg.EgressAllowed = strings.Join(c.DNS.Upstream, ","), ""
	if e := c.Server.Egress; cfg.Mode == ModeServer && e != nil {
		cfg.DNSUpstream, cfg.EgressAllowed = strings.Join(e.DNSUpstream, ","), strings.Join(e.PrivatePrefixes, ",")
	}
	cfg.KillSwitch, cfg.AllowLAN = c.Device.Defaults.KillSwitch, c.Device.Defaults.AllowLAN
	cfg.FailClosedAfterCrash = c.Device.FailClosedAfterCrash
	redial := defaultRealityConfig().Redial
	if c.Transports.Reality != nil {
		redial = c.Transports.Reality.Redial
	}
	cfg.RedialOnLoss, cfg.RedialMinWait, cfg.RedialMaxPerHour = !redial.Off, redial.MinWait, redial.MaxAttemptsH
	cfg.RedialLossThreshold = lossPercent
	// What reality's and udp's options hold reaches them through
	// Configure, not these.
	cfg.LinkMTU, cfg.ConnectTimeout, cfg.NotSentLowat = 0, reality.DefaultConnectTimeout, NotSentLowatAuto
	cfg.TransportOptions = options
}

func defaultRealityConfig() RealityConfig {
	return *newEntry(reflect.TypeFor[*RealityConfig]()).Interface().(*RealityConfig)
}
