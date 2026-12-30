//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// firstProgramUID is the user of a node's first transport's program, by the
// transports' names; the next one's is one more.
const firstProgramUID = 2_000_310_000

// addPrograms copies a program from the lab's binaries to where only root can change it,
// under each name, and returns the config.json with a transport of that name for it.
func addPrograms(t *testing.T, n *lab.Node, binary string, names ...string) string {
	t.Helper()
	transports := map[string]any{}
	for _, name := range names {
		file := path.Join(lab.ProgramsDir, name)
		n.MustExec(t, "install", "-D", "-o", "root", "-m", "755", path.Join(lab.BinDir, binary), file)
		transports[name] = map[string]any{"program": file}
	}
	b, err := json.Marshal(map[string]any{"transports": transports})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// addPlugin installs a program of the lab's binaries as whoever runs a node does, and
// returns the name it got.
func addPlugin(t *testing.T, n *lab.Node, binary string) (transport string) {
	t.Helper()
	n.MustExec(t, "thinkpol", "plugin", "add", path.Join(lab.BinDir, binary))
	rows := strings.Split(strings.TrimSpace(n.MustExec(t, "thinkpol", "plugin", "list")), "\n")
	if len(rows) != 2 {
		t.Fatalf("%s lists %q, want one plugin", n.Name, rows)
	}
	return strings.Fields(rows[1])[0]
}

// carry has device dial the server, both recipients of j's by their places, over a
// transport nobody but its program knows, at port and nowhere else.
func (j *joinSpace) carry(device int, transport string, port uint16) netip.AddrPort {
	server, dials := &j.recipients[0].Section, &j.recipients[device].Section
	at := netip.AddrPortFrom(dials.Links[0].Endpoints[0].Address.Addr(), port)
	credential := []byte("the space's credential, 32 bytes")
	dials.Links[0].Endpoints = []netmap.Endpoint{{Transport: transport, Address: at, Credential: credential}}
	server.Node.Listeners = append(server.Node.Listeners, netmap.Listener{Transport: transport, Address: at})
	for i, in := range server.Inbound {
		if in.Peer == dials.Node.ID {
			server.Inbound[i] = netmap.InboundLink{Peer: in.Peer, WithoutIngress: in.WithoutIngress, Transport: transport, Credential: credential}
		}
	}
	return at
}

// blockAll has a device's rules send nothing direct, which the kill switch would let
// everybody do.
func blockAll(device *netmap.Section) {
	device.Rules = []netmap.Rule{{Match: netmap.Match{Kind: netmap.MatchDefault}, Action: netmap.Block}}
}

// reachesAs is tcpReaches for a user of node n's.
func reachesAs(t *testing.T, n *lab.Node, uid int, to netip.AddrPort) bool {
	t.Helper()
	u := strconv.Itoa(uid)
	res, err := execResult(n, execTimeout, "setpriv", "--reuid", u, "--regid", u, "--clear-groups",
		"nc", "-v", "-z", "-w", "5", to.Addr().String(), strconv.Itoa(int(to.Port())))
	if err != nil && !ncConnectFailed(res) {
		t.Fatalf("tcp from %s to %s as %d: %v\n%s", n.Name, to, uid, err, res.Stderr)
	}
	return err == nil
}

// serveTCP has n accept connections at port, on address.
func serveTCP(t *testing.T, n *lab.Node, address netip.Addr, port uint16) netip.AddrPort {
	t.Helper()
	at := netip.AddrPortFrom(address, port)
	n.Start(t, "nc", ncFamily(address), "-k", "-l", "-s", address.String(), "-p", fmt.Sprint(at.Port()))
	waitListeners(t, n, int(at.Port()), 1)
	return at
}

// programProcesses are node n's processes of any program's user.
func programProcesses(t *testing.T, n *lab.Node) []string {
	t.Helper()
	var found []string
	for l := range strings.Lines(n.MustExec(t, "ps", "-eo", "uid=,pid=,stat=,args=")) {
		if f := strings.Fields(l); len(f) > 2 && strings.HasPrefix(f[0], "200031") && !strings.HasPrefix(f[2], "Z") {
			found = append(found, strings.TrimSpace(l))
		}
	}
	return found
}

// TestContainerTransportPlugin links device-a to server-1, a real container
// (containerLab), over a plugin that `thinkpol plugin add` installed on both, on the lab's
// bad network, beside device-b's reality: pings and transfers between the devices. With
// the kill switch on, only the program's user reaches the program's far end, and nobody
// once thinkpol stopped. In the container the program's user reaches what the server's
// egress may and none of the private networks. `thinkpol plugin remove` ends the link
// with thinkpol's next start.
func TestContainerTransportPlugin(t *testing.T) {
	l := containerLab(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	router, server, devA, devB := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.DeviceB)
	site := lab.StartCamouflage(t, l)[0]
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+site.Addr().String())
	plan := newJoinSpace(t, space, "server-1", "device-a", "device-b")
	const transport = "pass-through"
	at := plan.carry(1, transport, 7000)
	blockAll(&plan.recipients[1].Section)
	envelope := plan.build(t)
	for name, n := range map[string]*lab.Node{"server-1": server, "device-a": devA, "device-b": devB} {
		space.install(t, n, name, envelope)
	}
	configure(t, server, containerIsolation, egressTo(netip.PrefixFrom(site.Addr(), 32)))
	for _, n := range []*lab.Node{server, devA} {
		if got := addPlugin(t, n, "transport-go"); got != transport {
			t.Fatalf("%s has the plugin %q", n.Name, got)
		}
	}
	up := startUp(t, server)
	waitLog(t, followLog(t, server), workerApplied(plan.version()))
	upA := startUp(t, devA)
	startUp(t, devB)
	devices := []*lab.Node{devA, devB}
	for _, dev := range devices {
		waitStatusFor(t, dev, 90*time.Second, nil, tunnelRunning, mapApplied(plan.version()), linkUp)
	}
	devA.MustExec(t, "thinkpol", "kill-switch", "on")

	a4, a6 := space.overlay(2)
	b4, b6 := space.overlay(3)
	ping(t, devA, b4)
	ping(t, devB, a6)
	transfer(t, devA, devB, b6)
	transfer(t, devB, devA, a4)
	st := waitStatus(t, devA, linkUp, health("ok"))
	if l := st.DataPlane.Neighbors[0].Links; len(l) != 1 || l[0].Transport != transport {
		t.Errorf("device-a's links are %+v", l)
	}
	checkContainerWorker(t, server)
	for _, n := range []*lab.Node{devA, server} {
		running := programProcesses(t, n)
		if len(running) != 1 {
			t.Fatalf("%s runs %q as the program's user", n.Name, running)
		}
		st := procStatus(t, n, strings.Fields(running[0])[1])
		for key, want := range map[string]string{"CapPrm": "0000000000000000", "CapEff": "0000000000000000", "NoNewPrivs": "1", "Groups": ""} {
			if st[key] != want {
				t.Errorf("%s: the program has %s %q, want %q", n.Name, key, st[key], want)
			}
		}
	}

	const nobodys = 1234
	for uid, want := range map[int]bool{firstProgramUID: true, firstProgramUID + 1: false, nobodys: false, 0: false} {
		if got := reachesAs(t, devA, uid, at); got != want {
			t.Errorf("device-a's user %d reaches the program's far end: %v, want %v", uid, got, want)
		}
	}
	inside := serveTCP(t, router, router.IPv4(lab.NetRelay), 7100)
	for to, want := range map[netip.AddrPort]map[int]bool{site: {firstProgramUID: true, 0: true}, inside: {firstProgramUID: false, 0: true}} {
		for uid, want := range want {
			if got := reachesAs(t, server, uid, to); got != want {
				t.Errorf("the server's user %d reaches %s: %v, want %v", uid, to, got, want)
			}
		}
	}

	_ = upA.Stop()
	if reachesAs(t, devA, firstProgramUID, at) {
		t.Error("the program's user gets around the kill switch with thinkpol stopped")
	}
	for _, n := range []*lab.Node{devA, server} {
		if n == server {
			_ = up.Stop()
		}
		if left := programProcesses(t, n); len(left) > 0 {
			t.Errorf("%s: a stop left %v", n.Name, left)
		}
	}

	devA.MustExec(t, "sh", "-c", "echo y | thinkpol plugin remove "+transport)
	startUp(t, devA)
	waitStatus(t, devA, tunnelRunning, func(st nodeStatus) error {
		if len(st.Health.Rejected) == 0 || len(st.Health.PluginsDown) > 0 || linkUp(st) == nil {
			return fmt.Errorf("the link over the removed plugin isn't rejected: %+v", st.Health)
		}
		return nil
	})
	if running := programProcesses(t, devA); len(running) > 0 {
		t.Errorf("the removed plugin runs: %v", running)
	}
}

// TestContainerPluginRefusesToSuspend: device-a suspends what is idle, and its link to
// server-1, a real container, is a plugin's. While the plugin refuses, the link outlives the
// time a quiet one is kept; once it agrees the link is suspended, the plugins of both ends
// hear so, and the next packet opens another.
func TestContainerPluginRefusesToSuspend(t *testing.T) {
	l := containerLab(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage))
	router, server, dev := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA)
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+lab.StartCamouflage(t, l)[0].Addr().String())
	plan := newJoinSpace(t, space, "server-1", "device-a")
	plan.carry(1, "refuses", 7000)
	blockAll(&plan.recipients[1].Section)
	envelope := plan.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	configure(t, server, containerIsolation)
	configure(t, dev, `{"suspend_idle_links": true}`)
	for _, n := range []*lab.Node{server, dev} {
		addPlugin(t, n, "labplugin")
	}
	startUp(t, server)
	far := followLog(t, server)
	waitLog(t, far, workerApplied(plan.version()))
	near := startUp(t, dev)
	s4, _ := space.overlay(1)
	waitStatusFor(t, dev, 90*time.Second, nil, tunnelRunning, mapApplied(plan.version()), linkUp)
	tell := func(signal string) {
		t.Helper()
		running := programProcesses(t, dev)
		if len(running) != 1 {
			t.Fatalf("the plugin's processes: %q", running)
		}
		dev.MustExec(t, "kill", signal, strings.Fields(running[0])[1])
	}
	tell("-USR1")
	waitLog(t, near, "refuses: true")
	ping(t, dev, s4)
	before := waitStatus(t, dev, linkUp).DataPlane.Neighbors[0]

	time.Sleep(quietFor + 20*time.Second) //nolint:forbidigo // that nothing happens is what is judged
	st := waitStatus(t, dev, linkUp, health("ok"))
	if after := st.DataPlane.Neighbors[0]; !after.UpSince.Equal(before.UpSince) || strings.Contains(near.Output()+far.Output(), "suspended, dialed") {
		t.Fatalf("refused, and the link up since %v is one since %v", before.UpSince, after.UpSince)
	}
	tell("-USR2")
	waitStatus(t, dev, suspended(1), health("ok"))
	waitLog(t, near, "suspended, dialed: true")
	waitLog(t, far, "suspended, dialed: false")
	ping(t, dev, s4)
	waitStatus(t, dev, linkUp, health("ok"))
}

// TestBadTransportProgramsHurtOnlyThemselves runs programs that crash, freeze, grow,
// spin, flood and leave processes behind, each for a link of its own, beside a reality
// link that carries pings all the while: it isn't dialed again and loses nothing. Then
// thinkpol is killed: nothing of the programs runs on, and soon their users are refused.
func TestBadTransportProgramsHurtOnlyThemselves(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Upstream().Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage))
	router, server, dev := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.DeviceA)
	space := newM0Space(t, router, server)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+lab.StartCamouflage(t, l)[0].Addr().String())
	plan := newJoinSpace(t, space, "server-1", "device-a")
	ends := map[string]program.Reason{"crashes": program.Exited, "freezes": program.NoAnswer, "grows": program.Exited}
	bad := slices.Sorted(maps.Keys(ends))
	bad = append(bad, "floods", "leaves", "loops")
	section := &plan.recipients[1].Section
	blockAll(section)
	good := section.Links[0].Peer
	for _, name := range bad {
		section.Links = append(section.Links, netmap.Link{Peer: netmap.NewNodeID(), Endpoints: []netmap.Endpoint{
			{Transport: name, Address: netip.MustParseAddrPort("192.0.2.1:443"), Credential: []byte(name)}}})
	}
	envelope := plan.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	configure(t, dev, addPrograms(t, dev, "bad", bad...))
	startUp(t, server)
	// On one CPU, for the one that spins to fight over with thinkpol, not with other labs.
	up := dev.Start(t, append([]string{"taskset", "-c", "0"}, upCommand(nil)...)...)
	link := func(st nodeStatus) *neighborStatus {
		for i, n := range st.DataPlane.Neighbors {
			if n.NodeID == good.String() {
				return &st.DataPlane.Neighbors[i]
			}
		}
		return nil
	}
	goodUp := func(st nodeStatus) error {
		if st.DataPlane != nil {
			if n := link(st); n != nil && n.State == "up" {
				return nil
			}
		}
		return fmt.Errorf("the reality link isn't up")
	}
	s4, _ := space.overlay(1)
	waitStatusFor(t, dev, 90*time.Second, nil, tunnelRunning, mapApplied(plan.version()), goodUp)
	ping(t, dev, s4)
	dev.MustExec(t, "thinkpol", "kill-switch", "on")
	before := *link(waitStatus(t, dev, goodUp))

	const pings = 150
	pinging := dev.Start(t, "ping", "-i", "0.2", "-W", "5", "-c", strconv.Itoa(pings), s4.String())
	seen := map[string]program.Reason{}
	lab.Eventually(t, 90*time.Second, func() error {
		st, err := readStatus(dev, pollTimeout)
		if err != nil {
			return err
		}
		for _, p := range st.Health.PluginsDown {
			seen[p.Item] = program.Reason(p.Reason)
		}
		if !maps.Equal(seen, ends) {
			return fmt.Errorf("down so far: %v, want %v", seen, ends)
		}
		return nil
	})
	_ = pinging.Err()
	sent, received, err := pingReceived(pinging.Output())
	if err != nil || sent != pings || received < pings-2 {
		t.Errorf("%d of %d pings answered over the reality link (%v)", received, sent, err)
	}
	if after := *link(waitStatus(t, dev, goodUp)); !after.UpSince.Equal(before.UpSince) || after.Redials != before.Redials {
		t.Errorf("the reality link was up since %v, after %s redials; now since %v, after %s", before.UpSince, before.Redials, after.UpSince, after.Redials)
	}

	anywhere := []netip.AddrPort{serveTCP(t, router, router.IPv4(lab.NetServers), 7100), serveTCP(t, router, router.IPv6(lab.NetServers), 7101)}
	loops := firstProgramUID + slices.Index(slices.Sorted(slices.Values(bad)), "loops")
	for _, to := range anywhere {
		for uid, want := range map[int]bool{loops: true, 1234: false} {
			if got := reachesAs(t, dev, uid, to); got != want {
				t.Errorf("user %d reaches %s: %v, want %v", uid, to, got, want)
			}
		}
	}
	dev.MustExec(t, "pkill", "-KILL", "-x", "thinkpol")
	_ = up.Err()
	lab.Eventually(t, 10*time.Second, func() error {
		if left := programProcesses(t, dev); len(left) > 0 {
			return fmt.Errorf("thinkpol is killed and %q runs", left)
		}
		return nil
	})
	lab.Eventually(t, 60*time.Second, func() error {
		for _, to := range anywhere {
			if reachesAs(t, dev, loops, to) {
				return fmt.Errorf("a killed thinkpol's programs' users still reach %s", to)
			}
		}
		return nil
	})
}
