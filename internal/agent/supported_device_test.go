//go:build darwin || windows

package agent

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

// On macOS and Windows a node that runs closed off refuses before it creates or
// configures anything. Adapters only builds what runs the node: nothing is
// started here.
func TestNoNodeRunsClosedOffHere(t *testing.T) {
	s := newTestSpace(t)
	var out bytes.Buffer
	logs, err := NewLogs("info", &out)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[bool]bool{}
	for _, k := range []NodeKeys{s.a, s.b} {
		cfg := testConfig(s.nodeDir(t, k, 1))
		if k == s.a {
			cfg.Isolation = supervisor.IsolationContainer
		}
		n, err := Prepare(cfg, logs, testPlatform())
		if err != nil {
			t.Fatal(err)
		}
		seen[n.closedOff()] = true
		_, err = n.Adapters(nil)
		if n.closedOff() && (!errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "mode tunnel or lan")) {
			t.Errorf("closed off: %v, want ErrUnsupported naming the modes", err)
		}
		if !n.closedOff() && err != nil {
			t.Errorf("with a mode: %v", err)
		}
	}
	if !seen[true] || !seen[false] {
		t.Fatalf("tried: %v", seen)
	}
	if out.Len() != 0 {
		t.Fatalf("it started: %s", out.String())
	}
}
