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

const (
	netHome  = "home"
	netHomeC = "home-c"

	providerA = "provider-a"
	providerB = "provider-b"

	homeRouterA = "home-router-a" // device-a's
	homeRouterB = "home-router-b" // server-2's
	homeRouterC = "home-router-c" // the third home's
	elsewhere   = "elsewhere"     // where device-a moves: another router, of the same provider
)

// TestAP2PLinkBetweenHomes: device-a and server-2 (lab/maps/p2p.yaml) are each
// behind a home router that lets in only what was sent to, with the kill switch on.
// They find a way to each other, and a download goes by it and not through the relay;
// nothing else of device-a's gets out to the address that it learned. Cut, the
// traffic moves to the relay, and the way comes back later.
//
// With one provider for both homes, its NAT doesn't turn the packets of one home to
// its own address around to the other, so the way opens by the port that device-a's
// router opens.
func TestAP2PLinkBetweenHomes(t *testing.T) {
	t.Parallel()
	for _, providers := range []int{1, 2} {
		t.Run(fmt.Sprint(providers, " providers"), func(t *testing.T) {
			t.Parallel()
			p2pLinkBetweenHomes(t, providers == 1)
		})
	}
}

var homeServer = lab.NodeSpec{Name: lab.Server2, Networks: []string{netHome}, Gateway: homeRouterB, Forward: true}

// homes: the providers' and the home routers do NAT. other is what device-a reaches;
// third is who lives in a third home (netHomeC), if any, whose provider is device-a's.
func homes(t *testing.T, oneProvider bool, other lab.NodeSpec, third ...lab.NodeSpec) *lab.Lab {
	t.Helper()
	behindB := providerB
	topo := lab.Topology{
		Networks: []lab.Network{{Name: lab.NetServers, Public: true}, {Name: providerA}, {Name: lab.NetDevices}, {Name: netHome}},
		Nodes: []lab.NodeSpec{
			{Name: providerA, Networks: []string{lab.NetServers, providerA}, Forward: true},
			{Name: homeRouterA, Networks: []string{providerA, lab.NetDevices}, Gateway: providerA, Forward: true},
			{Name: elsewhere, Networks: []string{providerA, lab.NetDevices}, Gateway: providerA, Forward: true},
			{Name: lab.DeviceA, Networks: []string{lab.NetDevices}, Gateway: homeRouterA},
			other,
			{Name: lab.Server1, Networks: []string{lab.NetServers}, Forward: true},
			{Name: lab.Internet, Networks: []string{lab.NetServers}},
		},
	}
	if oneProvider {
		behindB = providerA
	} else {
		topo = topo.WithNetworks(lab.Network{Name: providerB}).With(lab.NodeSpec{Name: providerB, Networks: []string{lab.NetServers, providerB}, Forward: true})
	}
	outsides := map[string]string{providerA: lab.NetServers, behindB: lab.NetServers, homeRouterA: providerA, elsewhere: providerA, homeRouterB: behindB}
	if len(third) > 0 {
		topo = topo.WithNetworks(lab.Network{Name: netHomeC}).With(third...).
			With(lab.NodeSpec{Name: homeRouterC, Networks: []string{providerA, netHomeC}, Gateway: providerA, Forward: true})
		outsides[homeRouterC] = providerA
	}
	l := lab.Start(t, topo.With(lab.NodeSpec{Name: homeRouterB, Networks: []string{behindB, netHome}, Gateway: behindB, Forward: true}))
	for router, outside := range outsides {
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
// every one to dev, on its network inside.
func openPorts(t *testing.T, router, dev *lab.Node, inside, outside string) {
	t.Helper()
	at := router.IPv4(inside)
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
		router.Interface(outside), dev.IPv4(inside)))
}

func p2pLinkBetweenHomes(t *testing.T, oneProvider bool) {
	l := homes(t, oneProvider, homeServer)
	routerA, routerB := l.Node(homeRouterA), l.Node(homeRouterB)
	dev, relay, home, inet := l.Node(lab.DeviceA), l.Node(lab.Server1), l.Node(lab.Server2), l.Node(lab.Internet)
	relay4, site := relay.IPv4(lab.NetServers), inet.IPv4(lab.NetServers)
	settings := `{"defaults": {"kill_switch": true}}`
	if oneProvider {
		openPorts(t, routerA, dev, lab.NetDevices, providerA)
		// Without it the router isn't asked.
		settings = `{"defaults": {"kill_switch": true, "allow_local_network": true}}`
	}
	const size = 1_000_000
	inet.Start(t, "socat", "-t", "30", "TCP-LISTEN:5001,reuseaddr,fork", fmt.Sprintf("SYSTEM:head -c %d /dev/zero", size))
	waitListeners(t, inet, 5001, 1)

	space := &m0Space{builder: inet, spec: "/src/lab/maps/p2p.yaml", env: []string{"SERVER_1_IPV4=" + relay4.String()}}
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
	waitStatusFor(t, dev, 2*time.Minute, nil, mapApplied(version), activeLink("p2p"), health("ok"))

	// Traffic comes to a way only once it has been up for a while.
	downloads := func() error { return downloadsPast(t, relay, dev, site, size) }
	lab.Eventually(t, 90*time.Second, downloads)

	p2p := wayOf(t, sent, lab.NetDevices)
	leak(dev, lab.NetDevices, p2p)
	ping(t, dev, site)

	routerB.MustExec(t, "nft", fmt.Sprintf(`table inet cut { chain forward { type filter hook forward priority -10; ip protocol udp ip saddr != %[1]v ip daddr != %[1]v drop; }; }`, relay4))
	cut := time.Now()
	lab.Eventually(t, deadBound, func() error {
		_, err := execRead(dev, 5*time.Second, "ping", "-c", "1", "-W", "1", site.String())
		return err
	})
	t.Logf("the relay carries the traffic %v after the cut", time.Since(cut))
	waitStatus(t, dev, health("ok"), noActiveLink("p2p"))
	routerB.MustExec(t, "nft", "delete", "table", "inet", "cut")
	// A minute after an attempt that failed is the next.
	lab.Eventually(t, 4*time.Minute, downloads)
	t.Logf("the p2p link is back %v after the cut", time.Since(cut))

	if err := sent.Complete(); err != nil {
		t.Fatal(err)
	}
	if n := leaked(sent.Packets(), lab.NetDevices, p2p); n > 0 {
		t.Errorf("device-a sent %d packets of others to the learned address", n)
	}
	// Without the kill switch they do get out.
	dev.MustExec(t, "thinkpol", "kill-switch", "off")
	open := routerA.Capture(t, fmt.Sprintf("src host %v", dev.IPv4(lab.NetDevices)))
	tried := leak(dev, lab.NetDevices, p2p)
	if n := leaked(open.Stop(), lab.NetDevices, p2p); n < tried {
		t.Errorf("%d packets with the kill switch off: the check sees too little", n)
	}
}

// downloadsPast: dev gets size bytes from port 5001 at from, not through relay.
func downloadsPast(t *testing.T, relay, dev *lab.Node, from netip.Addr, size int) error {
	t.Helper()
	relayed := func() int {
		n, err := strconv.Atoi(strings.TrimSpace(relay.MustExec(t, "cat", "/sys/class/net/"+relay.Interface(lab.NetServers)+"/statistics/rx_bytes")))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := relayed()
	got, err := execRead(dev, 60*time.Second, "sh", "-c", fmt.Sprintf("socat -u TCP:%v:5001,connect-timeout=20 - | wc -c", from))
	if strings.TrimSpace(got) != strconv.Itoa(size) {
		return fmt.Errorf("the download brought %q: %w", got, err)
	}
	if n := relayed() - before; n > size/10 {
		return fmt.Errorf("%d bytes came to the relay during a download of %d", n, size)
	}
	return nil
}

// wayOf is where the UDP in sent that leaves by network went, what carried the most.
func wayOf(t *testing.T, sent *lab.Capture, network string) netip.AddrPort {
	t.Helper()
	type way struct {
		from uint16
		to   netip.AddrPort
	}
	packets, most := map[way]int{}, way{}
	for _, p := range sent.Packets() {
		if w := (way{p.SrcPort, netip.AddrPortFrom(p.Dst, p.DstPort)}); p.Network == network && p.Proto == lab.ProtoUDP {
			if packets[w]++; packets[w] > packets[most] {
				most = w
			}
		}
	}
	if packets[most] < 100 {
		t.Fatalf("no p2p link in what was sent: %v", packets)
	}
	return most.to
}

// leak has other programs of dev send to a learned address by network, past the
// tunnel, and says how many tried.
func leak(dev *lab.Node, network string, to netip.AddrPort) int {
	past := "so-bindtodevice=" + dev.Interface(network)
	others := [][]string{
		{"ping", "-c", "2", "-W", "1", "-I", dev.Interface(network), to.Addr().String()},
		{"sh", "-c", fmt.Sprintf("echo leak | socat - UDP:%v,%s", to, past)},
		{"sh", "-c", fmt.Sprintf("echo leak | socat - UDP:%v:53,%s", to.Addr(), past)},
		{"sh", "-c", fmt.Sprintf("echo leak | socat - TCP:%v,connect-timeout=2,%s", to, past)},
	}
	for _, args := range others {
		_, _ = execResult(dev, 10*time.Second, args...)
	}
	return len(others)
}

// leaked are the packets of leak that got out by network.
func leaked(packets []lab.Packet, network string, to netip.AddrPort) (n int) {
	for _, p := range packets {
		if p.Network == network && p.Dst == to.Addr() && (p.Proto != lab.ProtoUDP || strings.HasPrefix(string(p.Payload), "leak")) {
			n++
		}
	}
	return n
}

// TestAP2PLinkBetweenDevices: device-a and device-b (lab/maps/p2pdevices.yaml) reach
// each other without the server, from two homes or in one, with the kill switch on, and
// where the space routes nothing but its own network. Traffic goes
// through the server at once and by the link once that is up; a while after the last of
// it they send each other nothing, and in one house find each other again without
// the server. Cut, the traffic is the server's.
func TestAP2PLinkBetweenDevices(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]twoDevices{
		"two homes":                           {},
		"one house":                           {house: true},
		"two homes, only the space's network": {mode: "lan"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k.run(t)
		})
	}
}

type twoDevices struct {
	house bool
	mode  string // "": tunnel, with the kill switch

	a, b, relay *lab.Node
	network     string // device-b's
}

func (k *twoDevices) run(t *testing.T) {
	other := lab.NodeSpec{Name: lab.DeviceB, Networks: []string{netHome}, Gateway: homeRouterB}
	if k.house {
		other.Networks, other.Gateway = []string{lab.NetDevices}, homeRouterA
	}
	k.network = other.Networks[0]
	l := homes(t, false, other)
	k.a, k.b, k.relay = l.Node(lab.DeviceA), l.Node(lab.DeviceB), l.Node(lab.Server1)
	inet, relay4 := l.Node(lab.Internet), k.relay.IPv4(lab.NetServers)
	space := &m0Space{builder: inet, spec: "/src/lab/maps/p2pdevices.yaml", env: []string{"SERVER_1_IPV4=" + relay4.String()}}
	inet.MustExec(t, "sh", "-ec", `mkdir -p /tmp/m0 && cd /tmp/m0
		tpol-admin space keygen -out keys >/dev/null
		thinkpol keygen -out keys server-1 device-a device-b >/dev/null`)
	envelope, version := space.build(t)
	space.install(t, k.relay, k.relay.Name, envelope)
	configure(t, k.relay, egressTo(netip.PrefixFrom(inet.IPv4(lab.NetServers), 24).Masked()))
	startUp(t, k.relay)
	a4, b4 := netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")

	// What a device sends to neither the server nor the space.
	past := fmt.Sprintf("outbound and ip and not host %v and not net 100.64.0.0/10 and not net 127.0.0.0/8", relay4)
	fromA, fromB := k.a.Capture(t, past), k.b.Capture(t, past)
	devices := []*lab.Node{k.a, k.b}
	for _, n := range devices {
		space.install(t, n, n.Name, envelope)
		args := []string{}
		if k.mode == "" {
			configure(t, n, `{"defaults": {"kill_switch": true}}`)
		} else {
			args = append(args, "-mode", k.mode)
		}
		startUp(t, n, args...)
	}
	for _, n := range devices {
		waitStatusFor(t, n, 2*time.Minute, nil, mapApplied(version), reach(1, 1), health("ok"))
	}

	const size = 1_000_000
	k.b.Start(t, "socat", "-t", "30", "TCP-LISTEN:5001,reuseaddr,fork", fmt.Sprintf("SYSTEM:head -c %d /dev/zero", size))
	waitListeners(t, k.b, 5001, 1)
	// device-a is the one that dials: device-b's traffic wakes it.
	k.answersAtOnce(t, k.b, a4)
	linked := func() error { return downloadsPast(t, k.relay, k.a, b4, size) }
	lab.Eventually(t, 90*time.Second, linked)
	for _, n := range devices {
		waitStatus(t, n, activeLink("p2p"), reach(1, 1), health("ok"))
	}
	toB, toA := wayOf(t, fromA, lab.NetDevices), wayOf(t, fromB, k.network)
	if k.house && (toB.Addr() != k.b.IPv4(k.network) || toA.Addr() != k.a.IPv4(lab.NetDevices)) {
		t.Errorf("in one house the link goes to %v and %v", toB, toA)
	}
	if k.mode == "" {
		leak(k.a, lab.NetDevices, toB)
		leak(k.b, k.network, toA)
		if n := leaked(fromA.Packets(), lab.NetDevices, toB) + leaked(fromB.Packets(), k.network, toA); n > 0 {
			t.Errorf("the devices sent %d packets of others to the learned addresses", n)
		}
	}

	k.fallsSilent(t, past)
	if k.house {
		k.meetWithoutTheServer(t, l, b4)
	}
	k.answersAtOnce(t, k.a, b4)
	lab.Eventually(t, 90*time.Second, linked)

	// Between the two only the server is left.
	at := k.b
	if !k.house {
		at = l.Node(homeRouterB)
	}
	drop := fmt.Sprintf("priority -10; ip protocol udp ip saddr != %[1]v ip daddr != %[1]v drop;", relay4)
	at.MustExec(t, "nft", fmt.Sprintf(`table inet cut {
		chain forward { type filter hook forward %[1]s }
		chain in { type filter hook input %[1]s }
		chain out { type filter hook output %[1]s }
	}`, drop))
	cut := time.Now()
	lab.Eventually(t, deadBound, func() error {
		_, err := execRead(k.a, 5*time.Second, "ping", "-c", "1", "-W", "1", b4.String())
		return err
	})
	t.Logf("the server carries the traffic %v after the cut", time.Since(cut))
	waitStatus(t, k.a, health("ok"), noActiveLink("p2p"))

	if k.mode == "" { // Without the kill switch the others do get out.
		k.a.MustExec(t, "thinkpol", "kill-switch", "off")
		open := k.a.Capture(t, past)
		tried := leak(k.a, lab.NetDevices, toB)
		if n := leaked(open.Stop(), lab.NetDevices, toB); n < tried {
			t.Errorf("%d packets with the kill switch off: the check sees too little", n)
		}
	}
}

// answersAtOnce: while the link opens the traffic doesn't wait.
func (k *twoDevices) answersAtOnce(t *testing.T, from *lab.Node, to netip.Addr) {
	t.Helper()
	res, err := execResult(from, 30*time.Second, "ping", "-c", "20", "-i", "0.2", "-W", "2", to.String())
	if _, n, perr := pingReceived(res.Stdout); perr != nil || n < 15 {
		t.Errorf("%d of 20 pings from %s answered while the link opened: %v, %v\n%s", n, from.Name, err, perr, res.Stdout)
	}
}

// meetWithoutTheServer: the link was closed and each device forgot its session with the
// other, but not the last way.
func (k *twoDevices) meetWithoutTheServer(t *testing.T, l *lab.Lab, b4 netip.Addr) {
	t.Helper()
	goneServer(t, l)
	gone := time.Now()
	reaches(t, k.a, b4, time.Minute)
	t.Logf("device-b is reached %v after the server went", time.Since(gone))
	waitStatus(t, k.a, activeLink("p2p"))
	k.relay.MustExec(t, "nft", "delete table inet gone")
	for _, n := range []*lab.Node{k.a, k.b} {
		waitStatusFor(t, n, 2*time.Minute, nil, reach(1, 1), health("ok"))
	}
}

// fallsSilent: a while after the last traffic the link is gone, no trouble in anyone's
// eyes, and all that the devices send is their links' probes to the server.
func (k *twoDevices) fallsSilent(t *testing.T, past string) {
	t.Helper()
	for _, n := range []*lab.Node{k.a, k.b} {
		st := waitStatusFor(t, n, 5*time.Minute, nil, noActiveLink("p2p"), reach(1, 1), health("ok"))
		if len(st.DataPlane.Neighbors) != 1 || len(st.EntryNodes) != 1 {
			t.Errorf("%s shows more than the server: %+v, %+v", n.Name, st.DataPlane.Neighbors, st.EntryNodes)
		}
	}
	time.Sleep(5 * time.Second) //nolint:forbidigo // nothing says that the link is closed on both sides
	var direct, server []*lab.Capture
	for _, n := range []*lab.Node{k.a, k.b} {
		direct = append(direct, n.Capture(t, past))
		server = append(server, n.Capture(t, "outbound and udp port 4500"))
	}
	time.Sleep(20 * time.Second) //nolint:forbidigo // silence is what is judged: a link left open is checked every 14 s or sooner
	for i, n := range []*lab.Node{k.a, k.b} {
		if got := len(direct[i].Stop()); got > 0 {
			t.Errorf("%s sent %d packets past the server with nothing to say", n.Name, got)
		}
		probes := 0
		for _, p := range server[i].Stop() {
			if !probeSized(p) {
				t.Errorf("%s sent the server %d bytes with nothing to say", n.Name, len(p.Payload))
			}
			probes++
		}
		if probes == 0 {
			t.Errorf("the capture of %s saw nothing: it proves nothing", n.Name)
		}
	}
}

func noActiveLink(transport string) statusCheck {
	return func(st nodeStatus) error {
		if activeLink(transport)(st) == nil {
			return fmt.Errorf("the %s link is still in use", transport)
		}
		return nil
	}
}
