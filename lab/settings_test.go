//go:build lab

package lab_test

import (
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestTheConfigFileSetsUp starts device-a from config.json alone: the
// note's sample (docs/design/config-revision.md "config.json") connects
// it, then udp's max_send_mtu in the file, then -transports.udp.options
// over the file's, reach udp through its Configure: the overlay's MTU
// follows them one for one (unset, a udp link assumes 1460). A bad option stops the node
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
    "udp": { "redial": "off" }
  }
}`
	withMTU := func(mtu int) string { return `{"transports": {"udp": {"options": ` + maxSendMTU(mtu) + `}}}` }
	overlayMTU := func(args ...string) int {
		t.Helper()
		p := startUp(t, dev, args...)
		st := waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), dataPlaneUp)
		ping(t, dev, s4)
		if err := p.Stop(); err != nil {
			t.Fatalf("%v exited with %v:\n%s", args, err, p.Output())
		}
		return st.DataPlane.MTU
	}

	configure(t, dev, sample)
	fromSample := overlayMTU()
	configure(t, dev, sample, withMTU(1400))
	fromFile := overlayMTU()
	fromFlag := overlayMTU("-transports.udp.options", maxSendMTU(1200))
	t.Logf("overlay MTU: %d from the sample (udp's 1460), %d from max_send_mtu in the file (1400), %d from the flag (1200)", fromSample, fromFile, fromFlag)
	if fromSample != 1280 || fromFile != 1400-180 || fromFlag != 1200-180 {
		t.Fatalf("overlay MTU %d from the sample, %d from the file, %d from the flag: want 1280, 1220, 1020", fromSample, fromFile, fromFlag)
	}

	configure(t, dev, sample, withMTU(100))
	res, err := execResult(dev, execTimeout, upCommand(nil)...)
	if err == nil || res.ExitCode != 78 || !strings.Contains(res.Stderr, `key "transports.udp.options.max_send_mtu"`) {
		t.Fatalf("a bad option: exit %d, %v\n%s", res.ExitCode, err, res.Stderr)
	}
}
