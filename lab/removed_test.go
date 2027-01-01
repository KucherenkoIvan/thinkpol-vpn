//go:build lab

package lab_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

// toldWithin is from a map's arrival at a neighbor until the machine that it leaves out says
// so: the lab's poll of the file at both, the handing over, and a status to read.
const toldWithin = 10 * time.Second

// isTold gives to a map without removed, and waits until that one says it was removed.
func isTold(t *testing.T, to, removed *lab.Node, envelope []byte) {
	t.Helper()
	putMap(t, to, envelope)
	given := time.Now()
	waitStatusFor(t, removed, toldWithin, nil, problem("removed_from_space"))
	t.Logf("%s knows after %v", removed.Name, time.Since(given).Round(100*time.Millisecond))
}

// TestARemovedMachineIsToldByItsServer: server-1 gets a map without device-b, which hears of
// it from nobody else. device-b is out, device-a stays, and device-b joins again by a link
// once its member has left the space.
func TestARemovedMachineIsToldByItsServer(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{linksettings.UDP, linksettings.Reality} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			l := lab.Start(t, joinerTopology)
			space, server, admin, removed := newHome(t, l, transport), l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
			envelope, _ := space.build(t)
			for _, n := range []*lab.Node{server, admin, removed} {
				space.install(t, n, n.Name, envelope)
				startUp(t, n)
			}
			for _, n := range []*lab.Node{admin, removed} {
				waitStatusFor(t, n, 90*time.Second, nil, tunnelRunning, linkUp)
			}

			space.builder.MustExec(t, "sed", "-i", "/device-b/d", space.spec)
			without, version := space.build(t)
			isTold(t, server, removed, without)
			waitStatus(t, server, mapApplied(version), health("ok"))
			waitStatusFor(t, admin, time.Minute, nil, mapApplied(version), linkUp)

			removed.MustExec(t, "thinkpol", "leave", "-yes")
			waitStatus(t, removed, problem("no_space"))
			window := removed.Start(t, "thinkpol", "join", space.newLink(t, "bob", lab.Server1))
			code := shownCode(t, window)
			space.asks(t, code)
			space.mustTpolAdmin(t, append([]string{"link", "approve", "bob"}, strings.Fields(code)...)...)
			ends(t, window, true, "Joined.")
			waitStatusFor(t, removed, 3*time.Minute, nil, tunnelRunning, linkUp)
		})
	}
}

// TestARemovedMachineIsToldWithoutAServer: device-a and device-c are all there is of the
// space, each behind a home router, and only device-c answers questions. Either may be the one
// that the other's map leaves out. device-a then joins again at device-c.
func TestARemovedMachineIsToldWithoutAServer(t *testing.T) {
	t.Parallel()
	for name, who := range map[string][2]string{
		"by the one that answers": {deviceC, lab.DeviceA},
		"by the one that asks":    {lab.DeviceA, deviceC},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _ := threeHomes(t, "p2phome.yaml") // its network; the space's folder is the admin's here
			admin, removed := l.Node(who[0]), l.Node(who[1])
			site := l.Node(lab.Internet).IPv4(lab.NetServers).String()
			space := &m0Space{builder: admin, spec: "/tmp/m0/spec.yaml"}
			envelope := space.buildHomes(t, site, homesSpec)
			for _, n := range []*lab.Node{admin, removed} {
				space.install(t, n, n.Name, envelope)
				configure(t, n, `{"mode": "lan", "ingress": {}}`)
				startUp(t, n)
			}
			home4 := netip.MustParseAddr("100.64.0.1")
			reaches(t, l.Node(lab.DeviceA), home4, homesMeet)

			space.builder.MustExec(t, "sed", "-i", "-e", `/^paths:/,/^rules:/{/^rules:/!d}`, "-e", "/name: "+removed.Name+"/d", space.spec)
			without, version := space.make(t, "build -force") // device-a has no other link left
			isTold(t, admin, removed, without)
			waitStatus(t, admin, mapApplied(version))
			if admin.Name != deviceC {
				return
			}

			removed.MustExec(t, "thinkpol", "leave", "-yes")
			waitStatus(t, removed, problem("no_space"))
			window := removed.Start(t, "thinkpol", "join", space.newLink(t, "ann", deviceC), "-tunnel=false")
			code := shownCode(t, window)
			space.asks(t, code)
			space.mustTpolAdmin(t, append([]string{"link", "approve", "ann"}, strings.Fields(code)...)...)
			ends(t, window, true, "Joined.")
			reaches(t, removed, home4, homesMeet)
		})
	}
}
