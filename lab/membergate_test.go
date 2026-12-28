//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const gateUser = "2000299999" // supervisor.GateUID

// TestAMembersMachineLetsOthersIn: device-a is a member's machine in tunnel mode with its
// kill switch on, linked to server-1, and listens by udp and reality. device-b, on its own
// network, reaches server-1 through it by udp, device-c from elsewhere by reality; a
// stranger gets the site. Junk, a killed gate and a frozen one cost device-a's own traffic
// nothing. All that leaves device-a but its link are answers from its ports and the gate's
// TCP to the site. Mode LAN lets them in too. Off, a crash, a quit, another space and
// leaving this one leave no gate, socket or rule.
func TestAMembersMachineLetsOthersIn(t *testing.T) {
	t.Parallel()
	const devC = "device-c"
	l := lab.Start(t, lab.Upstream().
		With(lab.NodeSpec{Name: devC, Networks: []string{lab.NetServers}, Gateway: lab.Router}).
		Only(lab.Router, lab.DeviceA, lab.DeviceB, devC, lab.Server1, lab.Internet, lab.Camouflage))
	router, server, member := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA)
	near, far := l.Node(lab.DeviceB), l.Node(devC)
	site, at := lab.StartCamouflage(t, l)[0], member.IPv4(lab.NetDevices)

	space := newM0Space(t, router, server)
	router.MustExec(t, "sh", "-ec", "cd /tmp/m0 && thinkpol keygen -out keys "+devC)
	space.spec = "/tmp/m0/spec.yaml"
	router.WriteFile(t, space.spec, fmt.Appendf(nil, `space: {name: home, ipv4: 100.64.0.0/10} # the test knows the nodes' addresses
nodes:
  - name: device-a
    endpoints: ["udp://%[1]s:4500", "reality://%[1]s:443"]
    reality: {target: "%[2]s", server_names: [%[3]s]}
    ingress: true
    relay: true
  - name: server-1
    lan: false
    tunnel: false
    endpoints: ["udp://%[4]s:4500"]
    ingress: true
  - {name: device-b}
  - {name: %[5]s}
paths:
  - [device-a, server-1]
  - [device-b, device-a, server-1]
  - [%[5]s, device-a, server-1]
`, at, site, lab.CamouflageName, server.IPv4(lab.NetServers), devC))
	envelope, version := space.build(t)
	for _, n := range []*lab.Node{server, member, near, far} {
		space.install(t, n, n.Name, envelope)
	}
	configure(t, member, `{"ingress": {}, "relay": {}}`)
	writePrivate(t, near, configPath, []byte(`{"mode": "tunnel", "transports": {"udp": {}}}`))
	writePrivate(t, far, configPath, []byte(`{"mode": "tunnel", "transports": {"reality": {}}}`))
	target, _ := space.overlay(2)

	startUp(t, server)
	startUp(t, member)
	waitStatus(t, member, mapApplied(version), activeLink("udp"))
	member.MustExec(t, "thinkpol", "kill-switch", "on")
	startUp(t, near)
	startUp(t, far)
	in := func(when string) {
		t.Helper()
		t.Log(when)
		ping(t, member, target)
		ping(t, near, target)
		ping(t, far, target)
	}
	in("at first")
	waitStatus(t, near, activeLink("udp"))
	waitStatus(t, far, activeLink("reality"))
	if tables := member.MustExec(t, "nft", "list", "tables"); !strings.Contains(tables, "killswitch") {
		t.Fatalf("no kill switch in place:\n%s", tables)
	}

	around := router.Capture(t, fmt.Sprintf(
		"src host %[1]s and not dst host %[2]s and not (tcp src port 443) and not (dst host %[3]s and tcp dst port 443) or ip6 src host %[4]s and not icmp6",
		at, server.IPv4(lab.NetServers), site.Addr(), member.IPv6(lab.NetDevices)))
	fetch := func(from netip.Addr) string {
		t.Helper()
		return far.MustExec(t, "curl", "-sSk", "-m", "20", "--resolve", fmt.Sprintf("%s:443:%s", lab.CamouflageName, from), "https://"+lab.CamouflageName+"/")
	}
	if theirs, sites := fetch(at), fetch(site.Addr()); theirs != sites || sites == "" {
		t.Errorf("a stranger got\n%s\nand from the site\n%s", theirs, sites)
	}
	asGate := func(script string) error {
		_, err := execResult(member, execTimeout, "setpriv", "--reuid", gateUser, "--regid", gateUser, "--clear-groups", "timeout", "5", "bash", "-c", script)
		return err
	}
	if err := asGate(fmt.Sprintf("exec 3<>/dev/tcp/%s/443", site.Addr())); err != nil {
		t.Errorf("the gate's user can't reach the site: %v", err)
	}
	elsewhere := l.Node(lab.Internet).IPv4(lab.NetServers)
	for _, to := range []string{"tcp/" + elsewhere.String() + "/443", "tcp/" + site.Addr().String() + "/80", "udp/" + elsewhere.String() + "/53"} {
		if err := asGate("echo hello >/dev/" + to); err == nil {
			t.Errorf("the gate's user sent to %s", to)
		}
	}

	own := pingThrough(t, member, target)
	gateTroubles(t, router, member, at, far, near, target)
	if silent := own(); silent > 3*time.Second {
		t.Errorf("the member's own link heard nothing for %v", silent)
	}
	if left := complete(t, around); len(left) > 0 {
		t.Errorf("%d packets left around the tunnel, the first %+v", len(left), left[0])
	}

	// left is what there is of the gate: its process, sockets, table and policy rules.
	left := func() (all []string) {
		t.Helper()
		if res, _ := execResult(member, execTimeout, "pgrep", "-u", gateUser); res.Stdout != "" {
			all = append(all, "the process "+res.Stdout)
		}
		if out := member.MustExec(t, "ss", "-Hantu", "state", "listening", "state", "established", "state", "unconnected", "( sport = :443 or sport = :4500 )"); out != "" {
			all = append(all, "the sockets "+out)
		}
		if tables := member.MustExec(t, "nft", "list", "tables"); strings.Contains(tables, "thinkpol-programs") {
			all = append(all, "the table")
		}
		if v4, v6, err := policyRules(member, execTimeout); err != nil || strings.Contains(v4+v6, "5297:") {
			all = append(all, fmt.Sprintf("the rules (%v) %s%s", err, v4, v6))
		}
		return all
	}
	closed := func(when string) {
		t.Helper()
		if all := left(); len(all) > 0 {
			t.Errorf("%s, there is still %q", when, all)
		}
	}
	if all := left(); len(all) != 4 {
		t.Errorf("of a gate that runs there is only %q", all)
	}
	member.MustExec(t, "thinkpol", "disconnect")
	closed("off")
	member.MustExec(t, "thinkpol", "connect")
	in("on again")

	crash := func() {
		t.Helper()
		member.MustExec(t, "pkill", "-KILL", "-f", "^thinkpol up")
		lab.Eventually(t, execTimeout, func() error { // the gate goes once it sees that its parent is gone
			for _, whose := range [][]string{{"-f", "^thinkpol"}, {"-u", gateUser}} {
				if res, _ := execResult(member, execTimeout, append([]string{"pgrep"}, whose...)...); res.Stdout != "" {
					return fmt.Errorf("still there: %s", res.Stdout)
				}
			}
			return nil
		})
	}
	crash()
	if all := left(); len(all) != 2 || strings.HasPrefix(all[0], "the sockets") {
		t.Errorf("killed, there is %q, want the table and the rules alone", all)
	}
	again := startUp(t, member)
	in("after a crash")

	member.MustExec(t, "thinkpol", "mode", "lan")
	waitLog(t, again, "others can come in by this interface alone")
	in("mode LAN")
	member.MustExec(t, "thinkpol", "quit")
	closed("quit")

	// The machine is in another space too, whose map has it listen nowhere.
	office := newM0Space(t, l.Node(lab.Internet), server)
	office.nameHome(t, "m0.yaml")
	office.builder.WriteFile(t, office.spec, []byte(moved(string(fileOf(t, office.builder, office.spec)))))
	envelope, _ = office.build(t)
	waits := func(s *m0Space) string { // where the space is while it isn't the active one
		return dataDir + "/spaces/" + regexp.MustCompile(`[0-9a-f]{32}`).FindString(string(s.file(t, "keys/space.pub")))
	}
	member.MustExec(t, "install", "-d", "-m", "700", dataDir+"/spaces")
	writePrivate(t, member, waits(office)+"/node.key", office.file(t, "keys/device-a.key"))
	writePrivate(t, member, waits(office)+"/space.pub", office.file(t, "keys/space.pub"))
	writePrivate(t, member, waits(office)+"/map.bin", envelope)
	startUp(t, member)
	in("started again")
	member.MustExec(t, "thinkpol", "space", "office")
	closed("in another space")
	member.MustExec(t, "thinkpol", "space", "home")
	in("back in the space")

	crash()
	member.MustExec(t, "mv", spaceDir, waits(space)) // as a start does once a link to another space was accepted
	startUp(t, member)
	waitStatus(t, member, problem("no_space"))
	closed("in no space after a crash")
	member.MustExec(t, "thinkpol", "space", "home")
	in("back from no space")
	member.MustExec(t, "thinkpol", "leave", "-yes")
	closed("left")
}
