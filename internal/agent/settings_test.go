package agent

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/go-kernel/config"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// unsetTHINKPOL hides the developer's exported THINKPOL_ variables from
// the test: t.Setenv restores each one at cleanup.
func unsetTHINKPOL(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "THINKPOL_") {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
}

// settingsDir is a state directory of the right modes holding only file
// (nil: none) as name.
func settingsDir(t *testing.T, name string, file []byte) string {
	t.Helper()
	dir := filepath.Join(trusteddirtest.TempDir(t), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if file != nil {
		writeFile(t, filepath.Join(dir, name), file, 0o600)
	}
	return dir
}

// The node file is JSON, read strictly: anything but one object of known
// keys with values of the right type and range is refused, naming the key
// or the value, as a ConfigError (up's exit 78).
func TestTheNodeFileIsStrictJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string // "-": no file
		want string // the error names this; "": accepted
	}{
		{"no file", "-", ""},
		{"no settings", "{}", ""},
		{"every key", `{"mode": "device", "isolation": "namespaces", "interface": "tp0", "link_mtu": 1400, "log_level": "debug", "map_poll": "2s",
			"dns": false, "dns_upstream": ["192.0.2.53", "[2001:db8::53]:5353"], "egress_allowed": ["10.0.0.0/8"],
			"kill_switch": true, "allow_lan": true, "fail_closed_after_crash": false, "routes": "overlay",
			"redial_on_loss": false, "redial_loss_threshold": 2.5, "redial_min_wait": "5m", "redial_max_per_hour": 2, "connect_timeout": "3s", "notsent_lowat": 65536}`, ""},
		{"the loss rule at its bounds", `{"redial_loss_threshold": 0.5, "redial_min_wait": "10s", "redial_max_per_hour": 60, "connect_timeout": "500ms"}`, ""},
		{"the loss rule at its upper bounds", `{"redial_loss_threshold": 50, "redial_min_wait": "1h", "redial_max_per_hour": 1, "connect_timeout": "5999ms"}`, ""},
		{"a loss threshold too low", `{"redial_loss_threshold": 0.4}`, `key "redial_loss_threshold": redial loss threshold 0.4: want 0.5 to 50`},
		{"a loss threshold too high", `{"redial_loss_threshold": 51}`, `key "redial_loss_threshold": redial loss threshold 51`},
		{"a loss threshold as a string", `{"redial_loss_threshold": "4"}`, `key "redial_loss_threshold": want a number, not string`},
		{"a redial wait too short", `{"redial_min_wait": "9s"}`, `key "redial_min_wait": redial min wait 9s: want 10s to 1h`},
		{"a redial wait past the hour's pause", `{"redial_min_wait": "1h0m1s"}`, `key "redial_min_wait": redial min wait 1h0m1s: want 10s to 1h`},
		{"a redial wait that would overflow", `{"redial_min_wait": "300000h"}`, `key "redial_min_wait": redial min wait 300000h0m0s`},
		{"a redial wait without a unit", `{"redial_min_wait": "120"}`, `key "redial_min_wait": "120": want a duration`},
		{"no redials an hour", `{"redial_max_per_hour": 0}`, `key "redial_max_per_hour": redial max per hour 0: want 1 to 60`},
		{"too many redials an hour", `{"redial_max_per_hour": 61}`, `key "redial_max_per_hour": redial max per hour 61`},
		{"a connect timeout too short", `{"connect_timeout": "499ms"}`, `key "connect_timeout": connect timeout 499ms: want 500ms to under 6s`},
		{"a connect timeout of the dial's own", `{"connect_timeout": "6s"}`, `key "connect_timeout": connect timeout 6s: want 500ms to under 6s`},
		{"a connect timeout past the dial's", `{"connect_timeout": "7s"}`, `key "connect_timeout": connect timeout 7s`},
		{"the kernel's unsent bound", `{"notsent_lowat": 0}`, ""},
		{"the unsent bound at its bounds", `{"notsent_lowat": 4096}`, ""},
		{"the unsent bound at its upper bound", `{"notsent_lowat": 4194304}`, ""},
		{"the unsent bound auto", `{"notsent_lowat": "auto"}`, ""},
		{"an unsent bound too small", `{"notsent_lowat": 4095}`, `key "notsent_lowat": notsent lowat "4095": want auto, 4096 to 4194304 bytes, or 0`},
		{"an unsent bound too large", `{"notsent_lowat": 4194305}`, `key "notsent_lowat": notsent lowat "4194305"`},
		{"a negative unsent bound", `{"notsent_lowat": -1}`, `key "notsent_lowat": notsent lowat "-1"`},
		{"an unsent bound as another string", `{"notsent_lowat": "16k"}`, `key "notsent_lowat": notsent lowat "16k": want "auto" or a whole number of bytes`},
		{"an unsent bound in bytes as a string", `{"notsent_lowat": "16384"}`, `key "notsent_lowat": notsent lowat "16384": want "auto" or a whole number of bytes`},
		{"auto in another case", `{"notsent_lowat": "Auto"}`, `key "notsent_lowat": notsent lowat "Auto": want "auto"`},
		{"an unsent bound with a fraction", `{"notsent_lowat": 16384.5}`, `key "notsent_lowat": notsent lowat 16384.5: want "auto" or a whole number of bytes`},
		{"an unsent bound as a list", `{"notsent_lowat": [16384]}`, `key "notsent_lowat": notsent lowat [16384]: want "auto" or a whole number of bytes`},
		{"redial on loss as a string", `{"redial_on_loss": "no"}`, `key "redial_on_loss": want true or false, not string`},
		{"routes all", `{"routes": "all"}`, ""},
		{"bad routes", `{"routes": "direct"}`, `key "routes": routes "direct": want all or overlay`},
		{"empty routes", `{"routes": ""}`, `key "routes": routes "": want all or overlay`},
		{"empty file", "", "empty: write {}"},
		{"blank file", " \n\t\n", "empty: write {}"},
		{"invalid JSON", `{"mode": }`, "invalid JSON"},
		{"a trailing comma", `{"mode": "device",}`, "invalid JSON"},
		{"cut short", `{"mode": "device"`, "invalid JSON"},
		{"not an object", `["mode"]`, "want a JSON object"},
		{"null", `null`, "want a JSON object"},
		{"two objects", `{} {}`, "more after the object"},
		{"a duplicate key", `{"mode": "device", "link_mtu": 1400, "mode": "server"}`, `key "mode" given twice`},
		{"an unknown key", `{"link_mut": 1400}`, `unknown key "link_mut"`},
		{"a key of another case", `{"Mode": "device"}`, `unknown key "Mode"`},
		{"a number as a string", `{"link_mtu": "1400"}`, `key "link_mtu": want a whole number, not string`},
		{"a fraction", `{"link_mtu": 1400.5}`, `key "link_mtu": want a whole number, not number 1400.5`},
		{"a string as a bool", `{"dns": "on"}`, `key "dns": want true or false, not string`},
		{"a string for a list", `{"dns_upstream": "192.0.2.53"}`, `key "dns_upstream": want a list, not string`},
		{"a number in a list", `{"egress_allowed": [10]}`, `want a string, not number`},
		{"null", `{"link_mtu": null}`, `key "link_mtu": null: leave the key out for the default`},
		{"null in a list", `{"dns_upstream": [null]}`, `key "dns_upstream": null in a list`},
		{"a bad mode", `{"mode": "exit"}`, `key "mode": mode "exit"`},
		{"a bad isolation", `{"isolation": "chroot"}`, `key "isolation": isolation "chroot": want namespaces or container`},
		{"an empty isolation", `{"isolation": ""}`, `key "isolation": isolation "": want namespaces or container`},
		{"a bad interface", `{"interface": "a/b"}`, `key "interface": interface name "a/b"`},
		{"a link MTU too small", `{"link_mtu": 100}`, `key "link_mtu": link MTU 100`},
		{"a bad log level", `{"log_level": "loud"}`, `key "log_level"`},
		{"a bad duration", `{"map_poll": "5"}`, `key "map_poll": "5": want a duration`},
		{"a map poll too short", `{"map_poll": "1ms"}`, `key "map_poll": map poll interval 1ms`},
		{"a bad upstream", `{"dns_upstream": ["resolver.example.net"]}`, `key "dns_upstream": DNS upstream "resolver.example.net"`},
		{"two upstreams in one entry", `{"dns_upstream": ["192.0.2.53,192.0.2.54"]}`, `want one IP or IP:port per entry`},
		{"a bad prefix", `{"egress_allowed": ["10.0.0.0/33"]}`, `key "egress_allowed": egress allowed "10.0.0.0/33"`},
	} {
		var file []byte
		if tc.file != "-" {
			file = []byte(tc.file)
		}
		dir := settingsDir(t, NodeFile, file)
		_, err := ReadNodeFile(dir)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), filepath.Join(dir, NodeFile)) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
		if !errors.As(err, new(*ConfigError)) {
			t.Errorf("%s: %v is no ConfigError", tc.name, err)
		}
	}

	// The byte is encoding/json's, which Go releases count differently: any
	// number will do, a number it must be.
	_, err := ReadNodeFile(settingsDir(t, NodeFile, []byte(`{"mode": }`)))
	if want := regexp.MustCompile(`invalid JSON at byte \d+: `); err == nil || !want.MatchString(err.Error()) {
		t.Errorf("invalid JSON: got %v, want it to match %s", err, want)
	}
}

// The node file is root's alone, 0600: one others can read, or another
// user's, is refused as a ConfigError, saying what to fix.
func TestTheNodeFileIsRootsAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no owners or modes here yet (TP-047)")
	}
	for _, perm := range []os.FileMode{0o644, 0o640, 0o604} {
		dir := settingsDir(t, NodeFile, []byte("{}"))
		path := filepath.Join(dir, NodeFile)
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
		_, err := ReadNodeFile(dir)
		want := fmt.Sprintf("%s: mode %04o: want 0600 (chmod 600 it)", path, perm)
		if err == nil || err.Error() != want || !errors.As(err, new(*ConfigError)) {
			t.Errorf("mode %04o: got %v, want %q", perm, err, want)
		}
	}
	// Chowning needs root: the owner rule is checked on its own.
	for _, tc := range []struct {
		uid, euid int
		want      string
	}{
		{0, 0, ""},
		{1000, 0, "node.json: owned by uid 1000: want root's (chown root it)"},
		{0, 1000, "node.json: owned by uid 0: want uid 1000's"},
		{1000, 1000, ""},
	} {
		err := checkOperatorFileOwnerMode("node.json", tc.uid, tc.euid, 0o600)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || err.Error() != tc.want) {
			t.Errorf("uid %d, agent's %d: got %v, want %q", tc.uid, tc.euid, err, tc.want)
		}
	}
}

// Keys are checked at every depth (TP-183's ceiling and TP-048's toggles
// will nest): exactly, and once per object, each named by its path.
func TestSettingsKeysAreCheckedAtEveryDepth(t *testing.T) {
	type nested struct {
		A *struct {
			B *int `json:"b"`
		} `json:"a"`
		L []struct {
			C int `json:"c"`
		} `json:"l"`
	}
	for file, want := range map[string]string{
		`{"a": {"b": 1}, "l": [{"c": 1}, {"c": 2}]}`: "",
		`{"a": {"b": 1, "b": 2}}`:                    `key "a.b" given twice`,
		`{"a": {"B": 1}}`:                            `unknown key "a.B"`,
		`{"l": [{"c": 1}, {"C": 2}]}`:                `unknown key "l.C"`,
		`{"l": [{"c": 1, "c": 2}]}`:                  `key "l.c" given twice`,
		`{"a": {"b": "1"}}`:                          `key "a.b": want a whole number, not string`,
	} {
		var v nested
		err := decodeSettings([]byte(file), &v)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: got %v, want %q", file, err, want)
		}
	}
}

// A node file others could change is refused like the state directory's
// other files.
func TestANodeFileOthersCanChangeIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("owners and modes are TP-047's on Windows")
	}
	dir := settingsDir(t, NodeFile, []byte(`{}`))
	if err := os.Chmod(filepath.Join(dir, NodeFile), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNodeFile(dir); err == nil || !strings.Contains(err.Error(), "lets others change it") {
		t.Fatalf("got %v", err)
	}
}

// Precedence: a setting given as a flag wins over the environment, which
// wins over the node file, which wins over the default. The settings come
// together as `up` puts them together: LoadConfig, the flags bound over
// it and parsed, then ApplyNodeFile.
func TestNodeSettingsPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		file  string
		env   map[string]string
		args  []string
		check func(Config) bool
	}{
		{"the default", `{}`, nil, nil,
			func(c Config) bool {
				return c.LinkMTU == 0 && c.Mode == ModeDevice && c.DNS && c.MapPoll == 5*time.Second &&
					c.Isolation == supervisor.IsolationNamespaces
			}},
		{"isolation from the file", `{"mode": "server", "isolation": "container"}`, nil, nil,
			func(c Config) bool { return c.Isolation == supervisor.IsolationContainer }},
		{"an isolation flag over the file", `{"mode": "server", "isolation": "container"}`, nil, []string{"-isolation", "namespaces"},
			func(c Config) bool { return c.Isolation == supervisor.IsolationNamespaces }},
		{"the isolation variable over the file", `{"mode": "server"}`, map[string]string{"THINKPOL_ISOLATION": "container"}, nil,
			func(c Config) bool { return c.Isolation == supervisor.IsolationContainer }},
		{"the file over the default", `{"link_mtu": 1400, "mode": "server", "dns": false, "map_poll": "2s"}`, nil, nil,
			func(c Config) bool {
				return c.LinkMTU == 1400 && c.Mode == ModeServer && !c.DNS && c.MapPoll == 2*time.Second
			}},
		{"the environment over the file", `{"link_mtu": 1400, "mode": "server"}`, map[string]string{"THINKPOL_LINK_MTU": "1300", "THINKPOL_MODE": "device"}, nil,
			func(c Config) bool { return c.LinkMTU == 1300 && c.Mode == ModeDevice }},
		{"the environment over the default", `{}`, map[string]string{"THINKPOL_LINK_MTU": "1300"}, nil,
			func(c Config) bool { return c.LinkMTU == 1300 }},
		{"a flag over the environment and the file", `{"link_mtu": 1400}`, map[string]string{"THINKPOL_LINK_MTU": "1300"}, []string{"-link-mtu", "1200"},
			func(c Config) bool { return c.LinkMTU == 1200 }},
		{"a flag over the file", `{"link_mtu": 1400, "mode": "server"}`, nil, []string{"-link-mtu", "1200"},
			func(c Config) bool { return c.LinkMTU == 1200 && c.Mode == ModeServer }},
		{"a mode flag over the file", `{"mode": "server"}`, nil, []string{"-mode", "device"},
			func(c Config) bool { return c.Mode == ModeDevice }},
		{"a flag given its default still wins", `{"dns": false}`, nil, []string{"-dns=true"},
			func(c Config) bool { return c.DNS }},
		{"a variable set empty still wins", `{"dns_upstream": ["192.0.2.53"]}`, map[string]string{"THINKPOL_DNS_UPSTREAM": ""}, nil,
			func(c Config) bool { return c.DNSUpstream == "" }},
		{"lists", `{"dns_upstream": ["192.0.2.53", "192.0.2.54:5353"], "egress_allowed": ["10.0.0.0/8", "2001:db8::/32"]}`, nil, nil,
			func(c Config) bool {
				return c.DNSUpstream == "192.0.2.53,192.0.2.54:5353" && c.EgressAllowed == "10.0.0.0/8,2001:db8::/32"
			}},
		{"routes from the file", `{"routes": "overlay"}`, nil, nil,
			func(c Config) bool { return c.RouteScope == routetable.RouteScopeOverlay }},
		{"routes: the default", `{}`, nil, nil,
			func(c Config) bool { return c.RouteScope == routetable.RouteScopeAll }},
		{"routes: the environment over the file", `{"routes": "overlay"}`, map[string]string{"THINKPOL_ROUTES": "all"}, nil,
			func(c Config) bool { return c.RouteScope == routetable.RouteScopeAll }},
		{"routes: a flag over the environment", `{}`, map[string]string{"THINKPOL_ROUTES": "all"}, []string{"-routes", "overlay"},
			func(c Config) bool { return c.RouteScope == routetable.RouteScopeOverlay }},
		{"a list from the environment", `{"dns_upstream": ["192.0.2.53"]}`, map[string]string{"THINKPOL_DNS_UPSTREAM": "192.0.2.1"}, nil,
			func(c Config) bool { return c.DNSUpstream == "192.0.2.1" }},
		{"the loss rule: the defaults", `{}`, nil, nil,
			func(c Config) bool {
				return c.LossRedial() == path.LossRedial{Threshold: 0.04, MinWait: 2 * time.Minute, MaxPerHour: 4} && c.ConnectTimeout == 2*time.Second
			}},
		{"the loss rule from the file", `{"redial_on_loss": false, "redial_loss_threshold": 2.5, "redial_min_wait": "5m", "redial_max_per_hour": 2, "connect_timeout": "3s"}`, nil, nil,
			func(c Config) bool {
				return c.LossRedial() == path.LossRedial{Off: true, Threshold: 0.025, MinWait: 5 * time.Minute, MaxPerHour: 2} && c.ConnectTimeout == 3*time.Second
			}},
		{"the loss rule: the environment over the file", `{"redial_on_loss": false, "redial_loss_threshold": 2.5, "redial_min_wait": "5m", "redial_max_per_hour": 2, "connect_timeout": "3s"}`,
			map[string]string{"THINKPOL_REDIAL_ON_LOSS": "true", "THINKPOL_REDIAL_LOSS_THRESHOLD": "6", "THINKPOL_REDIAL_MIN_WAIT": "1m", "THINKPOL_REDIAL_MAX_PER_HOUR": "3", "THINKPOL_CONNECT_TIMEOUT": "1s"}, nil,
			func(c Config) bool {
				return c.LossRedial() == path.LossRedial{Threshold: 0.06, MinWait: time.Minute, MaxPerHour: 3} && c.ConnectTimeout == time.Second
			}},
		{"the loss rule: flags over the environment", `{}`,
			map[string]string{"THINKPOL_REDIAL_ON_LOSS": "true", "THINKPOL_REDIAL_LOSS_THRESHOLD": "6", "THINKPOL_REDIAL_MIN_WAIT": "1m", "THINKPOL_REDIAL_MAX_PER_HOUR": "3", "THINKPOL_CONNECT_TIMEOUT": "1s"},
			[]string{"-redial-on-loss=false", "-redial-loss-threshold", "8", "-redial-min-wait", "30s", "-redial-max-per-hour", "1", "-connect-timeout", "4s"},
			func(c Config) bool {
				return c.LossRedial() == path.LossRedial{Off: true, Threshold: 0.08, MinWait: 30 * time.Second, MaxPerHour: 1} && c.ConnectTimeout == 4*time.Second
			}},
		{"the unsent bound: the default", `{}`, nil, nil,
			func(c Config) bool {
				b, auto := c.NotSentLowat.Bound()
				return c.NotSentLowat == NotSentLowatAuto && b == 0 && auto
			}},
		{"the unsent bound from the file", `{"notsent_lowat": 0}`, nil, nil,
			func(c Config) bool { return c.NotSentLowat == "0" && bound(c) == 0 }},
		{"the unsent bound from the file, in bytes", `{"notsent_lowat": 65536}`, nil, nil,
			func(c Config) bool { return bound(c) == 65536 }},
		{"the unsent bound from the file, auto", `{"notsent_lowat": "auto"}`, nil, nil,
			func(c Config) bool { return c.NotSentLowat == NotSentLowatAuto }},
		{"the unsent bound: the environment over the file", `{"notsent_lowat": 0}`, map[string]string{"THINKPOL_NOTSENT_LOWAT": "65536"}, nil,
			func(c Config) bool { return bound(c) == 65536 }},
		{"the unsent bound: auto from the environment over the file", `{"notsent_lowat": 0}`, map[string]string{"THINKPOL_NOTSENT_LOWAT": "auto"}, nil,
			func(c Config) bool { return c.NotSentLowat == NotSentLowatAuto }},
		{"the unsent bound: a flag over the environment", `{}`, map[string]string{"THINKPOL_NOTSENT_LOWAT": "65536"}, []string{"-notsent-lowat", "8192"},
			func(c Config) bool { return bound(c) == 8192 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsetTHINKPOL(t)
			dir := settingsDir(t, NodeFile, []byte(tc.file))
			t.Setenv("THINKPOL_STATE_DIR", dir)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := LoadConfig()
			if err != nil {
				t.Fatal(err)
			}
			ApplyOSDefaults(&cfg)
			fs := flag.NewFlagSet("up", flag.ContinueOnError)
			if err := config.BindFlags(fs, &cfg); err != nil {
				t.Fatal(err)
			}
			cf := BindConfigFlags(fs)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			if err := ApplySettings(&cfg, fs, cf); err != nil {
				t.Fatal(err)
			}
			if !tc.check(cfg) {
				t.Fatalf("got %+v", cfg)
			}
		})
	}
}

// The device file is JSON, read as strictly as the node file, and one that
// can't be read stops the node from starting rather than reading as none.
func TestTheDeviceFileIsStrictJSON(t *testing.T) {
	s := newTestSpace(t)
	for _, tc := range []struct {
		name string
		file string
		want string // "": accepted
	}{
		{"no settings", `{}`, ""},
		{"every key", `{"connect_on_boot": true, "rule_preset": "all-but-domestic", "rules": ["cidr:192.0.2.0/24 -> direct"], "kill_switch": true, "allow_lan": false}`, ""},
		{"empty file", ``, "empty"},
		{"invalid JSON", `{"connect_on_boot": tru}`, "invalid JSON"},
		{"a duplicate key", `{"connect_on_boot": true, "connect_on_boot": false}`, `key "connect_on_boot" given twice`},
		{"an unknown key", `{"kill_swich": true}`, `unknown key "kill_swich"`},
		{"a null toggle", `{"kill_switch": null}`, `key "kill_switch": null`},
		{"on for true", `{"connect_on_boot": "on"}`, `key "connect_on_boot": want true or false, not string`},
		{"a bad preset", `{"rule_preset": "sometimes"}`, `key "rule_preset"`},
		{"a bad rule", `{"rules": ["nonsense"]}`, `key "rules", rule 1`},
		{"null", `{"connect_on_boot": null}`, `key "connect_on_boot": null: leave the key out for the default`},
		{"null in a list", `{"rules": [null]}`, `key "rules": null in a list`},
	} {
		dir := s.stateDir(t, s.b, 1)
		writeFile(t, filepath.Join(dir, DeviceFile), []byte(tc.file), 0o600)
		n, err := Prepare(testConfig(dir), Logs{}, testPlatform())
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), DeviceFile) || !errors.As(err, new(*ConfigError)) {
			t.Errorf("%s: got %v (node %v), want %q", tc.name, err, n != nil, tc.want)
		}
	}
}

// What the service writes, it reads back the same.
func TestTheDeviceFileReadsBackWhatIsWritten(t *testing.T) {
	var l rules.Local
	if err := l.UnmarshalText([]byte("preset everything\ncidr:192.0.2.0/24 -> direct\ndomain:example.net -> block\n")); err != nil {
		t.Fatal(err)
	}
	for _, s := range []DeviceSettings{{}, {ConnectOnBoot: true, Rules: l}} {
		data, err := s.marshal()
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseDeviceSettings(data)
		if err != nil {
			t.Fatalf("%v\n%s", err, data)
		}
		// A person reading the file sees a rule as `status` shows it.
		if len(s.Rules.Rules) > 0 && !bytes.Contains(data, []byte(`"cidr:192.0.2.0/24 -> direct"`)) {
			t.Fatalf("the rule isn't written as is:\n%s", data)
		}
		a, _ := got.Rules.MarshalText()
		b, _ := s.Rules.MarshalText()
		if got.ConnectOnBoot != s.ConnectOnBoot || !bytes.Equal(a, b) {
			t.Fatalf("wrote %+v, read %+v\n%s", s, got, data)
		}
	}
}

// A state directory with rules.local and no device file starts with the
// same preset and own rules; the start writes them into the device file
// (0600) and removes rules.local, and says so. One that holds both (a
// start that stopped between the two) keeps the device file.
func TestRulesLocalIsCarriedOverIntoTheDeviceFile(t *testing.T) {
	s := newTestSpace(t)
	dir := s.stateDir(t, s.b, 1)
	writeFile(t, filepath.Join(dir, LocalRulesFile), []byte("preset everything\ncidr:192.0.2.0/24 -> direct\n"), 0o644)
	var log bytes.Buffer
	logs, err := NewLogs("info", &log)
	if err != nil {
		t.Fatal(err)
	}
	start := func() *Node {
		t.Helper()
		n, err := Prepare(testConfig(dir), logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.Adapters(nil); errors.Is(err, ErrUnsupported) {
			t.Skip(err)
		} else if err != nil {
			t.Fatal(err)
		}
		return n
	}
	n := start()
	if st := n.Status(); st.RulePreset != "everything" || len(n.device.Rules.Rules) != 1 {
		t.Fatalf("started with %q, %+v", st.RulePreset, n.device.Rules)
	}
	if _, err := os.Lstat(filepath.Join(dir, LocalRulesFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rules.local is left: %v", err)
	}
	fi, err := os.Lstat(filepath.Join(dir, DeviceFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the device file: %v %v", fi, err)
	}
	if !strings.Contains(log.String(), "rules.local is removed") {
		t.Fatalf("the log doesn't say so:\n%s", log.String())
	}
	// The next start reads the device file alone.
	n = start()
	if st := n.Status(); st.RulePreset != "everything" || len(n.device.Rules.Rules) != 1 {
		t.Fatalf("restarted with %q, %+v", st.RulePreset, n.device.Rules)
	}
	// Both: rules.local is what a stopped carry-over left, and goes.
	writeFile(t, filepath.Join(dir, LocalRulesFile), []byte("preset space\n"), 0o644)
	n = start()
	if st := n.Status(); st.RulePreset != "everything" {
		t.Fatalf("with both, started with %q", st.RulePreset)
	}
	if _, err := os.Lstat(filepath.Join(dir, LocalRulesFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rules.local is left: %v", err)
	}
	// A server has no rules of its own: nothing is carried over.
	server := s.stateDir(t, s.a, 1)
	writeFile(t, filepath.Join(server, LocalRulesFile), []byte("preset everything\n"), 0o644)
	a, err := Prepare(serverConfig(server), logs, testPlatform())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.carryLocalRules(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(server, DeviceFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a server wrote a device file: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(server, LocalRulesFile)); err != nil {
		t.Fatalf("a server removed rules.local: %v", err)
	}
}

// bound is c's unsent bound in bytes, -1 for auto.
func bound(c Config) int {
	if b, auto := c.NotSentLowat.Bound(); !auto {
		return b
	}
	return -1
}
