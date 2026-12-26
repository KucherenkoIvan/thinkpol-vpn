package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ApplySettings takes each setting from its flag if given, else the
// ConfigFile, else the built-in default. A device in no space yet needs no
// ConfigFile.
func ApplySettings(cfg *Config, cf *ConfigFlags) error {
	r, err := readSettings(cfg.ConfigPath, cfg.NoConfig, cf)
	server := cf != nil && cf.byName["mode"].text == string(ModeServer)
	if errors.As(err, new(noConfigError)) && !server && cfg.outsideSpace() {
		cfg.builtin = true
		r, err = readSettings(cfg.ConfigPath, true, cf)
	}
	if err != nil {
		return err
	}
	return r.applyTo(cfg)
}

// builtinConfig is what -no-config runs on and `config init` starts from. A
// server still has to be given its transports and roles: a machine forwards
// nothing unless its operator said so.
func builtinConfig(cf *ConfigFlags) []byte {
	if cf != nil && cf.byName["mode"].text == string(ModeServer) {
		return []byte(`{"mode": "server"}`)
	}
	return []byte(`{"mode": "tunnel", "transports": {"` + strings.Join(transportNames(), `": {}, "`) + `": {}}}`)
}

type resolvedConfig struct {
	FileConfig
	options map[string]json.RawMessage // checked by their transports
}

type noConfigError struct{ path string }

func (e noConfigError) Error() string {
	at := ""
	if e.path != DefaultConfigPath {
		at = " -config " + e.path
	}
	return fmt.Sprintf("no %s: write one with `thinkpol config init%s -mode tunnel|network|server`, or run on the built-in defaults with `thinkpol up%s -no-config`",
		e.path, at, at)
}

func readSettings(path string, noConfig bool, cf *ConfigFlags) (resolvedConfig, error) {
	data, ok, err := readConfigFile(path)
	if err != nil {
		return resolvedConfig{}, err
	}
	from := path
	switch {
	case ok && noConfig:
		return resolvedConfig{}, &ConfigError{fmt.Errorf("%s exists, and -no-config would ignore it: leave the flag out, or remove the file", from)}
	case noConfig:
		data, from = builtinConfig(cf), "-no-config, the flags over the defaults"
	case !ok:
		return resolvedConfig{}, &ConfigError{noConfigError{path}}
	}
	r, err := resolveConfig(data, cf)
	if err != nil {
		return r, &ConfigError{fmt.Errorf("%s: %w", from, err)}
	}
	return r, nil
}

// CheckIsolation refuses a server isolated by its container where confined
// (supervisor.CheckConfined) says there is none.
func CheckIsolation(cfg Config, confined func() error) error {
	if cfg.Mode != ModeServer || cfg.Isolation != supervisor.IsolationContainer {
		return nil
	}
	if err := confined(); err != nil {
		return &ConfigError{fmt.Errorf("key %q: %w", "server.isolation", err)}
	}
	return nil
}

// readOperatorSettings reads the settings as the service runs with them: no
// flag given.
func readOperatorSettings(cfg Config) (Config, error) {
	cfg.NoConfig = false
	err := ApplySettings(&cfg, nil)
	return cfg, err
}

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
	r.options, err = configureTransports(r.FileConfig)
	return r, err
}

// check's inFile are the keys the file holds, set those the file or a flag set.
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
		errs = append(errs, fmt.Errorf("key %q: no transport listed: list any of %s (in the file or with -transports)", "transports", strings.Join(transportNames(), ", ")))
	}
	for _, name := range slices.Sorted(maps.Keys(c.Transports)) {
		if i := c.Transports[name].IdleCheck; i.Min > i.Max && i.Max > 0 {
			errs = append(errs, fmt.Errorf("key %q: min %v is above max %v (what isn't set is the transport's default)", "transports."+name+".idle_check", i.Min, i.Max))
		}
	}
	if programs := c.programs(); len(programs) > 0 {
		key := "transports." + slices.Min(slices.Collect(maps.Keys(programs))) + ".program"
		if err := program.Supported(); err != nil {
			errs = append(errs, fmt.Errorf("key %q: %w", key, err))
		} else if server && c.Server.Isolation != string(supervisor.IsolationContainer) {
			errs = append(errs, fmt.Errorf("key %q: a server runs a transport's program only with isolation container", key))
		}
	}
	if server && c.Server.Ingress == nil && c.Server.Relay == nil && c.Server.Egress == nil {
		errs = append(errs, fmt.Errorf("key %q: a server with no role listed: list ingress, relay or egress (in the file or with -server.roles)", "server"))
	}
	if c.Mode == "network" && c.Device.Defaults.KillSwitch {
		errs = append(errs, fmt.Errorf("key %q: true in network mode, which has no kill switch: it would refuse everything outside the overlay", "device.defaults.kill_switch"))
	}
	return errors.Join(errs...)
}

// programs are the paths by their transports' names.
func (c FileConfig) programs() map[string]string {
	programs := map[string]string{}
	for name, t := range c.Transports {
		if t.Program != "" {
			programs[name] = t.Program
		}
	}
	return programs
}

// configureTransports passes each listed transport's options, unread, to its
// Configure, which refuses a bad key.
func configureTransports(c FileConfig) (map[string]json.RawMessage, error) {
	listed := c.Transports.listed()
	_, err := Transports(TransportOptions{Options: listed})
	if te := (*TransportConfigError)(nil); errors.As(err, &te) {
		key := "transports." + te.Name + ".options"
		if oe := (*transport.OptionError)(nil); errors.As(te.Err, &oe) {
			return nil, fmt.Errorf("key %q: %w", key+"."+oe.Key, oe.Err)
		}
		return nil, fmt.Errorf("key %q: %w", key, te.Err)
	}
	if err != nil {
		return nil, err
	}
	return listed, nil
}

func (r resolvedConfig) applyTo(cfg *Config) error {
	cfg.Mode, cfg.RouteScope = ModeDevice, routetable.RouteScopeAll
	cfg.Allowed = Allowed{Transports: slices.Sorted(maps.Keys(r.options))}
	upstreams, allowed := r.DNS.Upstream, []string(nil)
	switch r.Mode {
	case "network":
		cfg.RouteScope = routetable.RouteScopeOverlay
	case string(ModeServer):
		cfg.Mode, cfg.Isolation = ModeServer, supervisor.Isolation(r.Server.Isolation)
		cfg.Allowed.Ingress, cfg.Allowed.Relay, cfg.Allowed.Egress = r.Server.Ingress != nil, r.Server.Relay != nil, r.Server.Egress != nil
		upstreams = nil
		if e := r.Server.Egress; e != nil {
			upstreams, allowed, cfg.EgressInterface = e.DNSUpstream, e.PrivatePrefixes, e.Interface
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
	d := r.Device.Defaults
	cfg.Defaults = DeviceSettings{ConnectOnBoot: d.ConnectOnBoot, KillSwitch: d.KillSwitch, AllowLAN: d.AllowLAN}
	if cfg.Defaults.Rules.SplitTunnel, err = rules.ParseSplitTunnel(d.SplitTunnel); err != nil {
		return err
	}
	if cfg.Defaults.Rules.Rules, err = parseAll(d.RoutingRules, netmap.ParseRule); err != nil {
		return err
	}
	cfg.FailClosedAfterCrash = r.Device.FailClosedAfterCrash
	cfg.LinkOptions = map[string]path.LinkOptions{}
	for name, t := range r.Transports {
		cfg.LinkOptions[name] = path.LinkOptions{
			Timing:     transport.Timing{WakeupLimit: time.Duration(t.WakeupLimitSeconds) * time.Second, IdleCheckMin: t.IdleCheck.Min, IdleCheckMax: t.IdleCheck.Max},
			LossRedial: path.LossRedial{Off: t.Redial.Off, MinWait: t.Redial.MinWait, MaxPerHour: t.Redial.MaxAttemptsH},
		}
	}
	cfg.TransportOptions, cfg.Programs = r.options, r.programs()
	return nil
}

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
