package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// ApplySettings takes each setting from its flag if given, else the
// ConfigFile, else the built-in default. A machine in no space yet needs no
// ConfigFile, unless it is to run closed off.
func ApplySettings(cfg *Config, cf *ConfigFlags) error {
	r, err := readSettings(cfg.ConfigPath, cfg.NoConfig, cf)
	if errors.As(err, new(noConfigError)) && !cf.closedOff() && cfg.outsideSpace() {
		cfg.builtin = true
		r, err = readSettings(cfg.ConfigPath, true, cf)
	}
	if err != nil {
		return err
	}
	return r.applyTo(cfg)
}

// builtinConfig is what -no-config runs on and `config init` starts from. A node
// that runs closed off still has to be given its transports.
func builtinConfig(cf *ConfigFlags) []byte {
	if cf.closedOff() {
		return []byte(`{"isolation": "` + string(supervisor.IsolationContainer) + `"}`) // the flag says which
	}
	return []byte(`{"mode": "tunnel", "transports": {"` + strings.Join(transportNames(), `": {}, "`) + `": {}}}`)
}

type resolvedConfig struct {
	FileConfig
	set     map[string]bool            // the keys that the file or a flag set
	options map[string]json.RawMessage // checked by their transports
}

type noConfigError struct{ path string }

func (e noConfigError) Error() string {
	at := ""
	if e.path != DefaultConfigPath {
		at = " -config " + e.path
	}
	return fmt.Sprintf("no %s: write one with `thinkpol config init%s -mode tunnel|lan`, with -isolation supervisor|container in place of -mode on a node that only serves, or run on the built-in defaults with `thinkpol up%s -no-config`",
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
		return resolvedConfig{}, &ConfigError{Err: fmt.Errorf("%s exists, and -no-config would ignore it: leave the flag out, or remove the file", from)}
	case noConfig:
		data, from = builtinConfig(cf), "-no-config, the flags over the defaults"
	case !ok:
		return resolvedConfig{}, &ConfigError{Err: noConfigError{path}}
	}
	r, err := resolveConfig(data, cf)
	if err != nil {
		return r, &ConfigError{Err: fmt.Errorf("%s: %w", from, err)}
	}
	return r, nil
}

// CheckIsolation refuses a node isolated by its container where confined
// (supervisor.CheckConfined) says there is none.
func CheckIsolation(cfg Config, confined func() error) error {
	if cfg.Isolation != supervisor.IsolationContainer {
		return nil
	}
	if err := confined(); err != nil {
		return &ConfigError{Err: fmt.Errorf("key %q: %w", "isolation", err)}
	}
	return nil
}

// readOwnerSettings reads the settings as the service runs with them: no
// flag given.
func readOwnerSettings(cfg Config) (Config, error) {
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
	r.set = set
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
	anySet := func(prefix string) bool {
		for k, ok := range set {
			if ok && (k == prefix || strings.HasPrefix(k, prefix+".")) {
				return true
			}
		}
		return false
	}
	closedOff := c.Isolation != ""
	switch {
	case !inFile["mode"] && !inFile["isolation"]:
		errs = append(errs, fmt.Errorf("key %q: required in %s, or %q for a node that runs closed off", "mode", ConfigFile, "isolation"))
	case set["mode"] && closedOff:
		errs = append(errs, fmt.Errorf("key %q: not with %q: a node that runs closed off only serves", "mode", "isolation"))
	}
	if closedOff {
		for _, key := range []string{"defaults", "fail_closed_after_crash"} {
			if anySet(key) {
				errs = append(errs, fmt.Errorf("key %q: not with %q: a node that runs closed off has no member", key, "isolation"))
			}
		}
		if set["dns.upstream"] {
			errs = append(errs, fmt.Errorf("key %q: not with %q: an exit node's resolvers are egress.dns_upstream", "dns.upstream", "isolation"))
		}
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
		} else if c.Isolation == string(supervisor.IsolationSupervisor) {
			errs = append(errs, fmt.Errorf("key %q: a node that runs closed off runs a transport's program only with isolation container", key))
		}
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
	cfg.Isolation = supervisor.Isolation(r.Isolation)
	cfg.Allowed = domain.Allowed{Transports: slices.Sorted(maps.Keys(r.options)), Ingress: r.Ingress != nil, Relay: r.Relay != nil, Egress: r.Egress != nil}
	var upstreams, allowed []string
	if e := r.Egress; e != nil {
		allowed, cfg.EgressInterface = e.PrivatePrefixes, e.Interface
		if cfg.ClosedOff() {
			upstreams = e.DNSUpstream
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
	if cfg.Defaults, err = r.choices(); err != nil {
		return err
	}
	cfg.FailClosedAfterCrash = r.FailClosedAfterCrash
	cfg.LossRedial = map[string]path.LossRedial{}
	for name, t := range r.Transports {
		cfg.LossRedial[name] = path.LossRedial{Off: t.Redial.Off, MinWait: t.Redial.MinWait, MaxPerHour: t.Redial.MaxAttemptsH}
	}
	cfg.TransportOptions, cfg.Programs = r.options, r.programs()
	return nil
}

// choices are the owner's own: a key left out is no choice.
func (r resolvedConfig) choices() (domain.Choices, error) {
	d := r.Defaults
	split, err := rules.ParseSplitTunnel(d.SplitTunnel)
	if err != nil {
		return domain.Choices{}, err
	}
	own, err := parseAll(d.RoutingRules, netmap.ParseRule)
	if err != nil {
		return domain.Choices{}, err
	}
	upstreams, err := parseAll(r.DNS.Upstream, parseUpstream)
	var links map[string]netmap.LinkTiming
	for name, t := range r.Transports {
		key := "transports." + name
		l := netmap.LinkTiming{WakeupLimit: ifSet(r.set[key+".wakeup_limit_seconds"], time.Duration(t.WakeupLimitSeconds)*time.Second),
			IdleCheck: ifSet(r.set[key+".idle_check.min"] || r.set[key+".idle_check.max"], netmap.IdleCheck{Min: t.IdleCheck.Min, Max: t.IdleCheck.Max})}
		if l == (netmap.LinkTiming{}) {
			continue
		}
		if links == nil {
			links = map[string]netmap.LinkTiming{}
		}
		links[name] = l
	}
	return domain.Choices{
		Mode: ifSet(r.set["mode"], domain.Mode(r.Mode)), ConnectOnBoot: ifSet(r.set["defaults.connect_on_boot"], d.ConnectOnBoot),
		SplitTunnel: ifSet(r.set["defaults.split_tunnel"], split), AddressRules: ifSet(r.set["defaults.routing_rules"], own),
		KillSwitch: ifSet(r.set["defaults.kill_switch"], d.KillSwitch), AllowLocalNetwork: ifSet(r.set["defaults.allow_local_network"], d.AllowLocalNetwork),
		DNSUpstreams:   ifSet(r.set["dns.upstream"], upstreams),
		RedialInterval: ifSet(r.set["link_redial_interval_ms"], time.Duration(r.LinkRedialIntervalMS)*time.Millisecond), Links: links,
		SuspendIdleLinks: ifSet(r.set["suspend_idle_links"], r.SuspendIdleLinks),
	}, err
}

func ifSet[T any](set bool, v T) *T {
	if !set {
		return nil
	}
	return &v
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
