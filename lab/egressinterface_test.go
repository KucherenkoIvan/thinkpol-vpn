//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// provider is the VPN provider behind server-2's egress interface.
const provider = "provider"

// addressSite is a "what is my address" site.
const addressSite = `user root;
worker_processes 1;
pid /tmp/nginx.pid;
error_log stderr;
events {}
http {
  access_log /tmp/access.log;
  server {
    listen 80;
    listen [::]:80;
    root /tmp/site;
    location = / { return 200 "$remote_addr\n"; }
  }
}
`

// TestMembersLeaveByTheEgressInterface: server-2's config.json names a WireGuard
// interface to a VPN provider, set up as a provider's file with "Table = off" is, and
// device-a's traffic, relayed by server-1, which server-2 itself dials, reaches the
// site from the provider's address: pages, names, pings, full-size packets both
// ways. The interface is missing at the start, taken down, deleted and made again,
// and the agent killed meanwhile: device-a has no internet, the servers' link stays,
// and nothing of device-a's ever leaves by server-2's own uplink.
func TestMembersLeaveByTheEgressInterface(t *testing.T) {
	t.Parallel()
	for _, isolation := range []string{"supervisor", "container"} {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			membersLeaveByTheEgressInterface(t, isolation)
		})
	}
}

// interfaceUp is what server-2's egress interface gets each time it comes up.
const interfaceUp = "ip link set wg0 mtu 1280 up; ip addr add fd66::2/128 dev wg0 nodad"

// startProvider makes the provider's end of the tunnel and returns what makes
// server-2's egress interface, wg0.
func startProvider(t *testing.T, prov, s2 *lab.Node) (makeInterface func()) {
	t.Helper()
	// The provider's end. It says nothing to a site whose packets are too long
	// for the tunnel, as where those words are filtered.
	// The key goes by a pipe: a host's AppArmor may keep wg from other files.
	key := func(n *lab.Node) string {
		return strings.TrimSpace(n.MustExec(t, "sh", "-ec", "umask 077; wg genkey > /tmp/wg.key; wg pubkey < /tmp/wg.key"))
	}
	provKey, ownKey := key(prov), key(s2)
	prov.MustExec(t, "sh", "-ec", fmt.Sprintf(`ip link add wg0 type wireguard
		cat /tmp/wg.key | wg set wg0 private-key /dev/stdin listen-port 51820 peer %s allowed-ips 10.66.0.2/32,fd66::2/128
		ip addr add 10.66.0.1/24 dev wg0
		ip addr add fd66::1/64 dev wg0 nodad
		ip link set wg0 mtu 1280 up
		nft add table inet provider
		nft add chain inet provider post '{ type nat hook postrouting priority 100; }'
		nft add rule inet provider post oifname %s masquerade
		nft add chain inet provider out '{ type filter hook output priority 0; }'
		nft add rule inet provider out icmp type destination-unreachable icmp code frag-needed drop
		nft add rule inet provider out icmpv6 type packet-too-big drop`, ownKey, prov.Interface(lab.NetServers)))
	return func() {
		t.Helper()
		s2.MustExec(t, "sh", "-ec", fmt.Sprintf(`ip link add wg0 type wireguard
			cat /tmp/wg.key | wg set wg0 private-key /dev/stdin peer %s allowed-ips 0.0.0.0/0,::/0 endpoint %s:51820
			ip addr add 10.66.0.2/32 dev wg0; %s`, provKey, prov.IPv4(lab.NetServers), interfaceUp))
	}
}

// exitTopology is topo with the provider, and a server-2 for the isolation.
func exitTopology(topo lab.Topology, isolation string) lab.Topology {
	topo = topo.WithConfined(lab.Server2).With(lab.NodeSpec{Name: provider, Networks: []string{lab.NetServers}, Gateway: lab.Router, Forward: true})
	if isolation == "supervisor" {
		topo = topo.With(lab.NodeSpec{Name: lab.Server2, Networks: []string{lab.NetRelay}, Gateway: lab.Router, Forward: true})
	}
	return topo
}

func membersLeaveByTheEgressInterface(t *testing.T, isolation string) {
	l := lab.Start(t, exitTopology(lab.Standard(), isolation).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Server2, lab.Internet, provider))
	router, devA, s1, s2, inet, prov := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.Internet), l.Node(provider)
	site4, site6 := inet.IPv4(lab.NetServers), inet.IPv6(lab.NetServers)
	seen4, seen6 := prov.IPv4(lab.NetServers), prov.IPv6(lab.NetServers)
	own4 := s2.IPv4(lab.NetRelay)
	relay4 := s1.IPv4(lab.NetServers)
	if isolation == "supervisor" {
		s2.MustExec(t, "sysctl", "-qw", "net.ipv4.conf.all.rp_filter=1")
	}

	inet.WriteFile(t, "/tmp/site.conf", []byte(addressSite))
	inet.MustExec(t, "sh", "-ec", "mkdir /tmp/site && head -c 300000 /dev/urandom > /tmp/site/file && head -c 20000000 /dev/urandom > /tmp/site/big && nginx -c /tmp/site.conf")
	inet.Start(t, "socat", "-t", "30", "TCP6-LISTEN:5001,ipv6only=0,reuseaddr,fork", "SYSTEM:wc -c")
	names := inet.Start(t, "labdns", "-listen", ":53", "-a", site4.String(), "-aaaa", site6.String())
	waitLog(t, names, "listening on :53/udp")

	makeInterface := startProvider(t, prov, s2)

	space := &m0Space{builder: inet, spec: "/src/lab/maps/egressinterface.yaml", env: []string{
		"SERVER_1_IPV4=" + relay4.String(), "SERVER_2_IPV4=" + own4.String(),
	}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 device-a >/dev/null`)
	envelope, version := space.build(t)
	for name, n := range map[string]*lab.Node{"server-1": s1, "server-2": s2, "device-a": devA} {
		space.install(t, n, name, envelope)
	}
	allowed := egressTo(netip.PrefixFrom(site4, 24).Masked(), netip.PrefixFrom(site6, 64).Masked())
	configure(t, s1, allowed)
	configure(t, s2, allowed, fmt.Sprintf(`{"isolation": %q, "egress": {"interface": "wg0", "dns_upstream": ["%s"]}}`, isolation, site4))
	devA.WriteFile(t, "/etc/resolv.conf", osResolvConf(site4))

	// What the router carries that isn't the device's is server-2's own uplink,
	// whatever address a packet has; but for the tunnel to the provider and the
	// link to server-1.
	uplink2 := router.Capture(t, fmt.Sprintf("(ip or ip6) and not net %s/24 and not net %s/64 and not (host %s and host %s and udp port 51820) and not (host %s and host %s and udp port 4500)",
		netip.PrefixFrom(devA.IPv4(lab.NetDevices), 24).Masked().Addr(), netip.PrefixFrom(devA.IPv6(lab.NetDevices), 64).Masked().Addr(), own4, seen4, own4, relay4))
	leaks := func() (out []lab.Packet) {
		for _, p := range uplink2.Packets() {
			neighbour := p.Src.IsLoopback() || p.Src.IsLinkLocalUnicast() || p.Src.IsUnspecified() || p.Dst.IsMulticast() || p.Dst.IsLinkLocalUnicast()
			if !neighbour && p.Src != relay4 && p.Dst != relay4 && p.Src != seen4 && p.Dst != seen4 {
				out = append(out, p)
			}
		}
		return out
	}

	startUp(t, s1)
	exit := startUp(t, s2)
	up := startUp(t, devA)
	waitStatus(t, devA, mapApplied(version))
	waitLog(t, up, "the system resolves through the node")

	overlay := netip.AddrFrom4([4]byte{100, 64, 0, 1}) // server-2, first in the map
	urls := map[string]netip.Addr{"http://" + site4.String() + "/": seen4, "http://[" + site6.String() + "]/": seen6}
	works := func(what string) {
		t.Helper()
		waitStatus(t, s2, uplink("wg0", true, true), noProblem("egress_interface_down"))
		for url, want := range urls {
			lab.Eventually(t, 60*time.Second, func() error {
				_, out, err := curlFrom(devA, 5*time.Second, "-g", url)
				if strings.TrimSpace(out) != want.String() {
					return fmt.Errorf("%s: %s sees %q (%v), want the provider's %s", what, url, out, err, want)
				}
				return nil
			})
		}
		ping(t, devA, site4)
		mustResolve(t, devA, strings.ReplaceAll(what, " ", "-")+".example.net", false, site4.String())
	}
	refused := func(what string) {
		t.Helper()
		waitStatus(t, s2, uplink("", false, false), problem("egress_interface_down"))
		ping(t, devA, overlay)
		for url := range urls {
			if connected, out, err := curlFrom(devA, 3*time.Second, "-g", url); connected || err != nil {
				t.Errorf("%s: %s answered %q, %v", what, url, out, err)
			}
		}
		noPing(t, devA, "-c", "2", "-W", "1", site4.String())
		wantNoAnswer(t, devA, strings.ReplaceAll(what, " ", "-")+".example.net", what)
	}

	refused("missing at the start")
	makeInterface()
	works("there")
	for _, a := range []netip.Addr{site4, site6} {
		addr := netip.AddrPortFrom(a, 80)
		if _, out, err := curlFrom(devA, 30*time.Second, "-g", "-o", "/dev/null", "-w", "%{size_download}", "http://"+addr.String()+"/file"); out != "300000" {
			t.Errorf("a 300 KB download from %s brought %s bytes, %v", a, out, err)
		}
		res, err := execResult(devA, 40*time.Second, "sh", "-c", "head -c 300000 /dev/zero | timeout 30 socat -t 30 - TCP:"+netip.AddrPortFrom(a, 5001).String())
		if strings.TrimSpace(res.Stdout) != "300000" {
			t.Errorf("a 300 KB upload to %s: %q arrived, %v", a, res.Stdout, err)
		}
	}

	// What a member does all along: a download that stays open, and new names,
	// pages and pings.
	devA.Start(t, "sh", "-c", "curl -s -o /dev/null --limit-rate 100k http://"+site4.String()+"/big")
	devA.Start(t, "sh", "-c", fmt.Sprintf("while :; do curl -s -o /dev/null --max-time 2 http://n$(date +%%N).example.net/file; ping -c 2 -i 0.3 -W 1 %s >/dev/null; ping -c 2 -i 0.3 -W 1 %s >/dev/null; done", site4, site6))
	s2.MustExec(t, "ip", "link", "set", "wg0", "down")
	refused("down")
	s2.MustExec(t, "sh", "-ec", interfaceUp)
	works("up again")
	s2.MustExec(t, "ip", "link", "del", "wg0")
	refused("deleted")
	s2.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
	<-exit.Done()
	exit = startUp(t, s2)
	refused("the agent killed and started without it")
	makeInterface()
	works("made again")
	s2.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
	<-exit.Done()
	exit = startUp(t, s2)
	works("the agent killed and started with it")

	// Stopped while the site sends to device-a: it goes on sending for a while.
	devA.Start(t, "sh", "-c", "curl -s -o /tmp/last --limit-rate 100k http://"+site4.String()+"/big")
	lab.Eventually(t, 30*time.Second, func() error {
		_, err := execResult(devA, 5*time.Second, "test", "-s", "/tmp/last")
		return err
	})
	if err := exit.Stop(); err != nil {
		t.Errorf("server-2: thinkpol up exited with %v:\n%s", err, exit.Output())
	}
	received := func() int {
		n, _ := strconv.Atoi(strings.TrimSpace(s2.MustExec(t, "cat", "/sys/class/net/wg0/statistics/rx_packets")))
		return n
	}
	stopped := received()
	lab.Eventually(t, 60*time.Second, func() error {
		if n := received() - stopped; n < 3 {
			return fmt.Errorf("%d packets of the site's since the stop", n)
		}
		return nil
	})
	if got := leaks(); len(got) > 0 {
		t.Errorf("%d packets left or reached server-2 by its own uplink, the first %s:%d -> %s:%d, protocol %d", len(got), got[0].Src, got[0].SrcPort, got[0].Dst, got[0].DstPort, got[0].Proto)
	}
	if rules := s2.MustExec(t, "sh", "-c", "ip rule; ip -6 rule"); strings.Contains(rules, "531") {
		t.Errorf("rules left behind:\n%s", rules)
	}
	for _, l := range strings.Split(strings.TrimSpace(inet.MustExec(t, "cat", "/tmp/access.log")), "\n") {
		if from, _, _ := strings.Cut(l, " "); from != seen4.String() && from != seen6.String() {
			t.Errorf("the site saw %q", l)
		}
	}
	for _, l := range strings.Split(names.Output(), "\n") {
		if strings.Contains(l, "query") && !strings.Contains(l, "from "+seen4.String()+":") {
			t.Errorf("the resolver saw %q", l)
		}
	}
	// The capture does see what leaves by the uplink: server-2's own.
	s2.MustExec(t, "curl", "-s", "-o", "/dev/null", "--max-time", "10", "http://"+site4.String()+"/")
	uplink2.WaitFor(t, 10*time.Second, func(p lab.Packet) bool { return p.Src == own4 && p.Dst == site4 })
	if err := uplink2.Complete(); err != nil {
		t.Error(err)
	}
}

// TestAServersLinkLeavesByTheEgressInterface: server-2 dials server-1 over reality by
// its egress interface. Without one in config.json that way is passed over, which the
// status says, and while the interface is missing, down or deleted, or the agent is
// killed meanwhile, udp by the uplink carries the link. Then a map leaves udp by the
// interface as the only way: without the interface there is no link. Not one packet of a
// connection that belongs to the interface leaves by the uplink.
func TestAServersLinkLeavesByTheEgressInterface(t *testing.T) {
	t.Parallel()
	for _, isolation := range []string{"supervisor", "container"} {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			linkLeavesByTheEgressInterface(t, isolation)
		})
	}
}

func linkLeavesByTheEgressInterface(t *testing.T, isolation string) {
	l := lab.Start(t, exitTopology(lab.Upstream(), isolation).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Server2, lab.Internet, lab.Camouflage, provider))
	router, devA, s1, s2, inet, prov := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.Internet), l.Node(provider)
	site4, seen4, relay4 := inet.IPv4(lab.NetServers), prov.IPv4(lab.NetServers), s1.IPv4(lab.NetServers)
	camouflage := lab.StartCamouflage(t, l)[0].Addr()
	if isolation == "supervisor" {
		s2.MustExec(t, "sysctl", "-qw", "net.ipv4.conf.all.rp_filter=1")
	}
	inet.WriteFile(t, "/tmp/site.conf", []byte(addressSite))
	inet.MustExec(t, "sh", "-ec", "mkdir /tmp/site && head -c 300000 /dev/urandom > /tmp/site/file && nginx -c /tmp/site.conf")
	makeInterface := startProvider(t, prov, s2)

	space := &m0Space{builder: inet, spec: "/src/lab/maps/exitlink.yaml", env: []string{
		"SERVER_1_IPV4=" + relay4.String(), "SERVER_2_IPV4=" + s2.IPv4(lab.NetRelay).String(), "CAMOUFLAGE_IPV4=" + camouflage.String(),
	}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 device-a >/dev/null
		sed 's/transports: .*/transports: [udp]/; s/by_egress_interface: .*/by_egress_interface: [udp]/' /src/lab/maps/exitlink.yaml > only.yaml`)
	envelope, version := space.build(t)
	for name, n := range map[string]*lab.Node{"server-1": s1, "server-2": s2, "device-a": devA} {
		space.install(t, n, name, envelope)
	}
	allowed := egressTo(netip.PrefixFrom(site4, 24).Masked())
	configure(t, s1, allowed)
	server2 := fmt.Sprintf(`{"isolation": %q}`, isolation)
	configure(t, s2, allowed, server2)

	// The router carries between server-1 and server-2 what leaves by server-2's
	// uplink: the provider and server-1 are neighbours. Whatever its source address,
	// what isn't device-a's or the camouflage site's is server-2's.
	direct := fmt.Sprintf("host %s and not host %s and not net %s", relay4, camouflage, netip.PrefixFrom(devA.IPv4(lab.NetDevices), 24).Masked())
	realityDirect := router.Capture(t, direct+" and tcp")
	none := func(what string, c *lab.Capture) {
		t.Helper()
		if got := c.Packets(); len(got) > 0 {
			t.Fatalf("%s: %d packets between the servers by server-2's own uplink, the first %s:%d -> %s:%d", what, len(got), got[0].Src, got[0].SrcPort, got[0].Dst, got[0].DstPort)
		}
	}
	startUp(t, s1)
	exit := startUp(t, s2)
	startUp(t, devA)
	overlay := netip.AddrFrom4([4]byte{100, 64, 0, 1}) // server-2, first in the map

	waitStatus(t, s2, mapApplied(version), activeLink("udp"), func(st nodeStatus) error {
		if !strings.Contains(st.raw, "no egress interface to leave by") {
			return fmt.Errorf("no reason for the endpoint skipped in %s", st.raw)
		}
		return nil
	})
	ping(t, devA, overlay)
	restart := func() {
		t.Helper()
		s2.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
		<-exit.Done()
		exit = startUp(t, s2)
	}
	configure(t, s2, allowed, server2, `{"egress": {"interface": "wg0"}}`)
	restart()

	// by: the link is carried by transport, from the provider's address where that is
	// the interface's, and then members have the internet.
	by := func(what, transport string, port uint16, exits bool) {
		t.Helper()
		waitStatusFor(t, s2, 2*time.Minute, nil, activeLink(transport))
		ping(t, devA, overlay)
		none(what, realityDirect)
		if !exits {
			return
		}
		link := s1.Capture(t, fmt.Sprintf("host %s and port %d", seen4, port))
		link.WaitFor(t, 60*time.Second, func(p lab.Packet) bool { return p.Src == seen4 })
		link.Stop()
		url := "http://" + site4.String() + "/"
		lab.Eventually(t, 60*time.Second, func() error {
			_, out, err := curlFrom(devA, 5*time.Second, url)
			if strings.TrimSpace(out) != seen4.String() {
				return fmt.Errorf("%s: %s sees %q (%v), want the provider's %s", what, url, out, err, seen4)
			}
			return nil
		})
		if _, out, err := curlFrom(devA, 30*time.Second, "-o", "/dev/null", "-w", "%{size_download}", url+"file"); out != "300000" {
			t.Errorf("%s: a 300 KB download brought %s bytes, %v", what, out, err)
		}
	}
	by("missing at the start", "udp", 4500, false)
	makeInterface()
	by("there", "reality", 443, true)

	// The link carries something all along, both ways.
	devA.Start(t, "sh", "-c", fmt.Sprintf("while :; do curl -s -o /dev/null --max-time 2 http://%s/file; ping -c 5 -i 0.2 -W 1 -s 1000 %s >/dev/null; done", site4, overlay))
	s2.MustExec(t, "ip", "link", "set", "wg0", "down")
	by("down", "udp", 4500, false)
	s2.MustExec(t, "sh", "-ec", interfaceUp)
	by("up again", "reality", 443, true)
	restart()
	by("the agent killed and started with it", "reality", 443, true)
	s2.MustExec(t, "ip", "link", "del", "wg0")
	by("deleted", "udp", 4500, false)
	restart()
	by("the agent killed and started without it", "udp", 4500, false)
	makeInterface()
	by("made again", "reality", 443, true)

	space.spec = "only.yaml"
	envelope, version = space.build(t)
	for _, n := range []*lab.Node{s1, s2, devA} {
		putMap(t, n, envelope)
	}
	waitStatus(t, s2, mapApplied(version), activeLink("udp"))
	anyDirect := router.Capture(t, direct)
	by("the only way", "udp", 4500, true)
	gone := func(what string) {
		t.Helper()
		waitStatus(t, s2, func(st nodeStatus) error {
			if st.DataPlane == nil || len(st.DataPlane.Neighbors) != 1 || st.DataPlane.Neighbors[0].State == "up" {
				return fmt.Errorf("%s: still linked: %+v", what, st.DataPlane)
			}
			return nil
		})
		noPing(t, devA, "-c", "2", "-W", "1", overlay.String())
		none(what, anyDirect)
	}
	s2.MustExec(t, "ip", "link", "set", "wg0", "down")
	gone("the only way down")
	restart()
	gone("the agent killed and started without the only way")
	s2.MustExec(t, "sh", "-ec", interfaceUp)
	by("the only way up again", "udp", 4500, true)

	if err := exit.Stop(); err != nil {
		t.Errorf("server-2: thinkpol up exited with %v:\n%s", err, exit.Output())
	}
	// The captures do see what leaves by the uplink. It comes last, so all before it
	// has been seen too.
	none("stopped", anyDirect)
	none("stopped", realityDirect)
	s2.MustExec(t, "sh", "-c", "nc -z -w 5 "+relay4.String()+" 443 || true")
	for _, c := range []*lab.Capture{realityDirect, anyDirect} {
		c.WaitFor(t, 10*time.Second, func(p lab.Packet) bool { return p.Dst == relay4 })
		if err := c.Complete(); err != nil {
			t.Error(err)
		}
	}
}
