package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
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

// What config.json can't start with exits EX_CONFIG (78), naming the
// file and the key, or the flag.
func TestUpRefusesABadConfigFile(t *testing.T) {
	state, _ := m0State(t, "device-a")
	for name, tc := range map[string]struct {
		file string
		args []string
		want string
	}{
		"a key":  {`{"mode": "tunnel", "dns": {"enable": true}, "transports": {"udp": {}}}`, nil, `unknown key "dns.enable"`},
		"a flag": {`{"mode": "tunnel", "transports": {"udp": {}}}`, []string{"-log-level", "loud"}, `flag -log-level: "loud"`},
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
