//go:build lab

package lab_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestANewMapKeepsTheLinksItDoesntChange: an upload goes over device-a's one
// connection to server-1 while both take a map with one more device, and the
// connection stays. Then a map that replaces every secret reaches only server-1,
// and another only device-a: each time device-a gets a new connection, over
// reality still. device-a can't reach the port that hands maps over, so each end
// has the map it is given. The path has 40 ms of round trip, 0.5 % loss and
// 10 Mbit/s.
func TestANewMapKeepsTheLinksItDoesntChange(t *testing.T) {
	t.Parallel()
	k := newSendQueueLabOn(t, "fallback.yaml")
	badNetwork(t, k, 0)
	k.dev.MustExec(t, "nft", `add table inet nomaps
add chain inet nomaps output { type filter hook output priority 0; }
add rule inet nomaps output tcp dport 4717 drop`)
	k.devUp = startUp(t, k.dev)
	waitStatus(t, k.dev, activeLink("reality"), linksTo(1))
	ping(t, k.dev, k.target)
	k.server.Start(t, "iperf3", "-s", "-B", k.target.String())
	waitListeners(t, k.server, 5201, 1)
	upload := k.dev.Start(t, "iperf3", "-c", k.target.String(), "-t", "600", "-i", "1", "--forceflush")
	uploadGoesOn(t, upload, "at first")
	first := reality443Ports(t, k.dev)
	if len(first) != 1 {
		t.Fatalf("device-a's reality connections: %v, want 1", first)
	}

	toServer := func(envelope []byte, version string) {
		t.Helper()
		putMap(t, k.server, envelope)
		waitLog(t, k.serverUp, workerApplied(version))
		waitStatus(t, k.server, mapApplied(version))
	}
	toDevice := func(envelope []byte, version string) {
		t.Helper()
		putMap(t, k.dev, envelope)
		waitStatus(t, k.dev, mapApplied(version))
	}
	// reconnected waits for a reality connection other than the ones in old, and
	// checks that nothing went over udp meanwhile.
	reconnected := func(when string, old []int) []int {
		t.Helper()
		var now []int
		lab.Eventually(t, 30*time.Second, func() error {
			if now = reality443Ports(t, k.dev); len(now) != 1 || slices.Contains(old, now[0]) {
				return fmt.Errorf("device-a's reality connections %s: %v, want one other than %v", when, now, old)
			}
			return nil
		})
		waitStatus(t, k.dev, activeLink("reality"), linksTo(1))
		uploadGoesOn(t, upload, when)
		return now
	}

	k.space.builder.MustExec(t, "sh", "-ec", `cd /tmp/m0
		thinkpol dev keygen node -out keys device-c >/dev/null
		sed -e 's/^paths:/  - name: device-c\n    kind: device\n\npaths:\n  - [device-c, server-1]/' `+k.space.spec+` > one-more.yaml`)
	k.space.spec = "one-more.yaml"
	envelope, version := k.space.build(t)
	toServer(envelope, version)
	toDevice(envelope, version)
	uploadGoesOn(t, upload, "after a map with one more device")
	if now := reality443Ports(t, k.dev); !slices.Equal(now, first) {
		t.Errorf("a map with one more device replaced device-a's connection %v with %v", first, now)
	}

	envelope, version = k.space.make(t, "rotate")
	toServer(envelope, version)
	second := reconnected("with new secrets at server-1 only", first)
	toDevice(envelope, version)
	third := reconnected("with new secrets at both ends", second)
	envelope, version = k.space.make(t, "rotate -force")
	toDevice(envelope, version)
	reconnected("with new secrets at device-a only", third)
}
