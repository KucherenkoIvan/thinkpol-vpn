//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// siteDockers are the rules that Docker makes for docker0.
const siteDockers = `table ip nat {
	chain POSTROUTING {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr 172.30.0.0/24 oifname != "docker0" masquerade
	}
}
table ip filter {
	chain FORWARD {
		type filter hook forward priority filter; policy drop;
		oifname "docker0" ct state related,established accept
		iifname "docker0" oifname != "docker0" accept
	}
}
`

// TestAComputerRoutesByASitesName: every name is at one address, which no list
// has. By the space's rules what is under direct.test goes direct, but in.direct.test, and the
// rest by server-1. The member's own list turns two of them round. The kill switch is on, and
// Docker is there.
func TestAComputerRoutesByASitesName(t *testing.T) {
	t.Parallel()
	const kept, turned, inside, other = "www.direct.test", "turned.direct.test", "in.direct.test", "www.other.test"
	l := lab.Start(t, lab.Standard().Only(lab.Router, lab.DeviceA, lab.Server1, lab.Internet))
	router, server, inet, dev := l.Node(lab.Router), l.Node(lab.Server1), l.Node(lab.Internet), l.Node(lab.DeviceA)
	site4, site6, resolver := netip.MustParseAddr("203.0.113.80"), netip.MustParseAddr("2001:db8:f::80"), inet.IPv4(lab.NetServers)
	inet.MustExec(t, "ip", "addr", "add", site4.String()+"/32", "dev", "lo")
	inet.MustExec(t, "ip", "addr", "add", site6.String()+"/128", "dev", "lo")
	router.MustExec(t, "ip", "route", "add", site4.String(), "via", resolver.String())
	router.MustExec(t, "ip", "-6", "route", "add", site6.String(), "via", inet.IPv6(lab.NetServers).String())

	inet.WriteFile(t, "/tmp/site.conf", []byte(addressSite))
	inet.MustExec(t, "sh", "-ec", "mkdir /tmp/site && head -c 30000000 /dev/zero > /tmp/site/file && nginx -c /tmp/site.conf")
	names := inet.Start(t, "labdns", "-listen", ":53", "-a", site4.String(), "-aaaa", site6.String())
	waitLog(t, names, "listening on :53/udp")

	space := newM0Space(t, router, server)
	space.spec = "/tmp/m0/spec.yaml"
	router.WriteFile(t, space.spec, fmt.Appendf(nil, `space: {name: home, ipv4: 100.64.0.0/10}
nodes:
  - {name: device-a}
  - name: server-1
    lan: false
    tunnel: false
    endpoints: ["udp://%s:4500"]
    ingress: true
    egress: true
paths:
  - [device-a, server-1]
rules:
  - local -> direct
  - domain:in.direct.test -> chain:out
  - domain-suffix:direct.test -> direct
  - default -> chain:out
chains:
  - {name: out, exit_node: server-1}
`, server.IPv4(lab.NetServers)))
	envelope, version := space.build(t)
	for _, n := range []*lab.Node{server, dev} {
		space.install(t, n, n.Name, envelope)
	}
	configure(t, server, egressTo(netip.PrefixFrom(resolver, 24).Masked()), fmt.Sprintf(`{"egress": {"dns_upstream": ["%s"]}}`, resolver))
	configure(t, dev, `{"defaults": {"kill_switch": true}}`)
	dev.WriteFile(t, "/etc/resolv.conf", osResolvConf(resolver))
	dev.WriteFile(t, "/tmp/docker.nft", []byte(siteDockers))
	dev.MustExec(t, "sh", "-ec", `nft -f /tmp/docker.nft
sysctl -qw net.ipv4.ip_forward=1
ip netns add container
ip link add docker0 type veth peer name eth0 netns container
ip addr add 172.30.0.1/24 dev docker0
ip link set docker0 up
ip -n container link set eth0 up
ip -n container addr add 172.30.0.2/24 dev eth0
ip -n container route add default via 172.30.0.1`)
	startUp(t, server)
	up := startUpEnv(t, dev, "THINKPOL_LAB_KILL_SWITCH_REAPPLY=1s")
	healthy := func(st nodeStatus) error {
		if st.hasProblem("entries_skipped") {
			return fmt.Errorf("a rule by name isn't followed")
		}
		return nil
	}
	waitStatus(t, dev, mapApplied(version), routeTableEnforced, linkUp, healthy)
	physical := router.Capture(t, fmt.Sprintf("net 240.0.0.0/5 or net 2001:2::/48 or (tcp and (host %s or host %s))", dev.IPv4(lab.NetDevices), dev.IPv6(lab.NetDevices)))

	own, exits := [2]string{dev.IPv4(lab.NetDevices).String(), dev.IPv6(lab.NetDevices).String()}, [2]string{server.IPv4(lab.NetServers).String()} // which has no IPv6 of its own
	sees := func(when, url string, args []string, want string) {
		t.Helper()
		lab.Eventually(t, 30*time.Second, func() error {
			res, err := execResult(dev, execTimeout, append(args, "curl", "-g", "-sS", "--max-time", "10", url)...)
			if got := strings.TrimSpace(res.Stdout); got != want {
				return fmt.Errorf("%s: %s sees %q (%v %s), want %s", when, url, got, err, res.Stderr, want)
			}
			return nil
		})
	}
	goes := func(when, name string, want [2]string) {
		t.Helper()
		for i := range want {
			if want[i] == "" {
				continue
			}
			a, err := resolve(dev, name, i == 1)
			if err != nil {
				t.Fatalf("%s: %s: %v", when, name, err)
			}
			url := "http://" + netip.AddrPortFrom(netip.MustParseAddr(a), 80).String()
			sees(when+", "+name, url, nil, want[i])
			if i == 0 {
				sees(when+", from a container, "+name, url, []string{"ip", "netns", "exec", "container"}, want[i])
			}
		}
	}
	thinkpol := func(args ...string) { t.Helper(); dev.MustExec(t, append([]string{"thinkpol"}, args...)...) }

	for name, want := range map[string][2]string{kept: own, turned: own, inside: exits, other: exits} {
		goes("by the space's rules", name, want)
	}
	sees("the address itself", "http://"+site4.String(), nil, exits[0])
	at, _ := space.overlay(2)
	mustAsk(t, dev, at, kept, "NOERROR "+site4.String()) // a server's resolver has no site addresses

	thinkpol("address", turned, "tunnel")
	thinkpol("address", inside, "direct")
	for name, want := range map[string][2]string{kept: own, turned: exits, inside: own, other: exits} {
		goes("by the member's own", name, want)
	}
	thinkpol("address", turned, "remove")
	goes("without the member's own", turned, own)
	thinkpol("address", site4.String(), "tunnel")
	goes("by the member's own for its address", kept, exits)
	thinkpol("address", site4.String(), "direct")
	goes("by the member's own for its address", inside, [2]string{own[0]})
	thinkpol("address", site4.String(), "remove")

	// A download goes on while its site's rule changes.
	download := func(name string) (*lab.Process, uint16) {
		t.Helper()
		p := dev.Start(t, "curl", "-4", "-sS", "--limit-rate", "50k", "--speed-limit", "1", "--speed-time", "3", "-o", "/dev/null", "-w", "%{local_port} %{size_download}", "http://"+name+"/file")
		got := physical.WaitFor(t, 20*time.Second, func(p lab.Packet) bool {
			return p.Dst == site4 && p.DstPort == 80 && strings.Contains(string(p.Payload), "GET /file") && strings.Contains(string(p.Payload), "Host: "+name)
		})
		return p, got.SrcPort
	}
	p, port := download(kept)
	thinkpol("address", kept, "tunnel")
	changed := time.Now()
	<-p.Done()
	if out := p.Output(); strings.Contains(out, " 30000000") {
		t.Errorf("the download went on: %s", out)
	}
	goes("after a change", kept, exits)
	if err := physical.Complete(); err != nil {
		t.Fatal(err)
	}
	for _, p := range physical.Packets() {
		if p.Dst == site4 && p.SrcPort == port && p.Time.After(changed.Add(time.Second)) {
			t.Errorf("a packet of it leaves %v after the change", p.Time.Sub(changed))
			break
		}
	}
	thinkpol("address", kept, "remove")
	goes("changed back", kept, own)

	given, err := resolve(dev, kept, false)
	if err != nil {
		t.Fatal(err)
	}
	p, _ = download(kept)
	dev.MustExec(t, "pkill", "-KILL", "-f", "thinkpol up")
	<-up.Done()
	<-p.Done()
	if out := p.Output(); strings.Contains(out, " 30000000") {
		t.Errorf("the download outlived the agent: %s", out)
	}
	for _, to := range []string{given, "240.0.0.77", site4.String()} {
		if connected, out, err := curlFrom(dev, 3*time.Second, "http://"+to+"/"); connected || err != nil {
			t.Errorf("without the agent %s answers %q, %v", to, out, err)
		}
	}
	startUpEnv(t, dev, "THINKPOL_LAB_KILL_SWITCH_REAPPLY=1s")
	waitStatus(t, dev, mapApplied(version), routeTableEnforced, linkUp, healthy)
	goes("started again", kept, own)
	goes("started again", inside, own)

	if err := physical.Complete(); err != nil {
		t.Fatal(err)
	}
	ranges := []netip.Prefix{netip.MustParsePrefix("240.0.0.0/5"), netip.MustParsePrefix("2001:2::/48")}
	for _, p := range physical.Stop() {
		for _, r := range ranges {
			if r.Contains(p.Src) || r.Contains(p.Dst) {
				t.Fatalf("a site's address on the physical network: %s -> %s", p.Src, p.Dst)
			}
		}
	}
}
