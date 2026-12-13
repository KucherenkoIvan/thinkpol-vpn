package agent

import (
	"encoding/json"
	"flag"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// The device sample of docs/design/config-revision.md "config.json".
const deviceSample = `{
  "mode": "tunnel",
  "log_level": "info",
  "dns": { "enabled": true, "upstream": ["192.0.2.53"] },
  "device": {
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": true, "split_tunnel": "domestic-direct" }
  },
  "links": { "failover": "dial", "return_after": "2s" },
  "transports": {
    "reality": {
      "redial": { "min_wait": "2m", "max_attempts_h": 4 },
      "options": { "connect_timeout": "2s" }
    },
    "udp": { "redial": "off" }
  }
}`

// The server sample of the same section.
const serverSample = `{
  "mode": "server",
  "server": {
    "isolation": "container",
    "relay": {},
    "egress": { "private_prefixes": [], "dns_upstream": ["192.0.2.53"] }
  },
  "transports": { "reality": {} }
}`

// configFlags parses args as up's config.json flags.
func configFlags(t *testing.T, args ...string) *ConfigFlags {
	t.Helper()
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cf := BindConfigFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return cf
}

// resolve is config.json's data under args, carried into a Config of
// the defaults, as ApplySettings does after reading the file.
func resolve(t *testing.T, data string, args ...string) (Config, error) {
	t.Helper()
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	fc, err := ResolveFileConfig([]byte(data), configFlags(t, args...))
	if err != nil {
		return cfg, err
	}
	options, loss, err := configureTransports(fc)
	if err != nil {
		return cfg, err
	}
	fc.applyTo(&cfg, options, loss)
	return cfg, nil
}

func mustResolve(t *testing.T, data string, args ...string) Config {
	t.Helper()
	cfg, err := resolve(t, data, args...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return cfg
}

// Walking FileConfig by its json tags alone, every key has a flag named
// after its path and a default tag, and every config.json flag is a key's
// or one of the two list flags, which list exactly the entries their tags
// name. An options object's keys are its transport's, not walked.
func TestEveryConfigKeyHasAFlagAndADefault(t *testing.T) {
	type key struct {
		path string
		def  bool
	}
	var keys []key
	lists := map[string][]string{}
	var walk func(t reflect.Type, prefix string)
	walk = func(rt reflect.Type, prefix string) {
		for i := range rt.NumField() {
			f := rt.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			path := name
			if prefix != "" {
				path = prefix + "." + name
			}
			ft := f.Type
			if g, ok := f.Tag.Lookup("grant"); ok {
				lists[g] = append(lists[g], name)
				walk(ft.Elem(), path)
				continue
			}
			_, def := f.Tag.Lookup("default")
			switch {
			case ft.Kind() == reflect.Struct && ft != reflect.TypeFor[OffDuration]():
				if _, ok := reflect.New(ft).Interface().(interface{ offable() }); ok {
					keys = append(keys, key{path, def})
				}
				walk(ft, path)
			default:
				keys = append(keys, key{path, def})
			}
		}
	}
	walk(reflect.TypeFor[FileConfig](), "")

	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	BindConfigFlags(fs)
	flags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) { flags[f.Name] = true })
	for _, k := range keys {
		name := strings.ReplaceAll(k.path, "_", "-")
		if !flags[name] {
			t.Errorf("key %s has no flag -%s", k.path, name)
		}
		if !k.def {
			t.Errorf("key %s has no default tag", k.path)
		}
		delete(flags, name)
	}
	if !slices.Equal(lists["transports"], []string{"reality", "udp"}) || !slices.Equal(lists["server.roles"], []string{"ingress", "relay", "egress"}) {
		t.Errorf("list flags list %v", lists)
	}
	for name := range lists {
		if !flags[name] {
			t.Errorf("no list flag -%s", name)
		}
		delete(flags, name)
	}
	for name := range flags {
		t.Errorf("flag -%s is no key's", name)
	}
	if len(keys) != 27 { // the note's table, each transport's keys counted per transport
		t.Errorf("only %d keys walked", len(keys))
	}
	// Every default parses (defaultFileConfig panics on one that doesn't)
	// and is what the note's table says.
	c := defaultFileConfig()
	if c.LogLevel != "info" || !c.DNS.Enabled || !c.Device.FailClosedAfterCrash || c.Server.Isolation != "container" ||
		c.Links.Failover != "dial" || c.Links.ReturnAfter != (OffDuration{D: 2 * time.Second}) || c.Device.Defaults.SplitTunnel != "space" ||
		c.Transports.Reality != nil || c.Transports.UDP != nil {
		t.Errorf("defaults %+v", c)
	}
	r := defaultRealityConfig()
	if r.Redial != (Redial{MinWait: 2 * time.Minute, MaxAttemptsH: 4}) || string(r.Options) != "{}" {
		t.Errorf("reality's defaults %+v", r)
	}
	u := *newEntry(reflect.TypeFor[*UDPConfig]()).Interface().(*UDPConfig)
	if !u.Redial.Off || u.Redial.MinWait != 2*time.Minute {
		t.Errorf("udp's defaults %+v", u)
	}
}

// Both samples of the note resolve, and carry into the settings the node
// runs with: the device's into a tunnel device with today's loss rule, the
// server's into a container-isolated exit.
func TestTheNotesSamplesResolve(t *testing.T) {
	dev := mustResolve(t, deviceSample)
	if dev.Mode != ModeDevice || dev.RouteScope != routetable.RouteScopeAll || !dev.KillSwitch || dev.DNSUpstream != "192.0.2.53" || !dev.FailClosedAfterCrash ||
		!dev.RedialOnLoss || dev.RedialMinWait != 2*time.Minute || dev.RedialMaxPerHour != 4 || dev.RedialLossThreshold != 4 {
		t.Errorf("device sample: %+v", dev)
	}
	if got := dev.TransportOptions; len(got) != 2 || string(got["reality"]) != `{"connect_timeout":"2s"}` || string(got["udp"]) != "{}" {
		t.Errorf("device sample's options %q", got)
	}
	srv := mustResolve(t, serverSample)
	if srv.Mode != ModeServer || srv.Isolation != supervisor.IsolationContainer || srv.DNSUpstream != "192.0.2.53" || srv.EgressAllowed != "" || srv.KillSwitch {
		t.Errorf("server sample: %+v", srv)
	}
	if err := srv.Validate(); err != nil && !strings.Contains(err.Error(), "state directory") {
		t.Errorf("server sample: %v", err)
	}
	net := mustResolve(t, `{"mode": "network", "transports": {"udp": {}}}`)
	if net.Mode != ModeDevice || net.RouteScope != routetable.RouteScopeOverlay {
		t.Errorf("network mode: %+v", net)
	}
	sup := mustResolve(t, `{"mode": "server", "server": {"isolation": "supervisor", "ingress": {}}, "transports": {"udp": {}}}`)
	if sup.Isolation != supervisor.IsolationNamespaces {
		t.Errorf("supervisor isolation: %q", sup.Isolation)
	}
}

// links.*, skip_when_degraded, udp's redial and the device defaults that
// wait for preferences.pb are checked but act on nothing yet: set to
// other values they leave the settings the node runs with as they were.
func TestLinkHealthKeysChangeNothingYet(t *testing.T) {
	base := mustResolve(t, deviceSample)
	other := mustResolve(t, `{
  "mode": "tunnel",
  "log_level": "info",
  "dns": { "enabled": true, "upstream": ["192.0.2.53"] },
  "device": {
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": true, "split_tunnel": "off", "connect_on_boot": true, "failover": "warm", "routing_rules": ["domain:example.net -> direct"] }
  },
  "links": { "failover": "warm", "return_after": "off" },
  "transports": {
    "reality": {
      "redial": { "min_wait": "2m", "max_attempts_h": 4 },
      "skip_when_degraded": true,
      "options": { "connect_timeout": "2s" }
    },
    "udp": { "redial": { "min_wait": "10s", "max_attempts_h": 60 }, "skip_when_degraded": true }
  }
}`)
	if !reflect.DeepEqual(base, other) {
		t.Errorf("settings differ:\n%+v\n%+v", base, other)
	}
}

// reality's redial is today's loss rule until link health's H3b: "off"
// turns it off, its object sets the waits, and reality's
// loss_threshold_percent comes back as its threshold; udp's redial, off
// or on, leaves reality's alone.
func TestRealitysRedialIsTheLossRule(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		args []string
		want [4]any // off, min wait, max per hour, threshold
	}{
		"defaults": {`{"mode": "tunnel", "transports": {"reality": {}}}`, nil, [4]any{false, 2 * time.Minute, 4, 4.0}},
		"off":      {`{"mode": "tunnel", "transports": {"reality": {"redial": "off"}}}`, nil, [4]any{true, 2 * time.Minute, 4, 4.0}},
		"object": {`{"mode": "tunnel", "transports": {"reality": {"redial": {"min_wait": "5m", "max_attempts_h": 2}, "options": {"loss_threshold_percent": 7.5}}}}`, nil,
			[4]any{false, 5 * time.Minute, 2, 7.5}},
		"udp off, reality on":     {`{"mode": "tunnel", "transports": {"reality": {}, "udp": {"redial": "off"}}}`, nil, [4]any{false, 2 * time.Minute, 4, 4.0}},
		"udp on, reality off":     {`{"mode": "tunnel", "transports": {"reality": {"redial": "off"}, "udp": {"redial": {"min_wait": "1m"}}}}`, nil, [4]any{true, 2 * time.Minute, 4, 4.0}},
		"reality not listed":      {`{"mode": "tunnel", "transports": {"udp": {}}}`, nil, [4]any{false, 2 * time.Minute, 4, 4.0}},
		"a flag turns it off":     {`{"mode": "tunnel", "transports": {"reality": {}}}`, []string{"-transports.reality.redial", "off"}, [4]any{true, 2 * time.Minute, 4, 4.0}},
		"a limit's flag turns on": {`{"mode": "tunnel", "transports": {"reality": {"redial": "off"}}}`, []string{"-transports.reality.redial.min-wait", "3m"}, [4]any{false, 3 * time.Minute, 4, 4.0}},
		"the options flag's threshold": {`{"mode": "tunnel", "transports": {"reality": {"options": {"loss_threshold_percent": 5}}}}`,
			[]string{"-transports.reality.options", `{"loss_threshold_percent": 9}`}, [4]any{false, 2 * time.Minute, 4, 9.0}},
	} {
		cfg := mustResolve(t, tc.file, tc.args...)
		lr := cfg.LossRedial()
		got := [4]any{lr.Off, lr.MinWait, lr.MaxPerHour, cfg.RedialLossThreshold}
		if got != tc.want || lr.Threshold != cfg.RedialLossThreshold/100 {
			t.Errorf("%s: %v (%+v), want %v", name, got, lr, tc.want)
		}
	}
}

// A flag beats the file, which beats the default, for a scalar key and a
// list key alike.
func TestConfigPrecedence(t *testing.T) {
	const file = `{"mode": "tunnel", "log_level": "warn", "dns": {"upstream": ["192.0.2.53", "192.0.2.54:5353"]}, "transports": {"udp": {}}}`
	none := mustResolve(t, `{"mode": "tunnel", "transports": {"udp": {}}}`)
	fromFile := mustResolve(t, file)
	fromFlag := mustResolve(t, file, "-log-level", "debug", "-dns.upstream", "198.51.100.1, 198.51.100.2:53")
	if none.LogLevel != "info" || none.DNSUpstream != "" {
		t.Errorf("defaults: %q %q", none.LogLevel, none.DNSUpstream)
	}
	if fromFile.LogLevel != "warn" || fromFile.DNSUpstream != "192.0.2.53,192.0.2.54:5353" {
		t.Errorf("file: %q %q", fromFile.LogLevel, fromFile.DNSUpstream)
	}
	if fromFlag.LogLevel != "debug" || fromFlag.DNSUpstream != "198.51.100.1,198.51.100.2:53" {
		t.Errorf("flags: %q %q", fromFlag.LogLevel, fromFlag.DNSUpstream)
	}
	// A list flag set empty empties the list.
	if c := mustResolve(t, file, "-dns.upstream", ""); c.DNSUpstream != "" {
		t.Errorf("an empty list flag: %q", c.DNSUpstream)
	}
}

// config.json is read as strictly as node.json: each refusal names the
// key's path.
func TestConfigFileIsStrict(t *testing.T) {
	for name, tc := range map[string]struct{ file, want string }{
		"empty":                     {" \n", "empty"},
		"not an object":             {`["mode"]`, "want a JSON object"},
		"unknown key":               {`{"mode": "tunnel", "modes": 1, "transports": {"udp": {}}}`, `unknown key "modes"`},
		"unknown nested key":        {`{"mode": "tunnel", "dns": {"upstreams": []}, "transports": {"udp": {}}}`, `unknown key "dns.upstreams"`},
		"unknown transport":         {`{"mode": "tunnel", "transports": {"tls": {}}}`, `unknown key "transports.tls"`},
		"unknown redial key":        {`{"mode": "tunnel", "transports": {"reality": {"redial": {"wait": "1m"}}}}`, `unknown key "transports.reality.redial.wait"`},
		"duplicate key":             {`{"mode": "tunnel", "mode": "network", "transports": {"udp": {}}}`, `key "mode" given twice`},
		"duplicate nested key":      {`{"mode": "tunnel", "links": {"failover": "dial", "failover": "warm"}, "transports": {"udp": {}}}`, `key "links.failover" given twice`},
		"duplicate option":          {`{"mode": "tunnel", "transports": {"reality": {"options": {"coalesce": true, "coalesce": false}}}}`, `key "transports.reality.options.coalesce" given twice`},
		"null":                      {`{"mode": "tunnel", "log_level": null, "transports": {"udp": {}}}`, `key "log_level": null`},
		"nested null":               {`{"mode": "tunnel", "server": null, "transports": {"udp": {}}}`, `key "server": null`},
		"null option":               {`{"mode": "tunnel", "transports": {"reality": {"options": {"connect_timeout": null}}}}`, `key "transports.reality.options.connect_timeout": null`},
		"null in a list":            {`{"mode": "tunnel", "dns": {"upstream": [null]}, "transports": {"udp": {}}}`, `key "dns.upstream": null in a list`},
		"wrong type: enum":          {`{"mode": 1, "transports": {"udp": {}}}`, `key "mode": want a string, not 1`},
		"wrong type: bool":          {`{"mode": "tunnel", "dns": {"enabled": "yes"}, "transports": {"udp": {}}}`, `key "dns.enabled": want true or false, not "yes"`},
		"wrong type: duration":      {`{"mode": "tunnel", "transports": {"reality": {"redial": {"min_wait": 120}}}}`, `key "transports.reality.redial.min_wait": want a string, not 120`},
		"wrong type: number":        {`{"mode": "tunnel", "transports": {"reality": {"redial": {"max_attempts_h": "4"}}}}`, `key "transports.reality.redial.max_attempts_h": want a whole number`},
		"wrong type: list":          {`{"mode": "tunnel", "dns": {"upstream": "192.0.2.53"}, "transports": {"udp": {}}}`, `key "dns.upstream": want a list`},
		"wrong type: section":       {`{"mode": "tunnel", "links": "dial", "transports": {"udp": {}}}`, `key "links": want a JSON object`},
		"wrong type: redial":        {`{"mode": "tunnel", "transports": {"reality": {"redial": "on"}}}`, `key "transports.reality.redial": want "off" or an object`},
		"wrong type: options":       {`{"mode": "tunnel", "transports": {"reality": {"options": []}}}`, `key "transports.reality.options": want an object`},
		"a server section, tunnel":  {`{"mode": "tunnel", "server": {"relay": {}}, "transports": {"udp": {}}}`, `key "server": a server's section, and the mode is tunnel`},
		"a server section, network": {`{"mode": "network", "server": {}, "transports": {"udp": {}}}`, `key "server": a server's section`},
		"a device section, server":  {`{"mode": "server", "device": {}, "server": {"relay": {}}, "transports": {"udp": {}}}`, `key "device": a device's section, and the mode is server`},
		"no mode":                   {`{"transports": {"udp": {}}}`, `key "mode": required`},
		"bad mode":                  {`{"mode": "device", "transports": {"udp": {}}}`, `key "mode": "device": want tunnel, network, server`},
		"out of bounds":             {`{"mode": "tunnel", "transports": {"reality": {"redial": {"min_wait": "5s"}}}}`, `key "transports.reality.redial.min_wait": "5s": want a duration from 10s to 1h0m0s`},
		"attempts out of bounds":    {`{"mode": "tunnel", "transports": {"udp": {"redial": {"max_attempts_h": 61}}}}`, `key "transports.udp.redial.max_attempts_h": "61": want a whole number from 1 to 60`},
		"return after":              {`{"mode": "tunnel", "links": {"return_after": "25h"}, "transports": {"udp": {}}}`, `key "links.return_after": "25h": want a duration from 0s to 24h0m0s, or off`},
		"interface":                 {`{"mode": "tunnel", "interface_name": "a/b", "transports": {"udp": {}}}`, `key "interface_name": interface name "a/b"`},
		"prefix":                    {`{"mode": "server", "server": {"egress": {"private_prefixes": ["10.0.0.1"]}}, "transports": {"udp": {}}}`, `key "server.egress.private_prefixes"`},
		"rule":                      {`{"mode": "tunnel", "device": {"defaults": {"routing_rules": ["anything"]}}, "transports": {"udp": {}}}`, `key "device.defaults.routing_rules"`},
		"more after the object":     {`{"mode": "tunnel", "transports": {"udp": {}}} {}`, "more after the object"},
	} {
		_, err := resolve(t, tc.file)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// What config.json can't start with: no transport listed, a server with
// no role, the kill switch in network mode, a device's DNS upstream on a
// server.
func TestConfigStartRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		args []string
		want string
	}{
		"no transports":            {`{"mode": "tunnel"}`, nil, `key "transports": no transport listed`},
		"an empty transports":      {`{"mode": "tunnel", "transports": {}}`, nil, `key "transports": no transport listed`},
		"the list flag empties it": {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-transports", ""}, `key "transports": no transport listed`},
		"a server with no role":    {`{"mode": "server", "server": {"isolation": "supervisor"}, "transports": {"udp": {}}}`, nil, `key "server": a server with no role listed`},
		"a server with no section": {`{"mode": "server", "transports": {"udp": {}}}`, nil, `key "server": a server with no role listed`},
		"kill switch, network":     {`{"mode": "network", "device": {"defaults": {"kill_switch": true}}, "transports": {"udp": {}}}`, nil, `key "device.defaults.kill_switch": true in network mode`},
		"kill switch flag, network": {`{"mode": "network", "transports": {"udp": {}}}`, []string{"-device.defaults.kill-switch"},
			`key "device.defaults.kill_switch": true in network mode`},
		"a device's upstream, server": {`{"mode": "server", "dns": {"upstream": ["192.0.2.53"]}, "server": {"relay": {}}, "transports": {"udp": {}}}`, nil, `key "dns.upstream": a device's`},
		"a server section by flag":    {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-server.isolation", "supervisor"}, `key "server": a server's section`},
		"a flag's mode, file's other": {`{"mode": "server", "server": {"relay": {}}, "transports": {"udp": {}}}`, []string{"-mode", "tunnel"}, `key "server": a server's section, and the mode is tunnel`},
	} {
		_, err := resolve(t, tc.file, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// The kill switch is fine in tunnel mode, a role or a transport by
	// its list flag only.
	for _, ok := range []struct {
		file string
		args []string
	}{
		{`{"mode": "tunnel", "device": {"defaults": {"kill_switch": true}}, "transports": {"udp": {}}}`, nil},
		{`{"mode": "server", "transports": {"udp": {}}}`, []string{"-server.roles", "relay"}},
		{`{"mode": "tunnel"}`, []string{"-transports", "reality"}},
	} {
		if _, err := resolve(t, ok.file, ok.args...); err != nil {
			t.Errorf("%s %v: %v", ok.file, ok.args, err)
		}
	}
}

// Only the list flags grant: a flag under a transport or a role that
// neither the file nor its list flag lists is refused, the same flag with
// the entry listed taken; a list flag replaces the file's list.
func TestOnlyTheListFlagsGrant(t *testing.T) {
	const device = `{"mode": "tunnel", "transports": {"reality": {}}}`
	const server = `{"mode": "server", "server": {"relay": {}}, "transports": {"reality": {}}}`
	for name, tc := range map[string]struct {
		file string
		args []string
		want string // "" for accepted
	}{
		"an unlisted transport's limit":       {device, []string{"-transports.udp.redial.min-wait", "1m"}, "flag -transports.udp.redial.min-wait: transports.udp isn't listed"},
		"an unlisted transport's options":     {device, []string{"-transports.udp.options", `{"max_send_mtu": 1400}`}, "flag -transports.udp.options: transports.udp isn't listed"},
		"an unlisted transport's skip":        {device, []string{"-transports.udp.skip-when-degraded"}, "transports.udp isn't listed"},
		"listed by the file":                  {`{"mode": "tunnel", "transports": {"reality": {}, "udp": {}}}`, []string{"-transports.udp.redial.min-wait", "1m"}, ""},
		"listed by the flag":                  {device, []string{"-transports", "reality,udp", "-transports.udp.redial.min-wait", "1m"}, ""},
		"delisted by the flag":                {device, []string{"-transports", "udp", "-transports.reality.redial", "off"}, "transports.reality isn't listed"},
		"an unknown entry in the list":        {device, []string{"-transports", "reality,tls"}, `flag -transports: "tls": want any of reality, udp`},
		"an unlisted role's key":              {server, []string{"-server.egress.private-prefixes", "10.0.0.0/8"}, "flag -server.egress.private-prefixes: server.egress isn't listed"},
		"a role listed by the flag":           {server, []string{"-server.roles", "relay,egress", "-server.egress.private-prefixes", "10.0.0.0/8"}, ""},
		"a role listed by the file":           {`{"mode": "server", "server": {"egress": {}}, "transports": {"reality": {}}}`, []string{"-server.egress.dns-upstream", "192.0.2.53"}, ""},
		"an unknown role":                     {server, []string{"-server.roles", "exit"}, `flag -server.roles: "exit": want any of ingress, relay, egress`},
		"off and a limit":                     {device, []string{"-transports.reality.redial", "off", "-transports.reality.redial.min-wait", "1m"}, "off, with -transports.reality.redial.min-wait"},
		"a redial that is neither off nor on": {device, []string{"-transports.reality.redial", "maybe"}, `"maybe": want off or on`},
		"a bad value by flag":                 {device, []string{"-links.failover", "hot"}, `flag -links.failover: "hot": want dial, probe, warm`},
	} {
		_, err := resolve(t, tc.file, tc.args...)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// The flag's list replaces the file's: reality's settings go with it.
	cfg := mustResolve(t, `{"mode": "tunnel", "transports": {"reality": {"redial": "off"}}}`, "-transports", "udp")
	if _, ok := cfg.TransportOptions["reality"]; ok || !cfg.RedialOnLoss {
		t.Errorf("reality delisted by the flag: %+v", cfg)
	}
	// A list flag's entry gets its defaults.
	cfg = mustResolve(t, `{"mode": "tunnel", "transports": {"udp": {}}}`, "-transports", "udp,reality")
	if string(cfg.TransportOptions["reality"]) != "{}" {
		t.Errorf("reality listed by the flag: %q", cfg.TransportOptions)
	}
}

// Core checks the file down to each options object and passes it on
// unread: the transport's Configure refuses a bad key, named under
// transports.<name>.options; -transports.<name>.options overrides the
// file's keys one by one.
func TestTransportOptionsGoToTheTransport(t *testing.T) {
	cfg := mustResolve(t, `{"mode": "tunnel", "transports": {"reality": {"options": {"connect_timeout": "3s", "unsent_limit_bytes": 65536}}, "udp": {"options": {"max_send_mtu": 1400}}}}`,
		"-transports.reality.options", `{"unsent_limit_bytes": "auto", "coalesce": true}`)
	var got map[string]any
	if err := json.Unmarshal(cfg.TransportOptions["reality"], &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]any{"connect_timeout": "3s", "unsent_limit_bytes": "auto", "coalesce": true}) {
		t.Errorf("reality's options %s", cfg.TransportOptions["reality"])
	}
	if string(cfg.TransportOptions["udp"]) != `{"max_send_mtu":1400}` {
		t.Errorf("udp's options %s", cfg.TransportOptions["udp"])
	}
	// The transports the node builds take them.
	reg, err := Transports(TransportOptions{Options: cfg.TransportOptions})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := reg.Get("udp")
	if m := u.(interface{ MaxSendMTU() int }).MaxSendMTU(); m != 1400 {
		t.Errorf("udp's max send MTU %d", m)
	}
	r, _ := reg.Get("reality")
	if n, auto := r.(interface{ NotSent() (int, bool) }).NotSent(); n != 0 || !auto {
		t.Errorf("reality's unsent bound %d %v", n, auto)
	}

	for name, tc := range map[string]struct {
		file string
		args []string
		want string
	}{
		"an unknown option":       {`{"mode": "tunnel", "transports": {"reality": {"options": {"connect_timout": "3s"}}}}`, nil, `key "transports.reality.options.connect_timout": unknown option`},
		"an option out of bounds": {`{"mode": "tunnel", "transports": {"reality": {"options": {"connect_timeout": "6s"}}}}`, nil, `key "transports.reality.options.connect_timeout": "6s"`},
		"a bad option by flag": {`{"mode": "tunnel", "transports": {"reality": {}}}`, []string{"-transports.reality.options", `{"loss_threshold_percent": 51}`},
			`key "transports.reality.options.loss_threshold_percent": 51`},
		"udp's option":        {`{"mode": "tunnel", "transports": {"udp": {"options": {"max_send_mtu": 700}}}}`, nil, `key "transports.udp.options.max_send_mtu": 700`},
		"an option's type":    {`{"mode": "tunnel", "transports": {"udp": {"options": {"max_send_mtu": "1400"}}}}`, nil, `key "transports.udp.options.max_send_mtu": want a whole number`},
		"a flag not JSON":     {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-transports.udp.options", "max_send_mtu=1400"}, "flag -transports.udp.options: want a JSON object"},
		"a flag's duplicate":  {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-transports.udp.options", `{"max_send_mtu": 1, "max_send_mtu": 2}`}, `key "max_send_mtu" given twice`},
		"an unsent bound":     {`{"mode": "tunnel", "transports": {"reality": {"options": {"unsent_limit_bytes": 100}}}}`, nil, `key "transports.reality.options.unsent_limit_bytes"`},
		"an unsent bound str": {`{"mode": "tunnel", "transports": {"reality": {"options": {"unsent_limit_bytes": "max"}}}}`, nil, `key "transports.reality.options.unsent_limit_bytes"`},
	} {
		_, err := resolve(t, tc.file, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
