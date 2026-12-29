//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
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

// TestAMembersMachineIsTheExit: device-c's internet traffic leaves by device-a, at which
// somebody works: in mode tunnel, its own traffic leaving by server-1, in mode LAN, and by an
// egress interface. Docker's rules are there, whose policy drops what is forwarded. device-c
// reaches neither the machine nor its home, where device-b is.
func TestAMembersMachineIsTheExit(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]memberExit{
		"tunnel":    {mode: "tunnel"},
		"lan":       {mode: "lan"},
		"interface": {mode: "tunnel", byInterface: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.run(t)
		})
	}
}

type memberExit struct {
	mode        string
	byInterface bool
}

// dockers are the rules that a machine with Docker has, as far as they are in anybody's way.
const dockers = `table ip filter {
	chain FORWARD {
		type filter hook forward priority filter; policy drop;
	}
}
`

func (c memberExit) run(t *testing.T) {
	const devC, program, own, reapply = "device-c", 8080, 5001, "THINKPOL_LAB_KILL_SWITCH_REAPPLY=1s"
	const named = "203.0.113.80" // what every name is at
	l := lab.Start(t, lab.Standard().
		With(lab.NodeSpec{Name: devC, Networks: []string{lab.NetServers}, Gateway: lab.Router},
			lab.NodeSpec{Name: provider, Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true}).
		Only(lab.Router, lab.DeviceA, lab.DeviceB, devC, lab.Server1, lab.Internet, provider))
	router, server, inet := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.Internet)
	exit, home, member := l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(devC)
	site, machine := inet.IPv4(lab.NetServers), exit.IPv4(lab.NetDevices)
	seen, iface := machine, exit.Interface(lab.NetDevices)
	settings := fmt.Sprintf(`{"mode": %q, "defaults": {"kill_switch": %v}, "egress": {"dns_upstream": ["%s"]}}`, c.mode, c.mode == "tunnel", site)
	makeInterface := func() {}
	if c.byInterface {
		seen, iface = l.Node(provider).IPv4(lab.NetServers), "wg0"
		makeInterface = startProvider(t, l.Node(provider), exit)
		makeInterface()
		settings = fmt.Sprintf(`{"defaults": {"kill_switch": true}, "egress": {"interface": "wg0", "dns_upstream": ["%s"]}}`, site)
	}

	inet.WriteFile(t, "/tmp/site.conf", []byte(addressSite))
	inet.MustExec(t, "sh", "-ec", "mkdir /tmp/site && head -c 300000 /dev/urandom > /tmp/site/file && nginx -c /tmp/site.conf")
	inet.Start(t, "socat", fmt.Sprintf("TCP-LISTEN:%d,reuseaddr,fork", own), "SYSTEM:echo $SOCAT_PEERADDR")
	names := inet.Start(t, "labdns", "-listen", ":53", "-a", named, "-aaaa", foreignAAAA)
	waitLog(t, names, "listening on :53/udp")
	exit.WriteFile(t, "/tmp/docker.nft", []byte(dockers))
	exit.MustExec(t, "sh", "-ec", `nft -f /tmp/docker.nft; sysctl -qw net.ipv4.ping_group_range="0 2147483647"`)
	for _, n := range []*lab.Node{exit, home} {
		n.Start(t, "socat", fmt.Sprintf("TCP6-LISTEN:%d,ipv6only=0,reuseaddr,fork", program), "SYSTEM:echo here")
		waitListeners(t, n, program, 1)
		if ok, err := tcpReaches(inet, n.IPv4(lab.NetDevices), program, 5); !ok {
			t.Fatalf("no way to the program on %s: %v", n.Name, err)
		}
	}
	network := func() string {
		return exit.MustExec(t, "sh", "-c", "nft list table ip filter; cat /proc/sys/net/ipv4/ip_forward /proc/sys/net/ipv6/conf/all/forwarding")
	}
	before := network()

	space := newM0Space(t, router, server)
	router.MustExec(t, "sh", "-ec", "cd /tmp/m0 && thinkpol keygen -out keys "+devC)
	space.spec = "/tmp/m0/spec.yaml"
	router.WriteFile(t, space.spec, fmt.Appendf(nil, `space: {name: home, ipv4: 100.64.0.0/10}
nodes:
  - {name: device-a, egress: true, exit: server}
  - {name: device-c}
  - name: server-1
    lan: false
    tunnel: false
    endpoints: ["udp://%s:4500"]
    ingress: true
    relay: true
    egress: true
paths:
  - [device-a, server-1]
  - [device-c, server-1]
  - [device-c, server-1, device-a]
rules:
  - domain-suffix:direct.test -> direct
  - default -> chain:home
chains:
  - {name: home, exit_node: device-a}
  - {name: server, exit_node: server-1}
`, server.IPv4(lab.NetServers)))
	envelope, version := space.build(t)
	up := map[*lab.Node]*lab.Process{}
	for _, n := range []*lab.Node{server, exit, member} {
		space.install(t, n, n.Name, envelope)
	}
	allowed := egressTo(netip.PrefixFrom(site, 24).Masked())
	configure(t, server, allowed)
	configure(t, exit, allowed, settings)
	for _, n := range []*lab.Node{exit, member} {
		n.WriteFile(t, "/etc/resolv.conf", osResolvConf(site))
	}
	for _, n := range []*lab.Node{server, exit, member} {
		up[n] = startUpEnv(t, n, reapply)
	}
	waitStatus(t, exit, mapApplied(version), uplink(iface, true, false))
	waitStatus(t, member, mapApplied(version))
	ownWay := machine // in mode LAN
	if c.mode == "tunnel" {
		ownWay = server.IPv4(lab.NetServers)
	}
	around := router.Capture(t, fmt.Sprintf("host %s and tcp port %d", machine, own)) // its own traffic, not in the tunnel
	home4 := router.Capture(t, fmt.Sprintf("host %s", home.IPv4(lab.NetDevices)))

	url := "http://" + site.String() + "/"
	works := func(when string) {
		t.Helper()
		lab.Eventually(t, 60*time.Second, func() error {
			_, out, err := curlFrom(member, 5*time.Second, url)
			if strings.TrimSpace(out) != seen.String() {
				return fmt.Errorf("%s: the site sees %q (%v), want %s", when, out, err, seen)
			}
			return nil
		})
		mustResolve(t, member, strings.ReplaceAll(when, " ", "-")+".example.net", false, named)
		lab.Eventually(t, 60*time.Second, func() error {
			out, err := execRead(exit, 30*time.Second, "socat", "-u", fmt.Sprintf("TCP:%s:%d,connect-timeout=20", site, own), "-")
			if got := strings.TrimSpace(out); err != nil || got != ownWay.String() {
				return fmt.Errorf("%s: the machine itself is seen as %q (%v), want %s", when, got, err, ownWay)
			}
			return nil
		})
	}
	gone := func(when string) {
		t.Helper()
		if connected, out, err := curlFrom(member, 3*time.Second, url); connected || err != nil {
			t.Errorf("%s: the site answers %q, %v", when, out, err)
		}
	}
	none := func(when string) {
		t.Helper()
		lab.Eventually(t, 5*time.Second, func() error {
			if out, err := execResult(exit, execTimeout, "pgrep", "-u", fmt.Sprint(supervisor.OutletUID)); err == nil {
				return fmt.Errorf("%s: the outlet lives on: %s", when, out.Stdout)
			}
			return nil
		})
	}
	works("at first")
	ping(t, member, site)
	// A site address would mean nothing to a member, and does here.
	at, _ := space.overlay(1)
	mustAsk(t, member, at, "www.direct.test", "NOERROR "+named)
	if a, err := resolve(exit, "www.direct.test", false); err != nil || (a == named) == (c.mode == "tunnel") {
		t.Errorf("the machine itself has the site at %s, %v", a, err)
	}
	if _, out, err := curlFrom(member, 60*time.Second, "-o", "/dev/null", "-w", "%{size_download}", url+"file"); out != "300000" {
		t.Errorf("a 300 KB download brought %s bytes, %v", out, err)
	}
	for _, line := range strings.Split(names.Output(), "\n") {
		if strings.Contains(line, "query at-first") && !strings.Contains(line, "from "+seen.String()+":") {
			t.Errorf("the resolver saw %q", line)
		}
	}
	for what, to := range map[string]string{
		"the machine": machine.String(), "its neighbour": home.IPv4(lab.NetDevices).String(), "its router": router.IPv4(lab.NetDevices).String(),
		"another private network": "10.20.30.40", "a cloud's metadata": "169.254.169.254", "IPv6 without any": "2606:4700::1111",
	} {
		out, err := execResult(member, 20*time.Second, "curl", "-g", "-s", "--max-time", "10", "-w", "time_total=%{time_total}\n", "http://"+netip.AddrPortFrom(netip.MustParseAddr(to), program).String()+"/")
		if took, ok := curlTook(out.Stdout); err == nil || !ok || out.ExitCode != 7 || took > 5*time.Second {
			t.Errorf("%s: %v after %v, want a refusal at once: %+v", what, err, took, out)
		}
	}
	noPing(t, member, "-c", "2", "-W", "1", machine.String())
	noPing(t, member, "-c", "2", "-W", "1", home.IPv4(lab.NetDevices).String())
	if after := network(); after != before {
		t.Errorf("the machine's network was\n%s\nis\n%s", before, after)
	}

	if c.byInterface {
		direct := router.Capture(t, fmt.Sprintf("host %s and host %s", machine, site))
		exit.MustExec(t, "ip", "link", "del", "wg0")
		waitStatus(t, exit, uplink("", false, false))
		gone("without the interface")
		makeInterface()
		works("with it again")
		if err := direct.Complete(); err != nil {
			t.Fatal(err)
		}
		if got := direct.Stop(); len(got) > 0 {
			t.Errorf("%d packets between the machine and the site by its uplink, the first %s -> %s", len(got), got[0].Src, got[0].Dst)
		}
	}

	exit.MustExec(t, "pkill", "-KILL", "-f", "thinkpol up")
	<-up[exit].Done()
	none("killed")
	gone("killed")
	if c.mode == "tunnel" { // the kill switch stays, and lets the outlet's user out for 30 s at most
		lab.Eventually(t, 40*time.Second, func() error {
			res, err := execResult(exit, execTimeout, "setpriv", "--reuid", fmt.Sprint(supervisor.OutletUID), "--clear-groups",
				"nc", "-z", "-w", "2", "-s", machine.String(), site.String(), "80")
			if err == nil {
				return fmt.Errorf("its user gets out: %+v", res)
			}
			return nil
		})
	}
	up[exit] = startUpEnv(t, exit, reapply)
	works("started again")
	exit.MustExec(t, "thinkpol", "disconnect")
	none("disconnected")
	gone("disconnected")
	exit.MustExec(t, "thinkpol", "connect")
	works("connected again")
	if c.mode == "tunnel" {
		if err := around.Complete(); err != nil {
			t.Fatal(err)
		}
		if got := around.Stop(); len(got) > 0 {
			t.Errorf("%d packets of the machine's own went around its tunnel, the first to %s", len(got), got[0].Dst)
		}
	}
	if err := up[exit].Stop(); err != nil {
		t.Errorf("thinkpol up on the exit: %v\n%s", err, up[exit].Output())
	}
	gone("stopped")
	none("stopped")
	if after := network(); after != before {
		t.Errorf("the machine's network was\n%s\nis\n%s", before, after)
	}
	if err := home4.Complete(); err != nil {
		t.Fatal(err)
	}
	for _, p := range home4.Stop() {
		if p.Src == machine || p.Src == seen {
			t.Errorf("a packet for the neighbour, from %s to port %d", p.Src, p.DstPort)
		}
	}
}
