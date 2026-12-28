//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestAMembersExitGivesNothingElse: device-a is a member's machine with egress on, the exit of
// the space's traffic, and device-c talks to it. device-b, whose traffic goes out there and who
// doesn't talk to it, reaches none of its programs by the overlay address, nor it device-b's;
// thinkpol's own port answers. The next map has the two change places, on nodes that run on.
func TestAMembersExitGivesNothingElse(t *testing.T) {
	t.Parallel()
	const devC, port = "device-c", 8080
	l := lab.Start(t, lab.Standard().
		With(lab.NodeSpec{Name: devC, Networks: []string{lab.NetServers}, Gateway: lab.Router}).
		Only(lab.Router, lab.DeviceA, lab.DeviceB, devC, lab.Server1))
	router, server := l.Node(lab.Router), l.Node(lab.Server1)
	exit, b, c := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(devC)

	space := newM0Space(t, router, server)
	router.MustExec(t, "sh", "-ec", "cd /tmp/m0 && thinkpol keygen -out keys "+devC)
	space.spec = "/tmp/m0/spec.yaml"
	talksTo := func(name string) ([]byte, string) {
		t.Helper()
		router.WriteFile(t, space.spec, fmt.Appendf(nil, `space: {name: home, ipv4: 100.64.0.0/10} # the test knows the nodes' addresses
nodes:
  - {name: device-a, egress: true}
  - {name: device-b}
  - {name: device-c}
  - name: server-1
    lan: false
    tunnel: false
    endpoints: ["udp://%s:4500"]
    ingress: true
    relay: true
paths:
  - [device-a, server-1]
  - [device-b, server-1]
  - [device-c, server-1]
  - [%s, server-1, device-a]
rules:
  - default -> chain:home
chains:
  - {name: home, exit_node: device-a}
`, server.IPv4(lab.NetServers), name))
		return space.build(t)
	}
	envelope, version := talksTo(devC)
	nodes := []*lab.Node{server, exit, b, c}
	up := map[*lab.Node]*lab.Process{}
	for _, n := range nodes {
		space.install(t, n, n.Name, envelope)
	}
	configure(t, exit, `{"egress": {}}`)
	for _, n := range nodes {
		up[n] = startUp(t, n)
	}
	for _, n := range nodes[1:] {
		n.Start(t, "socat", fmt.Sprintf("TCP6-LISTEN:%d,ipv6only=0,reuseaddr,fork", port), "SYSTEM:echo here")
		waitListeners(t, n, port, 1)
		waitStatus(t, n, mapApplied(version))
	}

	addresses := func(n byte) []netip.Addr {
		v4, v6 := space.overlay(n)
		return []netip.Addr{v4, v6}
	}
	exitAt, bAt, cAt := addresses(1), addresses(2), addresses(3)
	reaches := func(from *lab.Node, to netip.Addr, port int) {
		t.Helper()
		lab.Eventually(t, 60*time.Second, func() error {
			ok, err := tcpReaches(from, to, port, 5)
			if err == nil && !ok {
				err = fmt.Errorf("%s doesn't reach %s", from.Name, netip.AddrPortFrom(to, uint16(port)))
			}
			return err
		})
	}
	refused := func(from *lab.Node, to netip.Addr) {
		t.Helper()
		if ok, err := tcpReaches(from, to, port, 3); err != nil {
			t.Fatal(err)
		} else if ok {
			t.Errorf("%s reaches the program at %s", from.Name, to)
		}
		noPing(t, from, "-c", "3", "-i", "0.2", "-W", "1", to.String())
	}
	check := func(when string, talks, comes *lab.Node, talksAt, comesAt []netip.Addr) {
		t.Helper()
		t.Log(when)
		for i, at := range exitAt {
			reaches(comes, at, 4717) // so there is a way, and what follows is refused
			refused(comes, at)
			refused(exit, comesAt[i])
			reaches(talks, at, port)
			reaches(exit, talksAt[i], port)
			ping(t, talks, at)
		}
	}
	check("device-c talks to the exit", c, b, cAt, bAt)

	envelope, version = talksTo(lab.DeviceB)
	for _, n := range nodes {
		putMap(t, n, envelope)
	}
	for _, n := range nodes[1:] {
		waitStatus(t, n, mapApplied(version))
	}
	check("device-b does, by the next map", b, c, bAt, cAt)
	for _, n := range nodes {
		select {
		case <-up[n].Done():
			t.Errorf("%s ended:\n%s", n.Name, up[n].Output())
		default:
		}
	}
}
