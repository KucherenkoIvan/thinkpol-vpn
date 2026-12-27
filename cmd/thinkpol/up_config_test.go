package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// The samples of docs/design/configuration.md "config.json".
const (
	deviceSampleConfig = `{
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
	serverSampleConfig = `{
  "isolation": "container", 
    "relay": {},
    "egress": { "private_prefixes": [], "dns_upstream": ["192.0.2.53"] }
  ,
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
		"a mode and an isolation":  {`{"mode": "tunnel", "isolation": "container", "transports": {"udp": {}}}`, nil, []string{file, `"isolation"`}},
		"no transport":             {`{"mode": "tunnel"}`, nil, []string{file, "no transport listed"}},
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

// fakeSupported has config check take the OS's word from fake.
func fakeSupported(t *testing.T, fake func(closedOff bool) error) {
	real := supported
	t.Cleanup(func() { supported = real })
	supported = fake
}

func anyNode(bool) error { return nil }

// A node this OS can't run, one closed off on macOS say, is refused (78).
func TestConfigCheckRefusesWhatTheOSCannotRun(t *testing.T) {
	fakeSupported(t, func(closedOff bool) error {
		if closedOff {
			return errors.New("not on this OS")
		}
		return nil
	})
	state := trusteddirtest.TempDir(t)
	writeConfigFile(t, state, `{"isolation": "supervisor", "relay": {}, "transports": {"udp": {}}}`)
	if code, stdout, stderr := runCLI(t, "config", "check", "-config", configPath(state)); code != exitConfig || stdout != "" || !strings.Contains(stderr, "not on this OS") {
		t.Errorf("a server: exit %d, %q, %q", code, stdout, stderr)
	}
	writeConfigFile(t, state, `{"mode": "tunnel", "transports": {"udp": {}}}`)
	if code, stdout, stderr := runCLI(t, "config", "check", "-config", configPath(state)); code != exitOK {
		t.Errorf("a device: exit %d, %q, %q", code, stdout, stderr)
	}
}

// A node to be isolated by its container is refused
// (78) where there is no container, where up refuses it too, and taken in
// one; what isn't isolated by one is taken without asking.
func TestConfigCheckRefusesAContainersNodeOnAHost(t *testing.T) {
	fakeSupported(t, anyNode)
	real := checkConfined
	t.Cleanup(func() { checkConfined = real })
	state := trusteddirtest.TempDir(t)
	const inContainer = `{"isolation": "container", "relay": {}, "transports": {"udp": {}}}`
	anywhere := map[string]string{
		"supervisor": `{"isolation": "supervisor", "relay": {}, "transports": {"udp": {}}}`,
		"a device":   `{"mode": "tunnel", "transports": {"udp": {}}}`,
	}
	check := func(config string) (int, string, string) {
		writeConfigFile(t, state, config)
		return runCLI(t, "config", "check", "-config", configPath(state))
	}
	checkConfined = func() error { return errors.New("this is a host") }
	if code, stdout, stderr := check(inContainer); code != exitConfig || stdout != "" || !strings.Contains(stderr, `"isolation": this is a host`) {
		t.Errorf("on a host: exit %d, %q, %q", code, stdout, stderr)
	}
	for name, config := range anywhere {
		if code, stdout, stderr := check(config); code != exitOK || stdout != "ok\n" {
			t.Errorf("%s, on a host: exit %d, %q, %q", name, code, stdout, stderr)
		}
	}
	checkConfined = func() error { return nil }
	if code, stdout, stderr := check(inContainer); code != exitOK || stdout != "ok\n" {
		t.Errorf("in a container: exit %d, %q, %q", code, stdout, stderr)
	}
}

// What config init writes config check takes, and it writes
// none over it.
func TestConfigCheckTakesWhatConfigInitWrites(t *testing.T) {
	fakeSupported(t, anyNode)
	for name, args := range map[string][]string{
		"tunnel":     {"-mode", "tunnel"},
		"lan":        {"-mode", "lan", "-allow", "ingress"},
		"closed off": {"-isolation", "supervisor", "-allow", "ingress,relay,egress", "-transports", "reality,udp"},
	} {
		t.Run(name, func(t *testing.T) {
			state := trusteddirtest.TempDir(t)
			file := configPath(state)
			initArgs := append([]string{"config", "init", "-config", file}, args...)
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
