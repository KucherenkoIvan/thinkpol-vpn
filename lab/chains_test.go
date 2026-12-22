//go:build lab

package lab_test

import (
	"bytes"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const (
	serverRU  = "server-ru"
	serverMid = "server-mid"
	serverNL  = "server-nl"
	serverDE  = "server-de"
)

// TestChains runs lab/maps/chains.yaml on slow, lossy links: device-a's
// traffic leaves at server-nl, behind two relays, and at server-de at the
// same time, names included. Whatever happens, server-nl killed included, no
// packet of a chain leaves anywhere but at its exit.
func TestChains(t *testing.T) {
	t.Parallel()
	t0 := time.Now()
	lap := func(w string) { t.Logf("LAP %s %v", w, time.Since(t0).Round(100*time.Millisecond)) }
	server := func(name string) lab.NodeSpec {
		return lab.NodeSpec{Name: name, Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true}
	}
	l := lab.Start(t, lab.Upstream().With(server(serverRU), server(serverMid), server(serverNL), server(serverDE)).
		Only(lab.Router, lab.DeviceA, serverRU, serverMid, serverNL, serverDE, lab.Internet, lab.Camouflage))
	devA, inet, mid, nl := l.Node(lab.DeviceA), l.Node(lab.Internet), l.Node(serverMid), l.Node(serverNL)
	servers := []*lab.Node{l.Node(serverRU), mid, nl, l.Node(serverDE)}

	lap("started")
	// The internet's addresses aren't private, which an exit would refuse.
	addr := netip.MustParseAddr
	resolver := addr("203.0.113.1")
	sites := []struct {
		chain    string
		v4, v6   netip.Addr
		exits    [2]netip.Addr
		exitNode *lab.Node
	}{
		{"nl", addr("203.0.113.80"), addr("2001:db8:5::80"), [2]netip.Addr{addr("203.0.113.3"), addr("2001:db8:5::3")}, nl},
		{"de", addr("203.0.113.90"), addr("2001:db8:5::90"), [2]netip.Addr{addr("203.0.113.4"), addr("2001:db8:5::4")}, l.Node(serverDE)},
	}
	unavailable := addr("203.0.113.100")
	addAddrs := func(n *lab.Node, addrs ...netip.Addr) {
		for _, a := range addrs {
			bits := "/24"
			if a.Is6() {
				bits = "/64"
			}
			args := []string{"ip", "addr", "add", a.String() + bits, "dev", n.Interface(lab.NetServers)}
			if a.Is6() {
				args = append(args, "nodad")
			}
			n.MustExec(t, args...)
		}
	}
	gateway6 := addr("2001:db8:5::1")
	addAddrs(inet, resolver, gateway6, unavailable)
	for _, s := range sites {
		addAddrs(inet, s.v4, s.v6)
		addAddrs(s.exitNode, s.exits[0], s.exits[1])
		s.exitNode.MustExec(t, "ip", "-6", "route", "replace", "default", "via", gateway6.String(), "dev", s.exitNode.Interface(lab.NetServers))
	}
	const marker = "seen-only-at-the-exit"
	inet.MustExec(t, "sh", "-ec", "echo "+marker+" > /var/www/html/index.html && head -c 300000 /dev/zero > /var/www/html/big && nginx")
	inet.Start(t, "socat", "-t", "30", "TCP6-LISTEN:5001,ipv6only=0,reuseaddr,fork", "SYSTEM:wc -c")
	names := inet.Start(t, "labdns", "-listen", ":5353", "-a", foreignA, "-aaaa", foreignAAAA)
	waitLog(t, names, "listening on :5353/udp")

	space := &m0Space{builder: inet, spec: "/src/lab/maps/chains.yaml", env: []string{
		"RU_IPV4=" + servers[0].IPv4(lab.NetServers).String(), "MID_IPV4=" + mid.IPv4(lab.NetServers).String(),
		"NL_IPV4=" + nl.IPv4(lab.NetServers).String(), "DE_IPV4=" + servers[3].IPv4(lab.NetServers).String(),
		"CAMOUFLAGE_IPV4=" + lab.StartCamouflage(t, l)[0].Addr().String(),
	}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		thinkpol dev keygen space -out keys >/dev/null
		thinkpol dev keygen node -out keys server-ru server-mid server-nl server-de server-us device-a >/dev/null`)
	lap("keys")
	envelope, version := space.build(t)

	badNetwork := func(n *lab.Node, networks ...string) {
		for _, network := range networks {
			n.MustExec(t, "tc", "qdisc", "add", "dev", n.Interface(network), "root", "netem", "delay", "10ms", "loss", "0.5%", "rate", "20mbit")
		}
	}
	badNetwork(l.Node(lab.Router), lab.NetDevices, lab.NetServers)
	// What udp's default link MTU counts on (1460 in IPv6 terms) and no more.
	mid.MustExec(t, "ip", "link", "set", mid.Interface(lab.NetServers), "mtu", "1440")
	up := map[*lab.Node]*lab.Process{}
	for _, n := range servers {
		badNetwork(n, lab.NetServers)
		space.install(t, n, n.Name, envelope)
		configure(t, n, egressTo(netip.PrefixFrom(n.IPv4(lab.NetServers), 24).Masked()),
			fmt.Sprintf(`{"server": {"egress": {"dns_upstream": ["%s:5353"]}}}`, resolver))
		up[n] = startUp(t, n)
	}
	lap("servers up")
	space.install(t, devA, "device-a", envelope)
	devA.WriteFile(t, stateDir+"/device.json", []byte(fmt.Sprintf(`{"rules": ["cidr:%s/32 -> chain:us", "domain-suffix:us.test -> chain:us"]}`, unavailable)))
	devA.MustExec(t, "chmod", "600", stateDir+"/device.json")
	devA.WriteFile(t, "/etc/resolv.conf", osResolvConf(resolver))

	device := devA.Capture(t, "")
	relay := mid.Capture(t, "")
	internet := inet.Capture(t, "dst port 80 or dst port 5353 or dst port 53 or icmp or icmp6")
	up[devA] = startUp(t, devA)
	waitStatus(t, devA, mapApplied(version))
	waitLog(t, up[devA], "the system resolves through the node")

	fetch := func(a netip.Addr, path string, timeout time.Duration) (bool, string) {
		t.Helper()
		connected, out, err := curlFrom(devA, timeout, "-g", "http://"+netip.AddrPortFrom(a, 80).String()+path)
		if err != nil {
			t.Fatal(err)
		}
		return connected, out
	}
	const blocked = 3 * time.Second // the captures show what leaves after it
	works := func(site netip.Addr) {
		t.Helper()
		lab.Eventually(t, 60*time.Second, func() error {
			if ok, out := fetch(site, "/", 10*time.Second); !ok || strings.TrimSpace(out) != marker {
				return fmt.Errorf("%s: %q", site, out)
			}
			return nil
		})
	}
	lap("device up")
	for _, s := range sites {
		works(s.v4)
		works(s.v6)
		mustResolve(t, devA, "www."+s.chain+".test", false, foreignA)
		mustResolve(t, devA, "www."+s.chain+".test", true, foreignAAAA)
		// Full-size packets both ways: the device's first link carries larger
		// ones than the links behind it.
		for _, a := range []netip.Addr{s.v4, s.v6} {
			if ok, out := fetch(a, "/big", 10*time.Second); !ok || len(out) != 300_000 {
				t.Errorf("a 300 KB download from %s brought %d bytes", a, len(out))
			}
			res, err := execResult(devA, 40*time.Second, "sh", "-c", "head -c 300000 /dev/zero | timeout 30 socat -t 30 - TCP:"+netip.AddrPortFrom(a, 5001).String())
			if strings.TrimSpace(res.Stdout) != "300000" {
				t.Errorf("a 300 KB upload to %s: %q arrived, %v", a, res.Stdout, err)
			}
		}
	}

	lap("transfers")
	if ok, out := fetch(unavailable, "/", blocked); ok {
		t.Errorf("a rule naming a chain the device doesn't have let its traffic through: %q", out)
	}
	wantNoAnswer(t, devA, "www.us.test", "a name of a chain the device doesn't have")
	if st, err := readStatus(devA, execTimeout); err != nil || !st.hasProblem("rule_chain_unavailable") {
		t.Errorf("status doesn't say a rule names a chain the device doesn't have: %v, %v", st.Health, err)
	}

	lap("blocked")
	nl.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
	<-up[nl].Done()
	for _, a := range []netip.Addr{sites[0].v4, sites[0].v6} {
		if ok, out := fetch(a, "/", blocked); ok {
			t.Errorf("%s answered with its exit dead: %q", a, out)
		}
	}
	wantNoAnswer(t, devA, "down.nl.test", "a name of a chain whose exit is dead")
	lap("dead checked")
	works(sites[1].v4)
	works(sites[1].v6)
	mustResolve(t, devA, "up.de.test", false, foreignA)
	lap("de works")
	waitStatusFor(t, devA, exitNoHandshakeBound(), nil, problem("exit_no_handshake"))

	lap("no handshake")
	up[nl] = startUp(t, nl)
	works(sites[0].v4)
	works(sites[0].v6)
	mustResolve(t, devA, "again.nl.test", false, foreignA)

	lap("nl back")
	for _, c := range []*lab.Capture{device, relay, internet} {
		if err := c.Complete(); err != nil {
			t.Fatal(err)
		}
	}
	entries := map[netip.Addr]bool{servers[0].IPv4(lab.NetServers): true, servers[3].IPv4(lab.NetServers): true}
	outside := func(a netip.Addr) bool {
		return netip.MustParsePrefix("203.0.113.0/24").Contains(a) || netip.MustParsePrefix("2001:db8:5::/64").Contains(a)
	}
	for _, p := range device.Stop() {
		if p.Network == lab.NetDevices && p.Outgoing && !entries[p.Dst] && (outside(p.Dst) || p.DstPort != 0) {
			t.Errorf("device-a sent %v:%d a packet around its chains", p.Dst, p.DstPort)
		}
	}

	relayed := map[netip.Addr]int{}
	for _, p := range relay.Stop() {
		if p.Network != lab.NetServers || p.Dst.IsMulticast() {
			continue // neighbour discovery on the shared network
		}
		relayed[p.Src]++
		if outside(p.Src) || outside(p.Dst) || bytes.Contains(p.Payload, []byte(marker)) || bytes.Contains(p.Payload, []byte("\x02nl\x04test")) {
			t.Errorf("the middle relay saw plaintext: %v → %v:%d", p.Src, p.Dst, p.DstPort)
		}
	}
	if relayed[servers[0].IPv4(lab.NetServers)] < 100 || relayed[nl.IPv4(lab.NetServers)] < 100 {
		t.Errorf("the middle relay carried %v packets: the capture proves nothing", relayed)
	}

	left := map[string]map[netip.Addr]int{}
	saw := func(what string, src netip.Addr) {
		if left[what] == nil {
			left[what] = map[netip.Addr]int{}
		}
		left[what][src]++
	}
	for _, p := range internet.Stop() {
		if !p.Outgoing && outside(p.Dst) && p.DstPort != 5353 && !p.Src.IsLinkLocalUnicast() {
			saw(p.Dst.String(), p.Src)
		}
	}
	for _, line := range strings.Split(names.Output(), "\n") {
		if f := strings.Fields(line); len(f) > 4 && f[0] == "query" {
			labels := strings.Split(strings.TrimSuffix(f[1], "."), ".")
			saw("names in "+strings.Join(labels[max(0, len(labels)-2):], "."), netip.MustParseAddrPort(f[4]).Addr().Unmap())
		}
	}
	want := map[string]netip.Addr{}
	for _, s := range sites {
		want[s.v4.String()], want[s.v6.String()], want["names in "+s.chain+".test"] = s.exits[0], s.exits[1], s.exits[0]
	}
	for what, src := range want {
		t.Logf("%s: chain exit %s, left at %v", what, src, left[what])
		if left[what][src] == 0 {
			t.Errorf("nothing for %s left at %s", what, src)
		}
	}
	for what, from := range left {
		for src := range from {
			if src != want[what] {
				t.Errorf("%s left at %s, want %v only", what, src, want[what])
			}
		}
	}
	lap("judged")
	for n, p := range up {
		if err := p.Stop(); err != nil {
			t.Errorf("%s: thinkpol up exited with %v:\n%s", n.Name, err, p.Output())
		}
	}
	lap("end")
}
