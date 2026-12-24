//go:build lab

package lab_test

import (
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestANewMapSpreadsByItself runs lab/maps/mapspread.yaml, puts a new map on
// device-a alone, and waits until every machine runs it: it goes device-a,
// server-1, device-b, server-2, device-c. Then the other way: a map put on
// server-2 alone, which asks nobody. The links are the lab's, with delay and
// loss, and both builds share their link secrets, so that no link closes on the
// way.
func TestANewMapSpreadsByItself(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Standard().With(lab.NodeSpec{Name: "device-c", Networks: []string{lab.NetDevices}, Gateway: lab.Router}))
	space := &m0Space{builder: l.Node(lab.Router), spec: "/src/lab/maps/mapspread.yaml", flags: []string{"-insecure-secrets-seed", "mapspread-lab"},
		env: []string{
			"SERVER_1_IPV4=" + l.Node(lab.Server1).IPv4(lab.NetServers).String(),
			"SERVER_2_IPV4=" + l.Node(lab.Server2).IPv4(lab.NetServers).String(),
		}}
	names := []string{lab.Server1, lab.Server2, lab.DeviceA, lab.DeviceB, "device-c"}
	space.builder.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		thinkpol dev keygen space -out keys >/dev/null
		thinkpol dev keygen node -out keys server-1 server-2 device-a device-b device-c >/dev/null`)
	v1, version := space.build(t)
	for _, name := range names {
		space.install(t, l.Node(name), name, v1)
		startUp(t, l.Node(name))
	}
	for _, name := range names {
		waitStatus(t, l.Node(name), mapApplied(version))
	}
	for _, from := range []string{lab.DeviceA, lab.Server2} {
		next, version := space.build(t)
		putMap(t, l.Node(from), next)
		started := time.Now()
		for _, name := range names {
			// Four hops, each a probe (within 14 s on udp), a wait (within
			// 10 s) and a poll of the file.
			waitStatusFor(t, l.Node(name), 3*time.Minute, nil, mapApplied(version))
			t.Logf("%s runs version %s from %s after %v", name, version, from, time.Since(started).Round(time.Second))
		}
	}
}
