package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// The samples of docs/design/configuration.md "config.json".
const (
	deviceSampleConfig = `{
  "mode": "tunnel",
  "log_level": "info",
  "dns": { "enabled": true, "upstream": ["192.0.2.53"] },
  "device": {
    "fail_closed_after_crash": true,
    "defaults": { "kill_switch": true, "split_tunnel": "domestic-direct" }
  },
  "links": { "failover": "dial" },
  "transports": {
    "reality": {
      "redial": { "min_wait": "2m", "max_attempts_h": 4 },
      "options": { "connect_timeout": "2s" }
    },
    "udp": {}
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
	path := configPath(state)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// What up can't start with in its config.json and flags exits EX_CONFIG
// (78) from up and from config check alike, in the same words, naming the
// file and the key, or the flag.
func TestUpAndConfigCheckRefuseTheSame(t *testing.T) {
	state, _ := m0Node(t, "device-a")
	file := configPath(state)
	const good = `{"mode": "tunnel", "transports": {"udp": {}}}`
	for name, tc := range map[string]struct {
		file string // "": none
		args []string
		want []string
	}{
		"no file":                  {"", nil, []string{"no " + file, "thinkpol config init", "-no-config"}},
		"-no-config beside a file": {good, []string{"-no-config"}, []string{file, "-no-config"}},
		"no mode":                  {`{"transports": {"udp": {}}}`, nil, []string{file, `key "mode"`}},
		"an unknown key":           {`{"mode": "tunnel", "dns": {"enable": true}, "transports": {"udp": {}}}`, nil, []string{file, `unknown key "dns.enable"`}},
		"a key twice":              {`{"mode": "tunnel", "mode": "tunnel", "transports": {"udp": {}}}`, nil, []string{file, `"mode"`}},
		"a null":                   {`{"mode": "tunnel", "log_level": null, "transports": {"udp": {}}}`, nil, []string{file, `"log_level"`}},
		"a wrong type":             {`{"mode": "tunnel", "log_level": 1, "transports": {"udp": {}}}`, nil, []string{file, `"log_level"`}},
		"an empty file":            {" ", nil, []string{file, "empty"}},
		"the other mode's section": {`{"mode": "tunnel", "server": {}, "transports": {"udp": {}}}`, nil, []string{file, `"server"`}},
		"no transport":             {`{"mode": "tunnel"}`, nil, []string{file, "no transport listed"}},
		"a server with no role":    {`{"mode": "server", "transports": {"udp": {}}}`, nil, []string{file, "no role listed"}},
		"network's kill switch":    {`{"mode": "network", "device": {"defaults": {"kill_switch": true}}, "transports": {"udp": {}}}`, nil, []string{file, `"device.defaults.kill_switch"`}},
		"a transport's option":     {`{"mode": "tunnel", "transports": {"udp": {"options": {"mtu": 1}}}}`, nil, []string{file, "transports.udp.options.mtu"}},
		"an unlisted entry's flag": {good, []string{"-transports.reality.redial", "off"}, []string{file, "transports.reality isn't listed"}},
		"a bad flag":               {good, []string{"-log-level", "loud"}, []string{file, `flag -log-level: "loud"`}},
		"how it is run":            {good, []string{"-api-socket", "api.sock"}, []string{"want an absolute path"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if tc.file != "" {
				writeConfigFile(t, state, tc.file)
			}
			var said []string
			for _, cmd := range []string{"config check", "up"} {
				code, stdout, stderr := runCLI(t, append(append(strings.Fields(cmd), at(state)...), tc.args...)...)
				for _, want := range tc.want {
					if code != exitConfig || stdout != "" || !strings.Contains(stderr, want) {
						t.Errorf("%s: exit %d, stdout %q, stderr %q, want %q", cmd, code, stdout, stderr, want)
					}
				}
				said = append(said, strings.TrimPrefix(stderr, "thinkpol "+cmd+": "))
			}
			if said[0] != said[1] {
				t.Errorf("config check says %q, up %q", said[0], said[1])
			}
		})
	}
}

// fakeSupported has config check take the OS's word from supported.
func fakeSupported(t *testing.T, supported func(agent.Mode, routetable.RouteScope) error) {
	real := supportedMode
	t.Cleanup(func() { supportedMode = real })
	supportedMode = supported
}

func everyMode(agent.Mode, routetable.RouteScope) error { return nil }

// A mode this OS can't run, a server on macOS say, is refused (78).
func TestConfigCheckRefusesAModeTheOSCannotRun(t *testing.T) {
	fakeSupported(t, func(m agent.Mode, _ routetable.RouteScope) error {
		if m == agent.ModeServer {
			return errors.New("not on this OS")
		}
		return nil
	})
	state := trusteddirtest.TempDir(t)
	writeConfigFile(t, state, `{"mode": "server", "server": {"isolation": "supervisor", "relay": {}}, "transports": {"udp": {}}}`)
	if code, stdout, stderr := runCLI(t, "config", "check", "-config", configPath(state)); code != exitConfig || stdout != "" || !strings.Contains(stderr, "not on this OS") {
		t.Errorf("a server: exit %d, %q, %q", code, stdout, stderr)
	}
	writeConfigFile(t, state, `{"mode": "tunnel", "transports": {"udp": {}}}`)
	if code, stdout, stderr := runCLI(t, "config", "check", "-config", configPath(state)); code != exitOK {
		t.Errorf("a device: exit %d, %q, %q", code, stdout, stderr)
	}
}

// A server to be isolated by its container, said or by default, is refused
// (78) where there is no container, where up refuses it too, and taken in
// one; what isn't isolated by one is taken without asking.
func TestConfigCheckRefusesAContainersServerOnAHost(t *testing.T) {
	fakeSupported(t, everyMode)
	real := checkConfined
	t.Cleanup(func() { checkConfined = real })
	state := trusteddirtest.TempDir(t)
	const server = `{"mode": "server", "server": {%s"relay": {}}, "transports": {"udp": {}}}`
	onlyInAContainer := map[string]string{
		"by default": fmt.Sprintf(server, ""),
		"said":       fmt.Sprintf(server, `"isolation": "container", `),
	}
	anywhere := map[string]string{
		"supervisor": fmt.Sprintf(server, `"isolation": "supervisor", `),
		"a device":   `{"mode": "tunnel", "transports": {"udp": {}}}`,
	}
	check := func(config string) (int, string, string) {
		writeConfigFile(t, state, config)
		return runCLI(t, "config", "check", "-config", configPath(state))
	}
	checkConfined = func() error { return errors.New("this is a host") }
	for name, config := range onlyInAContainer {
		if code, stdout, stderr := check(config); code != exitConfig || stdout != "" || !strings.Contains(stderr, `"server.isolation": this is a host`) {
			t.Errorf("%s, on a host: exit %d, %q, %q", name, code, stdout, stderr)
		}
	}
	for name, config := range anywhere {
		if code, stdout, stderr := check(config); code != exitOK || stdout != "ok\n" {
			t.Errorf("%s, on a host: exit %d, %q, %q", name, code, stdout, stderr)
		}
	}
	checkConfined = func() error { return nil }
	for name, config := range onlyInAContainer {
		if code, stdout, stderr := check(config); code != exitOK || stdout != "ok\n" {
			t.Errorf("%s, in a container: exit %d, %q, %q", name, code, stdout, stderr)
		}
	}
}

// What config init writes in each mode config check takes, and it writes
// none over it.
func TestConfigCheckTakesWhatConfigInitWrites(t *testing.T) {
	fakeSupported(t, everyMode)
	for mode, args := range map[string][]string{
		"tunnel":  nil,
		"network": nil,
		"server":  {"-roles", "ingress,relay,egress", "-transports", "reality,udp", "-isolation", "supervisor"},
	} {
		t.Run(mode, func(t *testing.T) {
			state := trusteddirtest.TempDir(t)
			file := configPath(state)
			initArgs := append([]string{"config", "init", "-config", file, "-mode", mode}, args...)
			if out := mustRunCLI(t, initArgs...); out != "wrote "+file+"\n" {
				t.Errorf("init says %q", out)
			}
			if out := mustRunCLI(t, "config", "check", "-config", configPath(state)); out != "ok\n" {
				t.Errorf("check says %q", out)
			}
			before := readTestFile(t, file)
			if code, _, stderr := runCLI(t, initArgs...); code != exitFailure || !strings.Contains(stderr, file) || !strings.Contains(stderr, "never overwritten") {
				t.Errorf("init again: exit %d, %q", code, stderr)
			}
			if after := readTestFile(t, file); string(after) != string(before) {
				t.Errorf("init again left\n%s", after)
			}
		})
	}
}
