package agent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/reality"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// The sample of a member's node of docs/design/configuration.md "config.json".
const deviceSample = `{
  "mode": "tunnel",
  "log_level": "info",
  "dns": { "enabled": true, "upstream": ["192.0.2.53"] },
  
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": true, "split_tunnel": "domestic-direct" }
  ,
  "transports": {
    "reality": {
      "redial": { "min_wait": "2m", "max_attempts_h": 4 },
      "options": { "connect_timeout": "2s" }
    },
    "udp": {}
  }
}`

// The sample of a node that runs closed off of the same section.
const serverSample = `{
  "isolation": "container", 
    "relay": {},
    "egress": { "private_prefixes": [], "dns_upstream": ["192.0.2.53"] }
  ,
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
	cfg := DefaultConfig()
	r, err := resolveConfig([]byte(data), configFlags(t, args...))
	if err != nil {
		return cfg, err
	}
	return cfg, r.applyTo(&cfg)
}

// text is a resolved list as its flag takes it.
func text[T fmt.Stringer](list []T) string {
	var out []string
	for _, v := range list {
		out = append(out, v.String())
	}
	return strings.Join(out, ",")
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
			if name == "" || name == "-" || f.Tag.Get("flag") == "-" {
				continue
			}
			path := name
			if prefix != "" {
				path = prefix + "." + name
			}
			ft := f.Type
			if ft.Kind() == reflect.Map {
				for _, name := range transportNames() {
					lists[f.Tag.Get("grant")] = append(lists[f.Tag.Get("grant")], name)
					walk(ft.Elem().Elem(), path+"."+name)
				}
				continue
			}
			if g, ok := f.Tag.Lookup("grant"); ok {
				lists[g] = append(lists[g], name)
				walk(ft.Elem(), path)
				continue
			}
			_, def := f.Tag.Lookup("default")
			def = def || strings.HasPrefix(prefix, "transports.") && (ft == durationType || name == "wakeup_limit_seconds") // the transport's own
			switch {
			case ft.Kind() == reflect.Struct:
				if ft == reflect.TypeFor[Redial]() {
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
	if !slices.Equal(lists["transports"], []string{"p2p", "reality", "udp"}) || !slices.Equal(lists["allow"], []string{"ingress", "relay", "egress"}) {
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
	if len(keys) != 37 { // the note's table, each transport's keys counted per transport
		t.Errorf("only %d keys walked", len(keys))
	}
	// Every default parses (defaultFileConfig panics on one that doesn't)
	// and is what the note's table says.
	c := defaultFileConfig()
	if c.LogLevel != "info" || !c.DNS.Enabled || !c.FailClosedAfterCrash || c.Mode != "" || c.Isolation != "" ||
		c.Defaults.SplitTunnel != "space" ||
		c.Transports != nil {
		t.Errorf("defaults %+v", c)
	}
	// Each key's default, read as its flag's text would be, is a value the
	// key takes; so is an empty one, where the help says what empty means.
	// A number or a duration has both bounds, a string never both an enum
	// and a check.
	for _, k := range configKeys() {
		_, lo := k.field.Tag.Lookup("min")
		_, hi := k.field.Tag.Lookup("max")
		_, enum := k.field.Tag.Lookup("enum")
		_, check := k.field.Tag.Lookup("check")
		bounded := k.field.Type.Kind() == reflect.Int || k.field.Type == durationType
		if bounded && (!lo || !hi) || enum && check {
			t.Errorf("key %s: tags %q", k.path, k.field.Tag)
		}
		if strings.Contains(k.field.Tag.Get("help"), "empty:") {
			if err := setText(reflect.New(k.field.Type).Elem(), k.field, ""); err != nil {
				t.Errorf("key %s: the help gives empty a meaning: %v", k.path, err)
			}
		}
		def := k.def
		switch {
		case k.field.Type == redialType:
			if def != "on" { // applyDefaults leaves Off false
				t.Errorf("key %s: default %q, want on", k.path, def)
			}
		case def != "" || k.field.Type.Kind() == reflect.Bool:
			if err := setText(reflect.New(k.field.Type).Elem(), k.field, def); err != nil {
				t.Errorf("key %s: default %q: %v", k.path, def, err)
			}
		}
	}
	r := c.Transports.list("reality")
	if r.Redial != (Redial{MinWait: 2 * time.Minute, MaxAttemptsH: 4}) || string(r.Options) != "{}" {
		t.Errorf("a transport's defaults %+v", r)
	}
}

// Both samples of the note resolve, and carry into the settings the node
// runs with: the device's into a tunnel device with today's loss rule, the
// server's into a container-isolated exit.
func TestTheNotesSamplesResolve(t *testing.T) {
	dev := mustResolve(t, deviceSample)
	if dev.ClosedOff() || *dev.Defaults.Mode != domain.ModeTunnel || !*dev.Defaults.KillSwitch || text(*dev.Defaults.DNSUpstreams) != "192.0.2.53:53" || !dev.FailClosedAfterCrash ||
		dev.LossRedial["reality"] != (path.LossRedial{MinWait: 2 * time.Minute, MaxPerHour: 4}) {
		t.Errorf("device sample: %+v", dev)
	}
	if got := dev.TransportOptions; len(got) != 2 || string(got["reality"]) != `{"connect_timeout":"2s"}` || string(got["udp"]) != "{}" {
		t.Errorf("device sample's options %q", got)
	}
	srv := mustResolve(t, serverSample)
	if !srv.ClosedOff() || srv.Isolation != supervisor.IsolationContainer || text(srv.DNSUpstreams) != "192.0.2.53:53" || srv.EgressAllowed != nil || srv.Defaults.KillSwitch != nil {
		t.Errorf("server sample: %+v", srv)
	}
	if err := srv.Validate(); err != nil {
		t.Errorf("server sample: %v", err)
	}
	net := mustResolve(t, `{"mode": "lan", "transports": {"udp": {}}}`)
	if net.ClosedOff() || *net.Defaults.Mode != domain.ModeLAN {
		t.Errorf("mode lan: %+v", net)
	}
	sup := mustResolve(t, `{"isolation": "supervisor", "ingress": {}, "transports": {"udp": {}}}`)
	if sup.Isolation != supervisor.IsolationSupervisor {
		t.Errorf("supervisor isolation: %q", sup.Isolation)
	}
}

// A transport's redial is the path layer's for its links: "off" turns it off,
// its object sets the limits.
func TestATransportsRedialIsThePathLayers(t *testing.T) {
	on := path.LossRedial{MinWait: 2 * time.Minute, MaxPerHour: 4}
	off := path.LossRedial{Off: true, MinWait: 2 * time.Minute, MaxPerHour: 4}
	for name, tc := range map[string]struct {
		file string
		args []string
		want path.LossRedial
	}{
		"defaults": {`{"mode": "tunnel", "transports": {"reality": {}}}`, nil, on},
		"off":      {`{"mode": "tunnel", "transports": {"reality": {"redial": "off"}}}`, nil, off},
		"object": {`{"mode": "tunnel", "transports": {"reality": {"redial": {"min_wait": "5m", "max_attempts_h": 2}}}}`, nil,
			path.LossRedial{MinWait: 5 * time.Minute, MaxPerHour: 2}},
		"another transport's":     {`{"mode": "tunnel", "transports": {"reality": {}, "udp": {"redial": "off"}}}`, nil, on},
		"a flag turns it off":     {`{"mode": "tunnel", "transports": {"reality": {}}}`, []string{"-transports.reality.redial", "off"}, off},
		"a limit's flag turns on": {`{"mode": "tunnel", "transports": {"reality": {"redial": "off"}}}`, []string{"-transports.reality.redial.min-wait", "3m"}, path.LossRedial{MinWait: 3 * time.Minute, MaxPerHour: 4}},
	} {
		if got := mustResolve(t, tc.file, tc.args...).LossRedial["reality"]; got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// link_redial_interval_ms is anybody's to choose unless set, on devices and servers, and at
// most an hour.
func TestTheLinkRedialInterval(t *testing.T) {
	const device, server = `{"mode": "tunnel", "transports": {"udp": {}}%s}`, `{"isolation": "container", "relay": {}, "transports": {"udp": {}}%s}`
	for _, file := range []string{device, server} {
		for set, want := range map[string]time.Duration{
			`, "link_redial_interval_ms": 0`:       0,
			`, "link_redial_interval_ms": 1500`:    1500 * time.Millisecond,
			`, "link_redial_interval_ms": 3600000`: time.Hour,
		} {
			if got := mustResolve(t, fmt.Sprintf(file, set)).Defaults.RedialInterval; got == nil || *got != want {
				t.Errorf("%q: %v, want %v", set, got, want)
			}
		}
		if got := mustResolve(t, fmt.Sprintf(file, "")).Defaults.RedialInterval; got != nil {
			t.Errorf("not set: %v", *got)
		}
		for _, bad := range []string{"-1", "3600001", "0.5", `"1m"`} {
			if _, err := resolve(t, fmt.Sprintf(file, `, "link_redial_interval_ms": `+bad)); err == nil || !strings.Contains(err.Error(), `key "link_redial_interval_ms"`) {
				t.Errorf("%s: %v, want it refused", bad, err)
			}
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
	if none.LogLevel != "info" || none.Defaults.DNSUpstreams != nil {
		t.Errorf("defaults: %q %v", none.LogLevel, none.Defaults.DNSUpstreams)
	}
	if fromFile.LogLevel != "warn" || text(*fromFile.Defaults.DNSUpstreams) != "192.0.2.53:53,192.0.2.54:5353" {
		t.Errorf("file: %q %q", fromFile.LogLevel, text(*fromFile.Defaults.DNSUpstreams))
	}
	if fromFlag.LogLevel != "debug" || text(*fromFlag.Defaults.DNSUpstreams) != "198.51.100.1:53,198.51.100.2:53" {
		t.Errorf("flags: %q %q", fromFlag.LogLevel, text(*fromFlag.Defaults.DNSUpstreams))
	}
	// A list flag set empty empties the list.
	if c := mustResolve(t, file, "-dns.upstream", "").Defaults; c.DNSUpstreams == nil || *c.DNSUpstreams != nil {
		t.Errorf("an empty list flag: %v", c.DNSUpstreams)
	}
}

// config.json's timings are the ones somebody set, an idle check as a whole.
func TestATransportsTimingsAreItsLinks(t *testing.T) {
	timing := func(wakeup, lo, hi time.Duration) map[string]netmap.LinkTiming {
		return map[string]netmap.LinkTiming{"udp": {WakeupLimit: &wakeup, IdleCheck: &netmap.IdleCheck{Min: lo, Max: hi}}}
	}
	const file = `{"mode": "tunnel", "transports": {"reality": {}, "udp": {"wakeup_limit_seconds": 8, "idle_check": {"max": "1m"}}}}`
	for name, tc := range map[string]struct {
		file string
		args []string
		want map[string]netmap.LinkTiming
	}{
		"the transports' own": {`{"mode": "tunnel", "transports": {"reality": {}, "udp": {}}}`, nil, nil},
		"the file's":          {file, nil, timing(8*time.Second, 5*time.Second, time.Minute)},
		"the flags'": {file, []string{"-transports.udp.wakeup-limit-seconds", "30", "-transports.udp.idle-check.min", "10m", "-transports.udp.idle-check.max", "10m"},
			timing(30*time.Second, 10*time.Minute, 10*time.Minute)},
	} {
		if got := mustResolve(t, tc.file, tc.args...).Defaults.Links; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// The keys' bounds are the ones every transport is held to.
	idle := [2]string{transport.MinIdleCheck.String(), transport.MaxIdleCheck.String()}
	bounds := map[string][2]string{
		"wakeup_limit_seconds": {"0", fmt.Sprint(transport.MaxWakeupLimit.Seconds())}, "idle_check.min": idle, "idle_check.max": idle,
	}
	for _, k := range configKeys() {
		b, ok := bounds[strings.TrimPrefix(k.path, "transports."+k.transport+".")]
		if got := [2]string{k.field.Tag.Get("min"), k.field.Tag.Get("max")}; ok && got != b {
			t.Errorf("key %s: bounds %v, want %v", k.path, got, b)
		}
	}
}

// config.json is read strictly: each refusal names the key's path.
func TestConfigFileIsStrict(t *testing.T) {
	for name, tc := range map[string]struct{ file, want string }{
		"empty":                     {" \n", "empty"},
		"not an object":             {`["mode"]`, "want a JSON object"},
		"invalid JSON":              {`{"mode": }`, "invalid JSON at byte"},
		"a trailing comma":          {`{"mode": "tunnel", "transports": {"udp": {}},}`, "invalid JSON"},
		"cut short":                 {`{"mode": "tunnel", "transports": {"udp": {}`, "invalid JSON"},
		"a key of another case":     {`{"Mode": "tunnel", "transports": {"udp": {}}}`, `unknown key "Mode"`},
		"two upstreams in one":      {`{"mode": "tunnel", "dns": {"upstream": ["192.0.2.53,192.0.2.54"]}, "transports": {"udp": {}}}`, `key "dns.upstream": DNS upstream "192.0.2.53,192.0.2.54"`},
		"unknown key":               {`{"mode": "tunnel", "modes": 1, "transports": {"udp": {}}}`, `unknown key "modes"`},
		"unknown nested key":        {`{"mode": "tunnel", "dns": {"upstreams": []}, "transports": {"udp": {}}}`, `unknown key "dns.upstreams"`},
		"unknown transport":         {`{"mode": "tunnel", "transports": {"tls": {}}}`, `unknown key "transports.tls": this build has p2p, reality, udp`},
		"unknown redial key":        {`{"mode": "tunnel", "transports": {"reality": {"redial": {"wait": "1m"}}}}`, `unknown key "transports.reality.redial.wait"`},
		"wakeup limit too long":     {`{"mode": "tunnel", "transports": {"udp": {"wakeup_limit_seconds": 31}}}`, `key "transports.udp.wakeup_limit_seconds": "31": want a whole number from 0 to 30`},
		"wakeup limit below zero":   {`{"mode": "tunnel", "transports": {"udp": {"wakeup_limit_seconds": -1}}}`, `key "transports.udp.wakeup_limit_seconds": "-1": want a whole number from 0 to 30`},
		"wakeup limit with a unit":  {`{"mode": "tunnel", "transports": {"udp": {"wakeup_limit_seconds": "8s"}}}`, `key "transports.udp.wakeup_limit_seconds": want `},
		"idle check too often":      {`{"mode": "tunnel", "transports": {"udp": {"idle_check": {"min": "4s"}}}}`, `key "transports.udp.idle_check.min": "4s": want a duration from 5s to 10m0s`},
		"idle check too rare":       {`{"mode": "tunnel", "transports": {"udp": {"idle_check": {"max": "11m"}}}}`, `key "transports.udp.idle_check.max": "11m": want a duration from 5s to 10m0s`},
		"idle check upside down":    {`{"mode": "tunnel", "transports": {"udp": {"idle_check": {"min": "1m"}}}}`, `key "transports.udp.idle_check": min 1m0s is above max 14s`},
		"duplicate key":             {`{"mode": "tunnel", "mode": "lan", "transports": {"udp": {}}}`, `key "mode" given twice`},
		"duplicate nested key":      {`{"mode": "tunnel", "dns": {"enabled": true, "enabled": false}, "transports": {"udp": {}}}`, `key "dns.enabled" given twice`},
		"duplicate option":          {`{"mode": "tunnel", "transports": {"reality": {"options": {"coalesce": true, "coalesce": false}}}}`, `key "transports.reality.options.coalesce" given twice`},
		"duplicate in a list":       {`{"mode": "tunnel", "transports": {"udp": {"options": {"l": [{"a": 1}, {"a": 1, "a": 2}]}}}}`, `key "transports.udp.options.l.a" given twice`},
		"null":                      {`{"mode": "tunnel", "log_level": null, "transports": {"udp": {}}}`, `key "log_level": null`},
		"nested null":               {`{"mode": "tunnel", "relay": null, "transports": {"udp": {}}}`, `key "relay": null`},
		"null option":               {`{"mode": "tunnel", "transports": {"reality": {"options": {"connect_timeout": null}}}}`, `key "transports.reality.options.connect_timeout": null`},
		"null in a list":            {`{"mode": "tunnel", "dns": {"upstream": [null]}, "transports": {"udp": {}}}`, `key "dns.upstream": null in a list`},
		"wrong type: enum":          {`{"mode": 1, "transports": {"udp": {}}}`, `key "mode": want a string, not 1`},
		"wrong type: bool":          {`{"mode": "tunnel", "dns": {"enabled": "yes"}, "transports": {"udp": {}}}`, `key "dns.enabled": want true or false, not "yes"`},
		"wrong type: duration":      {`{"mode": "tunnel", "transports": {"reality": {"redial": {"min_wait": 120}}}}`, `key "transports.reality.redial.min_wait": want a string, not 120`},
		"wrong type: number":        {`{"mode": "tunnel", "transports": {"reality": {"redial": {"max_attempts_h": "4"}}}}`, `key "transports.reality.redial.max_attempts_h": want a whole number`},
		"wrong type: list":          {`{"mode": "tunnel", "dns": {"upstream": "192.0.2.53"}, "transports": {"udp": {}}}`, `key "dns.upstream": want a list`},
		"wrong type: section":       {`{"mode": "tunnel", "dns": "on", "transports": {"udp": {}}}`, `key "dns": want a JSON object`},
		"wrong type: redial":        {`{"mode": "tunnel", "transports": {"reality": {"redial": "on"}}}`, `key "transports.reality.redial": want "off" or an object`},
		"wrong type: options":       {`{"mode": "tunnel", "transports": {"reality": {"options": []}}}`, `key "transports.reality.options": want an object`},
		"a mode and an isolation":   {`{"mode": "tunnel", "isolation": "container", "transports": {"udp": {}}}`, `key "mode": not with "isolation"`},
		"closed off, defaults":      {`{"isolation": "container", "defaults": {}, "transports": {"udp": {}}}`, `key "defaults": not with "isolation"`},
		"closed off, after a crash": {`{"isolation": "container", "fail_closed_after_crash": true, "transports": {"udp": {}}}`, `key "fail_closed_after_crash": not with "isolation"`},
		"a mode of earlier builds":  {`{"mode": "device", "transports": {"udp": {}}}`, `key "mode": "device": want tunnel, lan`},
		"bad isolation":             {`{"isolation": "jail", "transports": {"udp": {}}}`, `key "isolation": "jail": want supervisor, container`},
		"no mode":                   {`{"transports": {"udp": {}}}`, `key "mode": required`},
		"bad mode":                  {`{"mode": "network", "transports": {"udp": {}}}`, `key "mode": "network": want tunnel, lan`},
		"out of bounds":             {`{"mode": "tunnel", "transports": {"reality": {"redial": {"min_wait": "5s"}}}}`, `key "transports.reality.redial.min_wait": "5s": want a duration from 10s to 1h0m0s`},
		"attempts out of bounds":    {`{"mode": "tunnel", "transports": {"reality": {"redial": {"max_attempts_h": 61}}}}`, `key "transports.reality.redial.max_attempts_h": "61": want a whole number from 1 to 60`},
		"interface":                 {`{"mode": "tunnel", "interface_name": "a/b", "transports": {"udp": {}}}`, `key "interface_name": interface name "a/b"`},
		"egress interface":          {`{"isolation": "container", "egress": {"interface": "a/b"}, "transports": {"udp": {}}}`, `key "egress.interface": interface name "a/b"`},
		"prefix":                    {`{"isolation": "container", "egress": {"private_prefixes": ["10.0.0.1"]}, "transports": {"udp": {}}}`, `key "egress.private_prefixes"`},
		"rule":                      {`{"mode": "tunnel", "defaults": {"routing_rules": ["anything"]}, "transports": {"udp": {}}}`, `key "defaults.routing_rules"`},
		"more after the object":     {`{"mode": "tunnel", "transports": {"udp": {}}} {}`, "more after the object"},
	} {
		_, err := resolve(t, tc.file)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// What config.json can't start with: no transport listed, a mode beside an
// isolation, a member's DNS upstream on a node that runs closed off.
func TestConfigStartRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		args []string
		want string
	}{
		"no transports":                     {`{"mode": "tunnel"}`, nil, `key "transports": no transport listed`},
		"an empty transports":               {`{"mode": "tunnel", "transports": {}}`, nil, `key "transports": no transport listed`},
		"the list flag empties it":          {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-transports", ""}, `key "transports": no transport listed`},
		"a member's upstream, closed off":   {`{"isolation": "container", "dns": {"upstream": ["192.0.2.53"]}, "relay": {}, "transports": {"udp": {}}}`, nil, `key "dns.upstream": not with "isolation"`},
		"an isolation by flag, file's mode": {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-isolation", "supervisor"}, `key "mode": not with "isolation"`},
		"a mode by flag, file's isolation":  {`{"isolation": "container", "relay": {}, "transports": {"udp": {}}}`, []string{"-mode", "tunnel"}, `key "mode": not with "isolation"`},
	} {
		_, err := resolve(t, tc.file, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// The kill switch is fine in tunnel mode, a switch or a transport
	// by its list flag only.
	for _, ok := range []struct {
		file string
		args []string
	}{
		{`{"mode": "tunnel", "defaults": {"kill_switch": true}, "transports": {"udp": {}}}`, nil},
		{`{"isolation": "container", "transports": {"udp": {}}}`, []string{"-allow", "relay"}},
		{`{"mode": "lan", "transports": {"udp": {}}}`, []string{"-allow", "ingress,relay"}},
		{`{"isolation": "supervisor", "transports": {"udp": {}}}`, nil},
		{`{"mode": "tunnel"}`, []string{"-transports", "reality"}},
	} {
		if _, err := resolve(t, ok.file, ok.args...); err != nil {
			t.Errorf("%s %v: %v", ok.file, ok.args, err)
		}
	}
}

// Only the list flags grant: a flag under a transport or a switch that
// neither the file nor its list flag lists is refused, the same flag with
// the entry listed taken; a list flag replaces the file's list.
func TestOnlyTheListFlagsGrant(t *testing.T) {
	const device = `{"mode": "tunnel", "transports": {"reality": {}}}`
	const server = `{"isolation": "container", "relay": {}, "transports": {"reality": {}}}`
	for name, tc := range map[string]struct {
		file string
		args []string
		want string // "" for accepted
	}{
		"an unlisted transport's options":     {device, []string{"-transports.udp.options", `{"max_send_mtu": 1400}`}, "flag -transports.udp.options: transports.udp isn't listed"},
		"listed by the file":                  {`{"mode": "tunnel", "transports": {"reality": {}, "udp": {}}}`, []string{"-transports.udp.options", `{"max_send_mtu": 1400}`}, ""},
		"listed by the flag":                  {device, []string{"-transports", "reality,udp", "-transports.udp.options", `{"max_send_mtu": 1400}`}, ""},
		"delisted by the flag":                {device, []string{"-transports", "udp", "-transports.reality.redial", "off"}, "transports.reality isn't listed"},
		"an unknown entry in the list":        {device, []string{"-transports", "reality,tls"}, `flag -transports: "tls": want any of p2p, reality, udp`},
		"an unlisted switch's key":            {server, []string{"-egress.private-prefixes", "10.0.0.0/8"}, "flag -egress.private-prefixes: egress isn't listed"},
		"a switch listed by the flag":         {server, []string{"-allow", "relay,egress", "-egress.private-prefixes", "10.0.0.0/8"}, ""},
		"a switch listed by the file":         {`{"isolation": "container", "egress": {}, "transports": {"reality": {}}}`, []string{"-egress.dns-upstream", "192.0.2.53"}, ""},
		"an unknown switch":                   {server, []string{"-allow", "exit"}, `flag -allow: "exit": want any of ingress, relay, egress`},
		"off and a limit":                     {device, []string{"-transports.reality.redial", "off", "-transports.reality.redial.min-wait", "1m"}, "off, with -transports.reality.redial.min-wait"},
		"a redial that is neither off nor on": {device, []string{"-transports.reality.redial", "maybe"}, `"maybe": want off or on`},
		"a bad value by flag":                 {device, []string{"-log-level", "hot"}, `flag -log-level: "hot": want debug, info, warn, error`},
	} {
		_, err := resolve(t, tc.file, tc.args...)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// The flag's list replaces the file's: reality's settings go with it.
	cfg := mustResolve(t, `{"mode": "tunnel", "transports": {"reality": {"redial": "off"}}}`, "-transports", "udp")
	if _, ok := cfg.TransportOptions["reality"]; ok || cfg.LossRedial["reality"].Off {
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
		"an option too big":   {`{"mode": "tunnel", "transports": {"udp": {"options": {"max_send_mtu": 1e999}}}}`, nil, `key "transports.udp.options.max_send_mtu"`},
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

// Each transport a config.json can list hands its options object to the
// transport the node builds: a key it doesn't know is refused by it.
func TestEveryListedTransportGetsItsOptions(t *testing.T) {
	for _, e := range grantEntries() {
		if e.flag != "transports" {
			continue
		}
		file := func(options string) string {
			return fmt.Sprintf(`{"mode": "tunnel", "transports": {%q: {"options": %s}}}`, e.name, options)
		}
		if got := mustResolve(t, file("{}")).TransportOptions; len(got) != 1 || string(got[e.name]) != "{}" {
			t.Errorf("%s listed: options %q", e.name, got)
		}
		if _, err := resolve(t, file(`{"no_such": 1}`)); err == nil || !strings.Contains(err.Error(), `key "`+e.path+`.options.no_such": unknown option`) {
			t.Errorf("%s: an unknown option: %v", e.name, err)
		}
	}
}

// `up` reads its config.json, under its flags; without
// one it is refused, whatever the flags, with what to run. With -no-config,
// refused beside a file, good or bad, it is a tunnel device with every
// transport at the defaults, its flags over them; one that runs closed
// off also has to be given its transports.
func TestSettingsOfAConfigPath(t *testing.T) {
	const file = `{"isolation": "container", "log_level": "warn", "relay": {}, "transports": {"udp": {}}}`
	for name, tc := range map[string]struct {
		file string // "": none, and -no-config
		args []string
		want func(Config) bool
		err  string
	}{
		"the file": {file, nil, func(c Config) bool {
			return c.ClosedOff() && c.LogLevel == "warn" && len(c.TransportOptions) == 1
		}, ""},
		"a flag over the file": {file, []string{"-log-level", "debug"}, func(c Config) bool {
			return c.ClosedOff() && c.LogLevel == "debug"
		}, ""},
		"a file refused": {`{"mode": "tunnel"}`, nil, nil, "config.json: key \"transports\": no transport listed"},
		"-no-config": {"", nil, func(c Config) bool {
			return !c.ClosedOff() && reflect.DeepEqual(c.Defaults, domain.Choices{Mode: new(domain.ModeTunnel)}) && c.FailClosedAfterCrash && c.DNS &&
				c.LogLevel == "info" && len(c.TransportOptions) == 3 && c.LossRedial["reality"] == path.LossRedial{MinWait: 2 * time.Minute, MaxPerHour: 4}
		}, ""},
		"-no-config, flags": {"", []string{"-mode", "lan", "-transports", "reality", "-log-level", "warn"}, func(c Config) bool {
			return !c.ClosedOff() && *c.Defaults.Mode == domain.ModeLAN && len(c.TransportOptions) == 1 && c.LogLevel == "warn"
		}, ""},
		"-no-config, closed off": {"", []string{"-isolation", "container", "-transports", "udp", "-allow", "relay"}, func(c Config) bool {
			return c.ClosedOff() && c.Isolation == supervisor.IsolationContainer && len(c.TransportOptions) == 1
		}, ""},
		"-no-config, closed off without its transports": {"", []string{"-isolation", "container", "-allow", "relay"}, nil, "no transport listed"},
		"-no-config, a mode of earlier builds":          {"", []string{"-mode", "server"}, nil, `flag -mode: "server": want tunnel, lan`},
		"-no-config, a mode and an isolation":           {"", []string{"-mode", "lan", "-isolation", "container", "-transports", "udp"}, nil, `not with "isolation"`},
	} {
		var data []byte
		if tc.file != "" {
			data = []byte(tc.file)
		}
		path := located(configDir(t, data)).ConfigPath
		t.Setenv("THINKPOL_LOG_LEVEL", "error")
		cfg := DefaultConfig()
		cfg.ConfigPath, cfg.NoConfig = path, tc.file == ""
		from := "-no-config"
		if tc.file != "" {
			from = path
		}
		err := ApplySettings(&cfg, configFlags(t, tc.args...))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), from) || !errors.As(err, new(*ConfigError)) {
				t.Errorf("%s: %v, want a ConfigError naming %s and %q", name, err, from, tc.err)
			}
			continue
		}
		if err != nil || !tc.want(cfg) {
			t.Errorf("%s: %v, %+v", name, err, cfg)
		}
	}
	at := func(file []byte) string { return located(configDir(t, file)).ConfigPath }
	none, good, bad := at(nil), at([]byte(deviceSample)), at([]byte("{"))
	for name, tc := range map[string]struct {
		cfg  Config
		args []string
		want string
	}{
		"no file":                      {Config{ConfigPath: none}, nil, "no " + none + ": write one with `thinkpol config init -config " + none + " -mode tunnel|lan`, with -isolation supervisor|container in place of -mode on a node that only serves, or run on the built-in defaults with `thinkpol up -config " + none + " -no-config`"},
		"no file, every flag":          {Config{ConfigPath: none}, []string{"-mode", "tunnel", "-transports", "udp"}, "thinkpol config init"},
		"-no-config beside a file":     {Config{ConfigPath: good, NoConfig: true}, nil, good + " exists"},
		"-no-config beside a bad file": {Config{ConfigPath: bad, NoConfig: true}, nil, bad + " exists"},
	} {
		if err := ApplySettings(&tc.cfg, configFlags(t, tc.args...)); !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a ConfigError with %q", name, err, tc.want)
		}
	}
	// The service's path goes without saying.
	if got, want := (noConfigError{DefaultConfigPath}).Error(), "`thinkpol config init -mode tunnel|lan`, with -isolation supervisor|container in place of -mode on a node that only serves, or run on the built-in defaults with `thinkpol up -no-config`"; !strings.Contains(got, want) {
		t.Errorf("no file at the default path: %q, want %q", got, want)
	}
}

// The keys that act carry into the settings the node runs with when set
// to other values than their defaults, each into its own field.
func TestTheActingKeysCarryOver(t *testing.T) {
	dev := mustResolve(t, `{
  "mode": "tunnel",
  "interface_name": "tp9",
  "log_level": "debug",
  "dns": { "enabled": false },
   "fail_closed_after_crash": false, "defaults": { "connect_on_boot": true, "split_tunnel": "off", "routing_rules": ["cidr:192.0.2.0/24 -> direct"], "kill_switch": true, "allow_local_network": true } ,
  "transports": { "udp": {} }
}`)
	if dev.Interface != "tp9" || dev.LogLevel != "debug" || dev.DNS || dev.FailClosedAfterCrash || !reflect.DeepEqual(dev.Defaults, domain.Choices{
		ConnectOnBoot: new(true), SplitTunnel: new(rules.SplitTunnelOff), AddressRules: new(parsedRules(t, "cidr:192.0.2.0/24 -> direct")), KillSwitch: new(true), AllowLocalNetwork: new(true), Mode: new(domain.ModeTunnel)}) {
		t.Errorf("device: %+v", dev)
	}
	def := mustResolve(t, `{"mode": "tunnel", "transports": {"udp": {}}}`)
	if def.Interface != "" || def.LogLevel != "info" || !def.DNS || !def.FailClosedAfterCrash || !reflect.DeepEqual(def.Defaults, domain.Choices{Mode: new(domain.ModeTunnel)}) {
		t.Errorf("device defaults: %+v", def)
	}
	srv := mustResolve(t, `{
  "isolation": "supervisor",  "egress": { "private_prefixes": ["10.0.0.0/8", "fd00::/8"], "dns_upstream": ["192.0.2.53", "192.0.2.54:5353"], "interface": "exit0" } ,
  "transports": { "udp": {} }
}`)
	if !srv.ClosedOff() || srv.Isolation != supervisor.IsolationSupervisor || text(srv.EgressAllowed) != "10.0.0.0/8,fd00::/8" || text(srv.DNSUpstreams) != "192.0.2.53:53,192.0.2.54:5353" || srv.EgressInterface != "exit0" {
		t.Errorf("server: %+v", srv)
	}
}

// What the transports and the config check against each other's
// constants is the same bound: udp's smallest max_send_mtu is the
// overlay's smallest link MTU, and reality's connect bound stays under the
// path layer's whole dial, which reality can't import.
func TestTheTransportsBoundsAreTheirUsers(t *testing.T) {
	if udp.MinSendMTU != dataplane.MinLinkMTU {
		t.Errorf("udp's smallest max_send_mtu %d, the overlay's smallest link MTU %d", udp.MinSendMTU, dataplane.MinLinkMTU)
	}
	r := reality.New(reality.Options{})
	under := fmt.Sprintf(`{"connect_timeout": %q}`, path.DefaultDialTimeout-time.Millisecond)
	at := fmt.Sprintf(`{"connect_timeout": %q}`, path.DefaultDialTimeout)
	if err := r.Configure(json.RawMessage(under)); err != nil {
		t.Errorf("a connect bound just under the dial's %v: %v", path.DefaultDialTimeout, err)
	}
	if err := r.Configure(json.RawMessage(at)); err == nil {
		t.Errorf("a connect bound of the dial's whole %v taken", path.DefaultDialTimeout)
	}
}
