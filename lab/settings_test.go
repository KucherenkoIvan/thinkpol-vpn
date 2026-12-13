//go:build lab

package lab_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestTheNodeFileSetsUp starts device-a with its settings in the node
// file alone, then with the same key in the environment, then as a flag
// too: each source wins over the next (docs/design/configuration.md
// "Precedence and narrowing"), and `thinkpol status` shows the result.
// The key is link_mtu, which the overlay's MTU follows one for one
// (unset, a udp link assumes 1460).
func TestTheNodeFileSetsUp(t *testing.T) {
	t.Parallel()
	l := tunnelPool.Acquire(t)
	server, dev := l.Node(lab.Server1), l.Node(lab.DeviceA)
	space := newM0Space(t, l.Node(lab.Router), server)
	envelope, _ := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	up := startUp(t, server)
	waitLog(t, up, workerApplied(""))
	s4, _ := space.overlay(1)

	// overlayMTU runs `thinkpol up` on device-a, after env and with args,
	// until it is connected, reads the overlay's MTU from its status, and
	// stops it.
	overlayMTU := func(env []string, args ...string) int {
		t.Helper()
		p := dev.Start(t, upCommand(dev, env, args...)...)
		st := waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), dataPlaneUp)
		ping(t, dev, s4)
		if err := p.Stop(); err != nil {
			t.Fatalf("%v %v exited with %v:\n%s", env, args, err, p.Output())
		}
		return st.DataPlane.MTU
	}

	byDefault := overlayMTU(nil)
	dev.WriteFile(t, stateDir+"/node.json", []byte(`{"link_mtu": 1400}`+"\n"))
	dev.MustExec(t, "chmod", "600", stateDir+"/node.json")
	fromFile := overlayMTU(nil)
	fromEnv := overlayMTU([]string{"THINKPOL_LINK_MTU=1300"})
	fromFlag := overlayMTU([]string{"THINKPOL_LINK_MTU=1300"}, "-link-mtu", "1200")
	t.Logf("overlay MTU: %d by default (udp's link MTU of 1460), %d from the file (1400), %d from the environment (1300), %d from the flag (1200)",
		byDefault, fromFile, fromEnv, fromFlag)
	// An unshaped udp link leaves the overlay its link MTU less 180.
	if byDefault != 1280 || fromFile != 1400-180 || fromEnv != 1300-180 || fromFlag != 1200-180 {
		t.Fatalf("overlay MTU %d by default, %d from the file, %d from the environment, %d from the flag: want 1280, 1220, 1120, 1020",
			byDefault, fromFile, fromEnv, fromFlag)
	}

	// A key the node doesn't know stops it with EX_CONFIG, naming it.
	dev.WriteFile(t, stateDir+"/node.json", []byte(`{"link_mut": 1400}`+"\n"))
	res, err := execResult(dev, execTimeout, upCommand(dev, nil)...)
	if err == nil || res.ExitCode != 78 || !regexp.MustCompile(`unknown key "link_mut"`).MatchString(res.Stderr) {
		t.Fatalf("an unknown key: exit %d, %v\n%s", res.ExitCode, err, res.Stderr)
	}
}

// TestTheConfigFileSetsUp starts device-a from config.json alone: the
// note's sample (docs/design/config-revision.md "config.json") connects
// it, then udp's max_send_mtu in the file, then -transports.udp.options
// over the file's, reach udp through its Configure: the overlay's MTU
// follows them as it follows link_mtu above. A bad option stops the node
// with EX_CONFIG, naming its key.
func TestTheConfigFileSetsUp(t *testing.T) {
	t.Parallel()
	l := tunnelPool.Acquire(t)
	server, dev := l.Node(lab.Server1), l.Node(lab.DeviceA)
	space := newM0Space(t, l.Node(lab.Router), server)
	envelope, _ := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	up := startUp(t, server)
	waitLog(t, up, workerApplied(""))
	s4, _ := space.overlay(1)

	const sample = `{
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
    "udp": { "redial": "off"%s }
  }
}
`
	writeConfig := func(udpOptions string) {
		t.Helper()
		dev.WriteFile(t, stateDir+"/config.json", []byte(fmt.Sprintf(sample, udpOptions)))
		dev.MustExec(t, "chmod", "600", stateDir+"/config.json")
	}
	overlayMTU := func(args ...string) int {
		t.Helper()
		p := dev.Start(t, upCommand(dev, nil, args...)...)
		st := waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), dataPlaneUp)
		ping(t, dev, s4)
		if err := p.Stop(); err != nil {
			t.Fatalf("%v exited with %v:\n%s", args, err, p.Output())
		}
		return st.DataPlane.MTU
	}

	writeConfig("")
	fromSample := overlayMTU()
	writeConfig(`, "options": { "max_send_mtu": 1400 }`)
	fromFile := overlayMTU()
	fromFlag := overlayMTU("-transports.udp.options", `{"max_send_mtu": 1200}`)
	t.Logf("overlay MTU: %d from the sample (udp's 1460), %d from max_send_mtu in the file (1400), %d from the flag (1200)", fromSample, fromFile, fromFlag)
	if fromSample != 1280 || fromFile != 1400-180 || fromFlag != 1200-180 {
		t.Fatalf("overlay MTU %d from the sample, %d from the file, %d from the flag: want 1280, 1220, 1020", fromSample, fromFile, fromFlag)
	}

	writeConfig(`, "options": { "max_send_mtu": 100 }`)
	res, err := execResult(dev, execTimeout, upCommand(dev, nil)...)
	if err == nil || res.ExitCode != 78 || !strings.Contains(res.Stderr, `key "transports.udp.options.max_send_mtu"`) {
		t.Fatalf("a bad option: exit %d, %v\n%s", res.ExitCode, err, res.Stderr)
	}
}
