//go:build (!linux && !darwin && !windows) || android

package agent

import (
	"bytes"
	"errors"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

// On a host without a data plane, a node with a valid state refuses to run
// before it creates or configures anything.
func TestRunRefusesAnUnsupportedHost(t *testing.T) {
	s := newTestSpace(t)
	var out bytes.Buffer
	logs, err := NewLogs("info", &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []NodeKeys{s.a, s.b} {
		cfg := testConfig(s.nodeDir(t, k, 1))
		if k == s.a {
			cfg.Isolation = supervisor.IsolationContainer
		}
		n, err := Prepare(cfg, logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := n.Adapters(nil); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("closed off %v: got %v, want ErrUnsupported", n.closedOff(), err)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("it started: %s", out.String())
	}
}
