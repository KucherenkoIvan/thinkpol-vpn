//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const deviceC = "device-c"

// TestAHomeComputerRelays: device-a and device-b (lab/maps/p2phome.yaml) reach each other
// through device-c, all three behind home routers of two providers, in a space without a
// server. device-c is its member's computer: a node with LAN on, tunnel too or not.
//
//   - What it passes on shows on none of its own interfaces and to no machine of its home
//     network, its ip_forward stays off, its status counts it, and its own traffic
//     gets its share of the link beside it.
//   - Nothing leaves any of the three but the links' packets and the search for them, with
//     the kill switch on, and no other program gets to an address a link goes to.
//   - A map given to one of them reaches all.
//   - Disconnected it serves nobody. Without the yes in its config.json it relays nothing,
//     and says so.
func TestAHomeComputerRelays(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]string{"tunnel": "tunnel", "only the space's network": "lan"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			homeRelay(t, mode)
		})
	}
}

func homeRelay(t *testing.T, mode string) {
	l, space := threeHomes(t, "p2phome.yaml")
	a, b, c, inet := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(deviceC), l.Node(lab.Internet)
	c4, a4, b4 := netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")
	site := inet.IPv4(lab.NetServers)
	envelope, version := space.build(t)

	// Where each may send: the others' machines, home routers and providers, and what
	// tells it how to find them; device-c asks its router for a port too.
	of := func(n *lab.Node, network, router, provider string) []netip.Addr {
		return []netip.Addr{site, n.IPv4(network), l.Node(router).IPv4(provider), l.Node(provider).IPv4(lab.NetServers)}
	}
	ofA, ofB, ofC := of(a, lab.NetDevices, homeRouterA, providerA), of(b, netHome, homeRouterB, providerB), of(c, netHomeC, homeRouterC, providerA)
	machines := []*homeMachine{
		{Node: a, network: lab.NetDevices, known: ofC},
		{Node: b, network: netHome, known: ofC},
		{Node: c, network: netHomeC, known: slices.Concat(ofA, ofB, []netip.Addr{l.Node(homeRouterC).IPv4(netHomeC), netip.MustParseAddr("239.255.255.250")})},
	}
	forwarding := func() string {
		return c.MustExec(t, "cat", "/proc/sys/net/ipv4/ip_forward", "/proc/sys/net/ipv6/conf/all/forwarding")
	}
	c.MustExec(t, "sh", "-c", "echo 0 >/proc/sys/net/ipv4/ip_forward") // a lab node starts with the container's
	inside := c.Capture(t, "net 100.64.0.0/10")
	athome := l.Node("neighbor").Capture(t, fmt.Sprintf("ip and dst host %v", l.Node("neighbor").IPv4(netHomeC)))

	const allows = `{"ingress": {}, "relay": {}}`
	settings := `{"log_level": "debug", "defaults": {"kill_switch": true, "allow_local_network": true}}`
	if mode == "lan" {
		settings = `{"log_level": "debug", "mode": "lan"}`
	}
	var up *lab.Process // device-c's
	for _, m := range machines {
		space.install(t, m.Node, m.Name, envelope)
		m.sent = m.Capture(t, "outbound and ip and not net 100.64.0.0/10 and not net 127.0.0.0/8")
		if m.Node == c {
			configure(t, c, settings, allows)
			up = startUp(t, c)
			continue
		}
		configure(t, m.Node, `{"log_level": "debug", "defaults": {"kill_switch": true}}`)
		startUp(t, m.Node)
	}
	began := time.Now()
	reaches(t, a, b4, homesMeet)
	t.Logf("device-b is reached %v after the start", time.Since(began))
	for _, m := range machines {
		waitStatus(t, m.Node, mapApplied(version), activeLink("p2p"), health("ok"))
	}

	const size = 1_000_000
	b.Start(t, "socat", "-t", "30", "TCP-LISTEN:5001,reuseaddr,fork", fmt.Sprintf("SYSTEM:head -c %d /dev/zero", size))
	waitListeners(t, b, 5001, 1)
	before := relayedBytes(t, c)
	got, err := execRead(a, time.Minute, "sh", "-c", fmt.Sprintf("socat -u TCP:%v:5001,connect-timeout=20 - | wc -c", b4))
	if strings.TrimSpace(got) != strconv.Itoa(size) {
		t.Fatalf("the download brought %q: %v", got, err)
	}
	lab.Eventually(t, 30*time.Second, func() error {
		if n := relayedBytes(t, c) - before; n < size {
			return fmt.Errorf("the status counts %d bytes relayed of a download of %d", n, size)
		}
		return nil
	})
	sharesTheLink(t, a, b, c, b4)

	// Its own traffic does show there.
	ping(t, a, c4)
	inside.WaitFor(t, 30*time.Second, func(p lab.Packet) bool { return p.Src == a4 && p.Dst == c4 })
	for _, p := range inside.Packets() {
		if p.Src != c4 && p.Dst != c4 {
			t.Fatalf("device-c's own side saw %v", p)
		}
	}
	if ps := athome.Packets(); len(ps) > 0 {
		t.Errorf("%d packets to device-c's home network, the first %v", len(ps), ps[0])
	}
	if got := forwarding(); got != "0\n0\n" {
		t.Errorf("forwarding on device-c is %q now", got)
	}

	for _, m := range machines {
		if m.Node == c && mode == "lan" {
			continue // it has no kill switch
		}
		to := wayOf(t, m.sent, m.network)
		leak(m.Node, m.network, to)
		if n := leaked(m.sent.Packets(), m.network, to); n > 0 {
			t.Errorf("%s sent %d packets of others to the learned address", m.Name, n)
		}
		for _, p := range m.sent.Packets() {
			if !slices.Contains(m.known, p.Dst) {
				t.Fatalf("%s sent %v", m.Name, p)
			}
		}
	}

	next, version := space.build(t)
	putMap(t, b, next)
	for _, m := range machines {
		waitStatusFor(t, m.Node, 3*time.Minute, nil, mapApplied(version))
	}
	reaches(t, a, b4, time.Minute)

	c.MustExec(t, "thinkpol", "disconnect")
	waitStatus(t, c, tunnelStopped)
	silent := c.Capture(t, "outbound and udp")
	unreached(t, a, b4, 45) // longer than a neighbor takes to be found
	if ps := silent.Stop(); len(ps) > 0 {
		t.Errorf("disconnected device-c sent %d packets, the first %v", len(ps), ps[0])
	}
	c.MustExec(t, "thinkpol", "connect")
	again := time.Now()
	reaches(t, a, b4, homesMeet)
	t.Logf("device-b is reached %v after device-c's connect", time.Since(again))

	if err := up.Stop(); err != nil {
		t.Logf("device-c's service: %v", err)
	}
	configure(t, c, settings)
	startUp(t, c)
	st := waitStatus(t, c, mapApplied(version), problem("switch_not_allowed"))
	for _, name := range []string{"ingress", "relay"} {
		if !strings.Contains(fmt.Sprint(st.Health.Rejected), name) {
			t.Errorf("the status doesn't name %s among what config.json rejects: %+v", name, st.Health.Rejected)
		}
	}
	for _, n := range []*lab.Node{a, b} {
		reaches(t, n, c4, homesMeet) // the links are there: it's device-c that doesn't relay
	}
	unreached(t, a, b4, 10)
	if n := relayedBytes(t, c); n > 0 {
		t.Errorf("%d bytes relayed without config.json's yes", n)
	}
}

// homesMeet leaves time for attempts that are lost: thinkpol makes the next after 10 s, and
// each further one after twice as long. Mostly it takes 17 s.
const homesMeet = 4 * time.Minute

// threeHomes are closedHomes where device-c's router opens the ports it is asked for.
func threeHomes(t *testing.T, spec string) (*lab.Lab, *m0Space) {
	t.Helper()
	l, space := closedHomes(t, spec)
	// device-a and device-c have one provider, whose NAT turns nothing around between them.
	openPorts(t, l.Node(homeRouterC), l.Node(deviceC), netHomeC, providerA)
	return l, space
}

// closedHomes are device-a, device-b and device-c, each behind a router of its own, and what
// they find each other by, with the space of lab/maps/<spec>. "neighbor" is another
// machine in device-c's home.
func closedHomes(t *testing.T, spec string) (*lab.Lab, *m0Space) {
	t.Helper()
	l := homes(t, false, lab.NodeSpec{Name: lab.DeviceB, Networks: []string{netHome}, Gateway: homeRouterB},
		lab.NodeSpec{Name: deviceC, Networks: []string{netHomeC}, Gateway: homeRouterC},
		lab.NodeSpec{Name: "neighbor", Networks: []string{netHomeC}, Gateway: homeRouterC})
	inet := l.Node(lab.Internet)
	site := inet.IPv4(lab.NetServers).String()
	inet.Start(t, "labmeet")
	waitListeners(t, inet, 443, 1)
	inet.MustExec(t, "sh", "-c", "echo "+site+" www.example.net >>/etc/hosts")
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys device-a device-b device-c >/dev/null`)
	return l, &m0Space{builder: inet, spec: "/src/lab/maps/" + spec, env: []string{"INTERNET_IPV4=" + site}}
}

// TestTwoHomeRelaysFindAThirdNode: device-b and device-c (lab/maps/p2prelays.yaml) are
// linked before device-a is switched on. Each has the other as a way to device-a, and
// neither has a link to it: they look for it at the meeting place all the same.
func TestTwoHomeRelaysFindAThirdNode(t *testing.T) {
	t.Parallel()
	l, space := threeHomes(t, "p2prelays.yaml")
	a, b, c := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(deviceC)
	b4, a4 := netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")
	envelope, _ := space.build(t)
	for _, n := range []*lab.Node{c, b, a} {
		space.install(t, n, n.Name, envelope)
		configure(t, n, `{"ingress": {}, "relay": {}, "defaults": {"kill_switch": true, "allow_local_network": true}}`)
	}
	startUp(t, c)
	startUp(t, b)
	reaches(t, c, b4, homesMeet)
	startUp(t, a)
	on := time.Now()
	for _, n := range []*lab.Node{c, b} {
		reaches(t, n, a4, 5*time.Minute)
		t.Logf("%s reaches device-a %v after its start", n.Name, time.Since(on))
	}
}

// TestAComputerBesideTheServerIsReached: "neighbor", in device-c's home, is the space's server
// (lab/maps/p2pbeside.yaml), and sees device-c from inside. device-b has a link to
// each of the two, and none of the three routers opens a port.
func TestAComputerBesideTheServerIsReached(t *testing.T) {
	t.Parallel()
	l, space := closedHomes(t, "p2pbeside.yaml")
	server, c, b := l.Node("neighbor"), l.Node(deviceC), l.Node(lab.DeviceB)
	space.builder.MustExec(t, "sh", "-ec", "cd /tmp/m0 && thinkpol keygen -out keys neighbor >/dev/null")
	space.env = append(space.env, "NEIGHBOR_IPV4="+server.IPv4(netHomeC).String())
	envelope, version := space.build(t)
	for _, n := range []*lab.Node{server, c} {
		space.install(t, n, n.Name, envelope)
		configure(t, n, `{"ingress": {}}`)
		startUp(t, n)
	}
	waitStatusFor(t, c, time.Minute, nil, mapApplied(version), activeLink("udp"))
	space.install(t, b, b.Name, envelope)
	startUp(t, b)
	for _, to := range []string{"100.64.0.1", "100.64.0.2"} {
		reaches(t, b, netip.MustParseAddr(to), homesMeet)
	}
}

type homeMachine struct {
	*lab.Node
	network string
	known   []netip.Addr
	sent    *lab.Capture
}

func relayedBytes(t *testing.T, n *lab.Node) uint64 {
	t.Helper()
	bytes, ok := checkStatus(t, n).counter("path.forwarded_bytes")
	if !ok {
		t.Fatalf("%s's status counts nothing relayed", n.Name)
	}
	return bytes
}

// unreached: of that many pings, one a second, none comes back.
func unreached(t *testing.T, from *lab.Node, to netip.Addr, pings int) {
	t.Helper()
	res, err := execResult(from, 2*time.Minute, "ping", "-c", strconv.Itoa(pings), "-W", "1", to.String())
	if err == nil || !pingNoReplyOrRoute(res) {
		t.Errorf("%s still reaches %v: %v\n%s", from.Name, to, err, res.Stdout)
	}
}

// sharesTheLink: device-a and device-c send to device-b at once for as much as goes, both
// over device-c's link to it, and device-c's own gets at least a third of it.
func sharesTheLink(t *testing.T, a, b, c *lab.Node, b4 netip.Addr) {
	t.Helper()
	b.Start(t, "socat", "-u", "TCP-LISTEN:5002,reuseaddr,fork", "SYSTEM:wc -c >/tmp/got.$SOCAT_PEERADDR")
	waitListeners(t, b, 5002, 1)
	done := make(chan error, 2)
	for _, n := range []*lab.Node{a, c} {
		go func() {
			_, err := execResult(n, time.Minute, "sh", "-c", fmt.Sprintf("timeout 12 cat /dev/zero | socat -u - TCP:%v:5002,connect-timeout=10", b4))
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	got := func(from string) int {
		n := 0
		lab.Eventually(t, 30*time.Second, func() (err error) {
			out, err := execRead(b, pollTimeout, "cat", "/tmp/got."+from)
			if err == nil {
				n, err = strconv.Atoi(strings.TrimSpace(out))
			}
			return err
		})
		return n
	}
	others, own := got("100.64.0.2"), got("100.64.0.1")
	t.Logf("in 12 s device-c sent %d bytes of its own beside %d it relayed", own, others)
	if own < (own+others)/3 {
		t.Errorf("device-c's own traffic got %d bytes beside %d it relayed", own, others)
	}
}
