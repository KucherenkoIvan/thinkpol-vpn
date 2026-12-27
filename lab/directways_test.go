//go:build lab

package lab_test

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const (
	netHome = "home"

	homeRouterA = "home-router-a" // device-a's
	homeRouterB = "home-router-b" // server-2's
	elsewhere   = "elsewhere"     // where device-a moves: another router, of the same provider
)

// TestADirectWayBetweenHomes: device-a and server-2 (lab/maps/direct.yaml) are each
// behind a home router that lets in only what was sent to, with the kill switch on.
// They find a way to each other, and a download goes by it and not through the relay;
// nothing else of device-a's gets out to the address that it learned. Cut, the
// traffic moves to the relay, and the way comes back later.
//
// With one provider for both homes, its NAT doesn't turn the packets of one home to
// its own address around to the other, so the way opens by the port that device-a's
// router opens.
func TestADirectWayBetweenHomes(t *testing.T) {
	t.Parallel()
	for _, providers := range []int{1, 2} {
		t.Run(fmt.Sprint(providers, " providers"), func(t *testing.T) {
			t.Parallel()
			directWayBetweenHomes(t, providers == 1)
		})
	}
}

// homes: the providers' and the home routers do NAT.
func homes(t *testing.T, oneProvider bool) *lab.Lab {
	t.Helper()
	const providerA, providerB = "provider-a", "provider-b"
	behindB := providerB
	topo := lab.Topology{
		Networks: []lab.Network{{Name: lab.NetServers}, {Name: providerA}, {Name: lab.NetDevices}, {Name: netHome}},
		Nodes: []lab.NodeSpec{
			{Name: providerA, Networks: []string{lab.NetServers, providerA}, Forward: true},
			{Name: homeRouterA, Networks: []string{providerA, lab.NetDevices}, Gateway: providerA, Forward: true},
			{Name: elsewhere, Networks: []string{providerA, lab.NetDevices}, Gateway: providerA, Forward: true},
			{Name: lab.DeviceA, Networks: []string{lab.NetDevices}, Gateway: homeRouterA},
			{Name: lab.Server2, Networks: []string{netHome}, Gateway: homeRouterB, Forward: true},
			{Name: lab.Server1, Networks: []string{lab.NetServers}, Forward: true},
			{Name: lab.Internet, Networks: []string{lab.NetServers}},
		},
	}
	if oneProvider {
		behindB = providerA
	} else {
		topo = topo.WithNetworks(lab.Network{Name: providerB}).With(lab.NodeSpec{Name: providerB, Networks: []string{lab.NetServers, providerB}, Forward: true})
	}
	l := lab.Start(t, topo.With(lab.NodeSpec{Name: homeRouterB, Networks: []string{behindB, netHome}, Gateway: behindB, Forward: true}))
	for router, outside := range map[string]string{providerA: lab.NetServers, behindB: lab.NetServers, homeRouterA: providerA, elsewhere: providerA, homeRouterB: behindB} {
		n := l.Node(router)
		n.MustExec(t, "nft", fmt.Sprintf(`table inet nat {
			chain out { type nat hook postrouting priority 100; oifname %[1]s masquerade; }
			chain through { type filter hook forward priority 0; iifname %[1]s ct status dnat accept; iifname %[1]s ct state new drop; }
			chain in { type filter hook input priority 0; iifname %[1]s ct state new drop; }
		}`, n.Interface(outside)))
	}
	return l
}

// openPorts has a home router say that it opened the port it was asked for, and opens
// every one to dev.
func openPorts(t *testing.T, router, dev *lab.Node, outside string) {
	t.Helper()
	at := router.IPv4(lab.NetDevices)
	router.WriteFile(t, "/tmp/found", []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\nLOCATION: http://%v:5000/router.xml\r\n\r\n", at)))
	router.WriteFile(t, "/tmp/upnp.conf", []byte(fmt.Sprintf(`user root;
pid /tmp/upnp.pid;
error_log stderr;
events {}
http {
  access_log off;
  server {
    listen %v:5000;
    location /router.xml { return 200 "<root><device><serviceList><service><serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>/ask</controlURL></service></serviceList></device></root>"; }
    location /ask { return 200 "<Envelope><Body><GetExternalIPAddressResponse><NewExternalIPAddress>%v</NewExternalIPAddress></GetExternalIPAddressResponse></Body></Envelope>"; }
  }
}
`, at, router.IPv4(outside))))
	router.MustExec(t, "nginx", "-c", "/tmp/upnp.conf")
	router.Start(t, "socat", "UDP-RECVFROM:1900,fork", "SYSTEM:cat /tmp/found")
	router.MustExec(t, "nft", fmt.Sprintf(`table ip upnp { chain in { type nat hook prerouting priority -100; iifname %s meta l4proto udp dnat to %v; }; }`,
		router.Interface(outside), dev.IPv4(lab.NetDevices)))
}

func directWayBetweenHomes(t *testing.T, oneProvider bool) {
	l := homes(t, oneProvider)
	routerA, routerB := l.Node(homeRouterA), l.Node(homeRouterB)
	dev, relay, home, inet := l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.Internet)
	relay4, site := relay.IPv4(lab.NetServers), inet.IPv4(lab.NetServers)
	settings := `{"device": {"defaults": {"kill_switch": true}}}`
	if oneProvider {
		openPorts(t, routerA, dev, "provider-a")
		// Without it the router isn't asked.
		settings = `{"device": {"defaults": {"kill_switch": true, "allow_lan": true}}}`
	}
	const size = 1_000_000
	inet.Start(t, "socat", "TCP-LISTEN:5001,reuseaddr,fork", fmt.Sprintf("SYSTEM:head -c %d /dev/zero", size))
	waitListeners(t, inet, 5001, 1)

	space := &m0Space{builder: inet, spec: "/src/lab/maps/direct.yaml", env: []string{"SERVER_1_IPV4=" + relay4.String()}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 server-2 device-a >/dev/null`)
	envelope, version := space.build(t)
	allowed := egressTo(netip.PrefixFrom(site, 24).Masked())
	for _, n := range []*lab.Node{relay, home} {
		space.install(t, n, n.Name, envelope)
		configure(t, n, allowed)
		startUp(t, n)
	}
	space.install(t, dev, "device-a", envelope)
	configure(t, dev, settings)
	sent := routerA.Capture(t, fmt.Sprintf("src host %v and not host %v", dev.IPv4(lab.NetDevices), relay4))
	startUp(t, dev)
	waitStatusFor(t, dev, 2*time.Minute, nil, mapApplied(version), activeLink("direct"), health("ok"))

	relayed := func() int {
		n, err := strconv.Atoi(strings.TrimSpace(relay.MustExec(t, "cat", "/sys/class/net/"+relay.Interface(lab.NetServers)+"/statistics/rx_bytes")))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Traffic comes to a way only once it has been up for a while.
	downloads := func() error {
		before := relayed()
		got, err := execRead(dev, 60*time.Second, "sh", "-c", fmt.Sprintf("socat -u TCP:%v:5001,connect-timeout=20 - | wc -c", site))
		if strings.TrimSpace(got) != strconv.Itoa(size) {
			return fmt.Errorf("the download brought %q: %w", got, err)
		}
		if n := relayed() - before; n > size/10 {
			return fmt.Errorf("%d bytes came to the relay during a download of %d", n, size)
		}
		return nil
	}
	lab.Eventually(t, 90*time.Second, downloads)

	// The way is what carried the most.
	type way struct {
		from uint16
		to   netip.AddrPort
	}
	packets, direct := map[way]int{}, way{}
	for _, p := range sent.Packets() {
		if w := (way{p.SrcPort, netip.AddrPortFrom(p.Dst, p.DstPort)}); p.Network == lab.NetDevices && p.Proto == lab.ProtoUDP {
			if packets[w]++; packets[w] > packets[direct] {
				direct = w
			}
		}
	}
	if packets[direct] < 100 {
		t.Fatalf("no direct way in what device-a sent: %v", packets)
	}
	past := fmt.Sprintf("so-bindtodevice=%s", dev.Interface(lab.NetDevices))
	others := [][]string{
		{"ping", "-c", "2", "-W", "1", "-I", dev.Interface(lab.NetDevices), direct.to.Addr().String()},
		{"sh", "-c", fmt.Sprintf("echo leak | socat - UDP:%v,%s", direct.to, past)},
		{"sh", "-c", fmt.Sprintf("echo leak | socat - UDP:%v:53,%s", direct.to.Addr(), past)},
		{"sh", "-c", fmt.Sprintf("echo leak | socat - TCP:%v,connect-timeout=2,%s", direct.to, past)},
	}
	leak := func() {
		for _, args := range others {
			_, _ = execResult(dev, 10*time.Second, args...)
		}
	}
	leak()
	ping(t, dev, site)

	routerB.MustExec(t, "nft", fmt.Sprintf(`table inet cut { chain forward { type filter hook forward priority -10; ip protocol udp ip saddr != %[1]v ip daddr != %[1]v drop; }; }`, relay4))
	cut := time.Now()
	lab.Eventually(t, deadBound, func() error {
		_, err := execRead(dev, 5*time.Second, "ping", "-c", "1", "-W", "1", site.String())
		return err
	})
	t.Logf("the relay carries the traffic %v after the cut", time.Since(cut))
	waitStatus(t, dev, health("ok"), func(st nodeStatus) error {
		if activeLink("direct")(st) == nil {
			return errors.New("the direct way is still in use")
		}
		return nil
	})
	routerB.MustExec(t, "nft", "delete", "table", "inet", "cut")
	// A minute after an attempt that failed is the next.
	lab.Eventually(t, 4*time.Minute, downloads)
	t.Logf("the direct way is back %v after the cut", time.Since(cut))

	if err := sent.Complete(); err != nil {
		t.Fatal(err)
	}
	leaked := func(packets []lab.Packet) (n int) {
		for _, p := range packets {
			if p.Network == lab.NetDevices && p.Dst == direct.to.Addr() && (p.Proto != lab.ProtoUDP || strings.HasPrefix(string(p.Payload), "leak")) {
				n++
			}
		}
		return n
	}
	if n := leaked(sent.Packets()); n > 0 {
		t.Errorf("device-a sent %d packets of others to the learned address", n)
	}
	// Without the kill switch they do get out.
	dev.MustExec(t, "thinkpol", "kill-switch", "off")
	open := routerA.Capture(t, fmt.Sprintf("src host %v", dev.IPv4(lab.NetDevices)))
	leak()
	if n := leaked(open.Stop()); n < len(others) {
		t.Errorf("%d packets with the kill switch off: the check sees too little", n)
	}
}
