//go:build lab

package lab_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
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

func server(name string) lab.NodeSpec {
	return lab.NodeSpec{Name: name, Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true}
}

// via: a device's internet traffic goes through relay, a node id, now ("": it has
// no way).
func via(relay string) statusCheck {
	return func(st nodeStatus) error {
		if st.Reach == nil || st.Reach.Via != relay {
			return fmt.Errorf("reach %+v, want via %q", st.Reach, relay)
		}
		return nil
	}
}

// TestChains runs lab/maps/chains.yaml: device-a's
// traffic leaves at server-nl, behind two relays, and at server-de at the
// same time, names included. Whatever happens, server-nl killed included, no
// packet of a chain leaves anywhere but at its exit.
func TestChains(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Upstream().With(server(serverRU), server(serverMid), server(serverNL), server(serverDE)).
		Only(lab.Router, lab.DeviceA, serverRU, serverMid, serverNL, serverDE, lab.Internet, lab.Camouflage))
	devA, inet, mid, nl := l.Node(lab.DeviceA), l.Node(lab.Internet), l.Node(serverMid), l.Node(serverNL)
	servers := []*lab.Node{l.Node(serverRU), mid, nl, l.Node(serverDE)}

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
	envelope, version := space.build(t)

	// What udp's default link MTU counts on (1460 in IPv6 terms) and no more.
	mid.MustExec(t, "ip", "link", "set", mid.Interface(lab.NetServers), "mtu", "1440")
	up := map[*lab.Node]*lab.Process{}
	for _, n := range servers {
		space.install(t, n, n.Name, envelope)
		configure(t, n, egressTo(netip.PrefixFrom(n.IPv4(lab.NetServers), 24).Masked()),
			fmt.Sprintf(`{"server": {"egress": {"dns_upstream": ["%s:5353"]}}}`, resolver))
		up[n] = startUp(t, n)
	}
	space.install(t, devA, "device-a", envelope)
	configure(t, devA, fmt.Sprintf(`{"device": {"defaults": {"routing_rules": ["cidr:%s/32 -> chain:us", "domain-suffix:us.test -> chain:us"]}}}`, unavailable))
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

	if ok, out := fetch(unavailable, "/", blocked); ok {
		t.Errorf("a rule naming a chain the device doesn't have let its traffic through: %q", out)
	}
	wantNoAnswer(t, devA, "www.us.test", "a name of a chain the device doesn't have")
	if st, err := readStatus(devA, execTimeout); err != nil || !st.hasProblem("rule_chain_unavailable") {
		t.Errorf("status doesn't say a rule names a chain the device doesn't have: %v, %v", st.Health, err)
	}

	nl.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
	<-up[nl].Done()
	for _, a := range []netip.Addr{sites[0].v4, sites[0].v6} {
		if ok, out := fetch(a, "/", blocked); ok {
			t.Errorf("%s answered with its exit dead: %q", a, out)
		}
	}
	wantNoAnswer(t, devA, "down.nl.test", "a name of a chain whose exit is dead")
	works(sites[1].v4)
	works(sites[1].v6)
	mustResolve(t, devA, "up.de.test", false, foreignA)
	waitStatusFor(t, devA, exitNoHandshakeBound(), nil, problem("exit_no_handshake"), via(""))

	up[nl] = startUp(t, nl)
	works(sites[0].v4)
	works(sites[0].v6)
	mustResolve(t, devA, "again.nl.test", false, foreignA)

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
	for n, p := range up {
		if err := p.Stop(); err != nil {
			t.Errorf("%s: thinkpol up exited with %v:\n%s", n.Name, err, p.Output())
		}
	}
}

// TestAChainSwitchesUnderATransfer runs lab/maps/failover.yaml. A TCP
// transfer goes on through the second entry when the first is killed, and
// when the first is up but cut from the relay behind it; the chain returns to
// the first after. In between, an idle device sends nothing but its links'
// own probes.
func TestAChainSwitchesUnderATransfer(t *testing.T) {
	t.Parallel()
	t.Run("the entry killed during an upload", func(t *testing.T) {
		t.Parallel()
		k := newFailoverLab(t)
		k.dev.MustExec(t, "sh", "-c", "curl -sf -o /tmp/up "+k.site+"/big")
		k.breakDuring(k.inet, "/tmp/got", "socat -u -t 30 OPEN:/tmp/up TCP:"+k.inetIP+":5001", func() {
			k.entry.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
		})
		k.up[k.entry] = startUp(t, k.entry)
		k.returns()
	})
	t.Run("the entry cut from the relay during a download", func(t *testing.T) {
		t.Parallel()
		k := newFailoverLab(t)
		const drop = "/tmp/drop.nft"
		k.entry.WriteFile(t, drop, []byte(fmt.Sprintf(`table inet cut {
	chain in { type filter hook prerouting priority -300; ip saddr %[1]s drop; ip daddr %[1]s drop; }
	chain out { type filter hook output priority -300; ip daddr %[1]s drop; }
}`, k.relayIP)))
		k.breakDuring(k.dev, "/tmp/down", "curl -sf -o /tmp/down "+k.site+"/big", func() {
			k.entry.MustExec(t, "nft", "-f", drop)
		})
		k.idles()
		k.entry.MustExec(t, "nft", "delete", "table", "inet", "cut")
		k.returns()
	})
}

// failoverLab is device-a on a chain with two entries, whose traffic goes
// through the first.
type failoverLab struct {
	t                *testing.T
	dev, inet, entry *lab.Node
	inetIP, relayIP  string
	site             string
	entries          []string // their node ids
	up               map[*lab.Node]*lab.Process
}

// failoverSize takes seconds at the links' rate, so a break comes in the
// middle.
const failoverSize = 4_000_000

func newFailoverLab(t *testing.T) *failoverLab {
	t.Helper()
	const (
		ru1 = "server-ru1"
		ru2 = "server-ru2"
	)
	l := lab.Start(t, lab.Standard().With(server(ru1), server(ru2), server(serverMid), server(serverNL)).
		Only(lab.Router, lab.DeviceA, ru1, ru2, serverMid, serverNL, lab.Internet))
	dev, inet, mid := l.Node(lab.DeviceA), l.Node(lab.Internet), l.Node(serverMid)
	servers := []*lab.Node{l.Node(ru1), l.Node(ru2), mid, l.Node(serverNL)}
	ip := func(n *lab.Node) string { return n.IPv4(lab.NetServers).String() }
	k := &failoverLab{t: t, dev: dev, inet: inet, entry: servers[0], inetIP: ip(inet), relayIP: ip(mid),
		site: "http://" + ip(inet), up: map[*lab.Node]*lab.Process{}}

	inet.MustExec(t, "sh", "-ec", fmt.Sprintf("head -c %d /dev/urandom > /var/www/html/big && echo hi > /var/www/html/index.html && nginx", failoverSize))
	inet.Start(t, "socat", "-u", "TCP-LISTEN:5001,reuseaddr", "CREATE:/tmp/got")
	space := &m0Space{builder: inet, spec: "/src/lab/maps/failover.yaml", env: []string{
		"RU1_IPV4=" + ip(servers[0]), "RU2_IPV4=" + ip(servers[1]), "MID_IPV4=" + ip(mid), "NL_IPV4=" + ip(servers[3]),
	}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		thinkpol dev keygen space -out keys >/dev/null
		thinkpol dev keygen node -out keys server-ru1 server-ru2 server-mid server-nl device-a >/dev/null`)
	for _, n := range []string{ru1, ru2} { // the map names a device's peers only
		id := regexp.MustCompile(`node-id: "tpnid:([0-9a-f]+)"`).FindSubmatch(space.file(t, "keys/"+n+".pub"))
		if id == nil {
			t.Fatalf("no node id for %s", n)
		}
		k.entries = append(k.entries, string(id[1]))
	}
	envelope, version := space.build(t)
	for _, n := range servers {
		space.install(t, n, n.Name, envelope)
		configure(t, n, egressTo(netip.PrefixFrom(n.IPv4(lab.NetServers), 24).Masked()))
		k.up[n] = startUp(t, n)
	}
	space.install(t, dev, lab.DeviceA, envelope)
	k.up[dev] = startUp(t, dev)
	waitStatus(t, dev, mapApplied(version), reach(2, 2))
	// The second entry's link may be up first: the device moves to the first
	// as traffic goes on.
	lab.Eventually(t, 2*time.Minute, func() error {
		if _, err := execRead(dev, 15*time.Second, "curl", "-sf", "--max-time", "10", k.site+"/"); err != nil {
			return err
		}
		st, err := readStatus(dev, pollTimeout)
		if err != nil {
			return err
		}
		return st.check(via(k.entries[0]))
	})
	return k
}

// breakDuring runs transfer, which fills file on the node to, breaks the
// path in the middle of it and wants it to finish through the second entry.
func (k *failoverLab) breakDuring(to *lab.Node, file, transfer string, cut func()) {
	t := k.t
	t.Helper()
	const moveBound = 15 * time.Second
	// The file's size every 0.1 s: only the far end of a TCP connection knows
	// when its bytes arrive, and nothing there tells of it.
	watch := to.Start(t, "sh", "-c", "while :; do echo $(date +%s%N) $(stat -c %s "+file+" 2>/dev/null || echo 0); sleep 0.1; done")
	sizes := func() (at []time.Time, bytes []int) {
		for _, line := range strings.Split(watch.Output(), "\n") {
			f := strings.Fields(line)
			if len(f) != 2 {
				continue
			}
			ns, err1 := strconv.ParseInt(f[0], 10, 64)
			n, err2 := strconv.Atoi(f[1])
			if err1 == nil && err2 == nil {
				at, bytes = append(at, time.Unix(0, ns)), append(bytes, n)
			}
		}
		return at, bytes
	}
	running := k.dev.Start(t, "sh", "-c", transfer)
	lab.Eventually(t, 60*time.Second, func() error {
		if _, b := sizes(); len(b) == 0 || b[len(b)-1] < failoverSize/8 {
			return errors.New("the transfer isn't under way")
		}
		return nil
	})
	cut()
	select {
	case <-running.Done():
	case <-time.After(3 * time.Minute):
		t.Fatalf("the transfer hasn't finished:\n%s", running.Output())
	}
	if err := running.Err(); err != nil {
		t.Fatalf("the transfer: %v\n%s", err, running.Output())
	}
	checkStatus(t, k.dev, via(k.entries[1]))
	lab.Eventually(t, 30*time.Second, func() error {
		if _, b := sizes(); b[len(b)-1] != failoverSize {
			return fmt.Errorf("%d of %d bytes arrived", b[len(b)-1], failoverSize)
		}
		return nil
	})
	at, b := sizes()
	var gap time.Duration
	last := -1
	for i := range at {
		if b[i] == 0 || last >= 0 && b[i] == b[last] {
			continue
		}
		if last >= 0 {
			gap = max(gap, at[i].Sub(at[last]))
		}
		last = i
	}
	t.Logf("the longest time without new bytes: %v", gap.Round(100*time.Millisecond))
	if gap > moveBound {
		t.Errorf("nothing arrived for %v, want at most %v", gap, moveBound)
	}
	_ = watch.Stop() // it only ends by a signal
	sum := func(n *lab.Node, f string) string { return strings.Fields(n.MustExec(t, "sha256sum", f))[0] }
	if sum(to, file) != sum(k.inet, "/var/www/html/big") {
		t.Error("other bytes arrived")
	}
}

// idles wants an idle device, its first entry known to lead nowhere, to send
// its links' probes alone. The first 15 s are for what the transfer left
// open: its last ACKs, WireGuard's keepalive, probes.
func (k *failoverLab) idles() {
	t := k.t
	t.Helper()
	time.Sleep(15 * time.Second) //nolint:forbidigo // nothing says the last of them is over
	idle := k.dev.Capture(t, "outbound and udp port 4500")
	time.Sleep(45 * time.Second) //nolint:forbidigo // silence is what is judged
	if err := idle.Complete(); err != nil {
		t.Fatal(err)
	}
	linkProbes := 0
	for _, p := range idle.Stop() {
		if p.Network != lab.NetDevices {
			continue
		}
		if !probeSized(p) {
			t.Errorf("the idle device sent %d bytes to %v", len(p.Payload), p.Dst)
		}
		linkProbes++
	}
	t.Logf("idle for 45 s, the device sent %d link probes and replies", linkProbes)
	if linkProbes == 0 {
		t.Error("the capture of the idle device saw nothing: it proves nothing")
	}
}

// returns wants the chain back on the first entry, now that it leads
// somewhere, and ends the test's agents. The chain returns only under traffic.
func (k *failoverLab) returns() {
	t := k.t
	t.Helper()
	const bound = 90 * time.Second // the hold-down, a retry's spread and a redial
	pings := k.dev.Start(t, "ping", "-i", "0.5", k.inetIP)
	start := time.Now()
	waitStatusFor(t, k.dev, bound, nil, via(k.entries[0]), reach(2, 2))
	t.Logf("back on the first entry after %v", time.Since(start).Round(time.Second))
	_ = pings.Stop()
	for n, p := range k.up {
		if err := p.Stop(); err != nil {
			t.Errorf("%s: thinkpol up exited with %v:\n%s", n.Name, err, p.Output())
		}
	}
}
