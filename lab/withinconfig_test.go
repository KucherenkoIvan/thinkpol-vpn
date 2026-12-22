//go:build lab

package lab_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestAServerDoesNoMoreThanItsConfigAllows: the map has server-1 listen on
// udp and reality and relay between the devices; its config.json lists udp
// and ingress alone. It serves the devices over udp, opens no reality port,
// relays nothing and says so. A newer map without device-b is taken all the
// same, and a restart changes none of it. Last, with everything listed, the
// same map's relay and reality port work: it was the config that held them
// back. The devices' network delays, loses and limits.
func TestAServerDoesNoMoreThanItsConfigAllows(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Upstream().Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	router, server, devA, devB := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	for _, network := range []string{lab.NetDevices, lab.NetServers} {
		router.MustExec(t, "tc", "qdisc", "add", "dev", router.Interface(network), "root", "netem", "delay", "10ms", "loss", "0.5%", "rate", "20mbit")
	}
	target := lab.StartCamouflage(t, l)[0]
	space := newM0Space(t, router, server)
	space.spec = "/tmp/m0/spec.yaml"
	build := func(withB bool) ([]byte, string) {
		b, bPaths := "", ""
		if withB {
			b = "\n  - {name: device-b, kind: device}"
			bPaths = "\n  - [device-b, server-1]\n  - [device-a, server-1, device-b]"
		}
		router.WriteFile(t, space.spec, fmt.Appendf(nil, `nodes:
  - name: server-1
    kind: server
    endpoints: ["udp://%[1]s:4500", "reality://%[1]s:443"]
    reality: {target: "%[2]s", server_names: [%[3]s]}
    ingress: true
    relay: true
  - {name: device-a, kind: device}%[4]s
paths:
  - [device-a, server-1]%[5]s
`, server.IPv4(lab.NetServers), target, lab.CamouflageName, b, bPaths))
		return space.build(t)
	}
	s4, _ := space.overlay(1)
	b4, _ := space.overlay(3)
	realityPort := func() string { return server.MustExec(t, "ss", "-Hlnt", "sport = :443") }

	withB, version := build(true)
	for _, n := range []*lab.Node{server, devA, devB} {
		space.install(t, n, n.Name, withB)
	}
	server.WriteFile(t, stateDir+"/config.json", []byte(`{"mode": "server", "server": {"isolation": "supervisor", "ingress": {}}, "transports": {"udp": {}}}`))
	// held: server-1 runs map version without what its config doesn't list.
	held := func(version string) {
		t.Helper()
		st := waitStatus(t, server, mapApplied(version), problem("role_not_allowed"), problem("transport_not_allowed"))
		var left []string
		for _, n := range st.Health.NotAllowed {
			left = append(left, n.Item)
		}
		if want := []string{"relay", "reality listener"}; !slices.Equal(left, want) {
			t.Errorf("left out %q, want %q", left, want)
		}
		if out := realityPort(); out != "" {
			t.Errorf("a reality listener is open: %s", out)
		}
		ping(t, devA, s4)
	}

	up := startUp(t, server)
	startUp(t, devA)
	startUp(t, devB)
	held(version)
	ping(t, devB, s4)
	for range 5 {
		noPing(t, devA, "-c", "2", "-W", "1", b4.String())
	}

	// device-b keeps the map that has it.
	withoutB, version := build(false)
	putMap(t, server, withoutB)
	putMap(t, devA, withoutB)
	waitLog(t, up, workerApplied(version))
	revoked := func() {
		t.Helper()
		held(version)
		for range 5 {
			noPing(t, devB, "-c", "2", "-W", "1", s4.String())
		}
	}
	revoked()
	restart := func() {
		t.Helper()
		if err := up.Stop(); err != nil {
			t.Fatalf("up exited with %v:\n%s", err, up.Output())
		}
		up = startUp(t, server)
	}
	restart()
	revoked()

	configure(t, server)
	withB, version = build(true)
	for _, n := range []*lab.Node{server, devA, devB} {
		putMap(t, n, withB)
	}
	restart()
	waitStatus(t, server, mapApplied(version), noProblem("role_not_allowed"), noProblem("transport_not_allowed"))
	ping(t, devA, b4)
	if realityPort() == "" {
		t.Error("no reality listener with reality allowed")
	}
}
