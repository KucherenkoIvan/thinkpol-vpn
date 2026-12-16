//go:build lab

package lab_test

import (
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestTheConfigFileSetsUp starts device-a from config.json alone: the
// note's sample (docs/design/config-revision.md "config.json") connects
// it, then udp's max_send_mtu in the file reaches udp through its
// Configure: the overlay's MTU follows it (unset, a udp link assumes 1460).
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
	overlayMTU := func() int {
		t.Helper()
		p := startUp(t, dev)
		st := waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), dataPlaneUp)
		ping(t, dev, s4)
		if err := p.Stop(); err != nil {
			t.Fatalf("up exited with %v:\n%s", err, p.Output())
		}
		return st.DataPlane.MTU
	}

	configure(t, dev, sample)
	fromSample := overlayMTU()
	configure(t, dev, sample, `{"transports": {"udp": {"options": `+maxSendMTU(1400)+`}}}`)
	fromFile := overlayMTU()
	t.Logf("overlay MTU: %d from the sample (udp's 1460), %d from max_send_mtu in the file (1400)", fromSample, fromFile)
	if fromSample != 1280 || fromFile != 1400-180 {
		t.Fatalf("overlay MTU %d from the sample, %d from the file: want 1280, 1220", fromSample, fromFile)
	}
}
