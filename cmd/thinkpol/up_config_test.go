package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

// The samples of docs/design/config-revision.md "config.json".
const (
	deviceSampleConfig = `{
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
	serverSampleConfig = `{
  "mode": "server",
  "server": {
    "isolation": "container",
    "relay": {},
    "egress": { "private_prefixes": [], "dns_upstream": ["192.0.2.53"] }
  },
  "transports": { "reality": {} }
}`
)

func writeConfigFile(t *testing.T, state, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(state, agent.ConfigFile), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The note's samples, in the state directory, prepare a node in the
// mode they name.
func TestUpStartsFromTheNotesSamples(t *testing.T) {
	for _, tc := range []struct {
		name, node, file string
		mode             agent.Mode
	}{
		{"device", "device-a", deviceSampleConfig, agent.ModeDevice},
		{"server", "server-1", serverSampleConfig, agent.ModeServer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsetTHINKPOL(t)
			state, _ := m0State(t, tc.node)
			writeConfigFile(t, state, tc.file)
			cfg, err := upConfig(env{}, []string{"-state", state, "-api-socket", ""})
			if err != nil {
				t.Fatal(err)
			}
			n, err := agent.Prepare(cfg, agent.Logs{}, platform())
			if err != nil {
				t.Fatal(err)
			}
			if n.Mode() != tc.mode {
				t.Errorf("runs in %s mode, want %s", n.Mode(), tc.mode)
			}
		})
	}
}

// What config.json can't start with exits EX_CONFIG (78), naming the
// file and the key, or the flag.
func TestUpRefusesABadConfigFile(t *testing.T) {
	unsetTHINKPOL(t)
	state, _ := m0State(t, "device-a")
	for name, tc := range map[string]struct {
		file string
		args []string
		want string
	}{
		"unknown key":                 {`{"mode": "tunnel", "dns": {"enable": true}, "transports": {"udp": {}}}`, nil, `unknown key "dns.enable"`},
		"duplicate key":               {`{"mode": "tunnel", "transports": {"udp": {}, "udp": {}}}`, nil, `key "transports.udp" given twice`},
		"null":                        {`{"mode": "tunnel", "links": {"return_after": null}, "transports": {"udp": {}}}`, nil, `key "links.return_after": null`},
		"wrong type":                  {`{"mode": "tunnel", "transports": {"reality": {"skip_when_degraded": "no"}}}`, nil, `key "transports.reality.skip_when_degraded": want true or false`},
		"empty file":                  {"", nil, "empty"},
		"a section of the other mode": {`{"mode": "tunnel", "server": {"relay": {}}, "transports": {"udp": {}}}`, nil, `key "server": a server's section`},
		"no transports":               {`{"mode": "tunnel"}`, nil, `key "transports": no transport listed`},
		"a server with no role":       {`{"mode": "server", "transports": {"udp": {}}}`, nil, `key "server": a server with no role listed`},
		"kill switch in network mode": {`{"mode": "network", "device": {"defaults": {"kill_switch": true}}, "transports": {"udp": {}}}`, nil, `key "device.defaults.kill_switch"`},
		"a bad option":                {`{"mode": "tunnel", "transports": {"reality": {"options": {"connect_timeout": "1h"}}}}`, nil, `key "transports.reality.options.connect_timeout"`},
		"a bad option by flag": {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-transports.udp.options", `{"max_send_mtu": 1}`},
			`key "transports.udp.options.max_send_mtu"`},
		"an unlisted transport's flag": {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-transports.reality.redial.min-wait", "1m"},
			"flag -transports.reality.redial.min-wait: transports.reality isn't listed"},
		"an unlisted role's flag": {`{"mode": "server", "server": {"relay": {}}, "transports": {"udp": {}}}`, []string{"-server.egress.dns-upstream", "192.0.2.53"},
			"flag -server.egress.dns-upstream: server.egress isn't listed"},
		"a bad value by flag": {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-log-level", "loud"}, `flag -log-level: "loud"`},
	} {
		t.Run(name, func(t *testing.T) {
			writeConfigFile(t, state, tc.file)
			code, _, stderr := runCLI(t, append([]string{"up", "-state", state, "-api-socket", ""}, tc.args...)...)
			if code != exitConfig || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, filepath.Join(state, agent.ConfigFile)) {
				t.Errorf("exit %d, stderr %q", code, stderr)
			}
		})
	}
}

// A sub-key flag of a listed transport or role is taken, of one listed
// by the list flag too; and a flag beats the file, which beats the
// default.
func TestUpTakesConfigFlags(t *testing.T) {
	unsetTHINKPOL(t)
	state, _ := m0State(t, "device-a")
	writeConfigFile(t, state, `{"mode": "tunnel", "log_level": "warn", "dns": {"upstream": ["192.0.2.53"]}, "transports": {"udp": {}}}`)
	base := []string{"-state", state, "-api-socket", ""}
	cfg, err := upConfig(env{}, base)
	if err != nil || cfg.LogLevel != "warn" || cfg.DNSUpstream != "192.0.2.53" || cfg.Mode != agent.ModeDevice || cfg.RouteScope != routetable.RouteScopeAll {
		t.Fatalf("the file's: %+v, %v", cfg, err)
	}
	cfg, err = upConfig(env{}, append(base, "-log-level", "debug", "-dns.upstream", "192.0.2.1,192.0.2.2",
		"-transports", "udp,reality", "-transports.reality.redial.max-attempts-h", "2", "-mode", "network"))
	if err != nil || cfg.LogLevel != "debug" || cfg.DNSUpstream != "192.0.2.1,192.0.2.2" || cfg.RedialMaxPerHour != 2 || cfg.RouteScope != routetable.RouteScopeOverlay {
		t.Fatalf("the flags': %+v, %v", cfg, err)
	}
}

// Without a config.json a node runs as before: node.json, THINKPOL_*
// setting variables and the old setting flags, with -mode device|server
// and -log-level over them. config.json's other flags need the file.
func TestUpWithoutAConfigFileRunsAsBefore(t *testing.T) {
	unsetTHINKPOL(t)
	state, _ := m0State(t, "device-a")
	t.Setenv("THINKPOL_LINK_MTU", "1400")
	t.Setenv("THINKPOL_REDIAL_ON_LOSS", "false")
	t.Setenv("THINKPOL_LOG_LEVEL", "warn")
	if err := os.WriteFile(filepath.Join(state, agent.NodeFile), []byte(`{"routes": "overlay", "log_level": "error"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"-state", state, "-api-socket", ""}
	cfg, err := upConfig(env{}, base)
	if err != nil || cfg.LinkMTU != 1400 || cfg.RedialOnLoss || cfg.RouteScope != routetable.RouteScopeOverlay || cfg.LogLevel != "warn" || cfg.TransportOptions != nil {
		t.Fatalf("%+v, %v", cfg, err)
	}
	cfg, err = upConfig(env{}, append(base, "-mode", "server", "-log-level", "debug", "-link-mtu", "1300", "-routes", "all"))
	if err != nil || cfg.Mode != agent.ModeServer || cfg.LogLevel != "debug" || cfg.LinkMTU != 1300 {
		t.Fatalf("flags: %+v, %v", cfg, err)
	}
	code, _, stderr := runCLI(t, append([]string{"up"}, append(base, "-dns.upstream", "192.0.2.53")...)...)
	if code != exitConfig || !strings.Contains(stderr, "flag -dns.upstream: a config.json key's flag, and the state directory has no config.json") {
		t.Errorf("a config.json flag without the file: exit %d, %s", code, stderr)
	}
	for _, mode := range []string{"tunnel", "network"} {
		code, _, stderr = runCLI(t, append([]string{"up"}, append(base, "-mode", mode)...)...)
		if code != exitConfig || !strings.Contains(stderr, "flag -mode "+mode+": a config.json's mode, and the state directory has no config.json: without one, -mode is device or server") {
			t.Errorf("a config.json mode without the file: exit %d, %s", code, stderr)
		}
	}
}

// With a config.json, the sources that have no place beside it (flag,
// then the file, then the default) are refused, each naming the key to
// use: node.json, a setting variable, an old setting flag. The location
// variables and flags still work.
func TestUpWithAConfigFileRefusesTheOldSources(t *testing.T) {
	const file = `{"mode": "tunnel", "transports": {"udp": {}}}`
	for name, tc := range map[string]struct {
		env      [2]string
		args     []string
		nodeFile bool
		nodeMode os.FileMode
		want     string
	}{
		"node.json beside it": {nodeFile: true, want: "node.json is there too"},
		"a node.json it can't read": {nodeFile: true, nodeMode: 0o644,
			want: agent.NodeFile + ": mode 0644: want 0600"},
		"a setting variable":   {env: [2]string{"THINKPOL_LINK_MTU", "1400"}, want: `THINKPOL_LINK_MTU is set: with a config.json, use its key "transports.udp.options.max_send_mtu", or the flag -transports.udp.options`},
		"the mode's variable":  {env: [2]string{"THINKPOL_MODE", "server"}, want: `THINKPOL_MODE is set: with a config.json, use its key "mode", or the flag -mode`},
		"an old setting flag":  {args: []string{"-redial-min-wait", "5m"}, want: `flag -redial-min-wait: with a config.json, use its key "transports.reality.redial.min_wait", or the flag -transports.reality.redial.min-wait`},
		"an old routes flag":   {args: []string{"-routes", "overlay"}, want: `flag -routes: with a config.json, use its key "mode"`},
		"set empty is set too": {env: [2]string{"THINKPOL_DNS_UPSTREAM", ""}, want: "THINKPOL_DNS_UPSTREAM is set"},
	} {
		t.Run(name, func(t *testing.T) {
			unsetTHINKPOL(t)
			state, _ := m0State(t, "device-a")
			writeConfigFile(t, state, file)
			if tc.nodeFile {
				if err := os.WriteFile(filepath.Join(state, agent.NodeFile), []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.nodeMode != 0 {
					if err := os.Chmod(filepath.Join(state, agent.NodeFile), tc.nodeMode); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.env[0] != "" {
				t.Setenv(tc.env[0], tc.env[1])
			}
			code, _, stderr := runCLI(t, append([]string{"up", "-state", state, "-api-socket", ""}, tc.args...)...)
			if code != exitConfig || !strings.Contains(stderr, tc.want) {
				t.Errorf("exit %d, stderr %q", code, stderr)
			}
		})
	}
	unsetTHINKPOL(t)
	state, _ := m0State(t, "device-a")
	writeConfigFile(t, state, file)
	t.Setenv("THINKPOL_STATE_DIR", state)
	t.Setenv("THINKPOL_MAP_POLL", "1s")
	cfg, err := upConfig(env{}, []string{"-api-socket", "", "-connect=false", "-api-socket", "/run/x/api.sock"})
	if err != nil || cfg.StateDir != state || cfg.MapPoll.String() != "1s" || cfg.Connect {
		t.Errorf("location and run settings: %+v, %v", cfg, err)
	}
}
