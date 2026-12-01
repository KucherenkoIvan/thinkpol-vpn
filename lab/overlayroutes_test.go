//go:build lab

package lab_test

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// otherVPN is the stand-in for another VPN's full tunnel on device-a, laid
// out as NetBird lays out an exit node: a kernel WireGuard link to the
// router, which forwards what comes out of it; both families' defaults
// into it in a table of its own (otherVPNTable), looked up by a rule
// ahead of thinkpol's for every packet without its own mark, after a rule
// that looks main up first, its defaults suppressed (otherVPNRules). Main
// holds its own /16 inside the space's network (100.64.0.0/10), which
// holds the node addresses and their neighbours. The links to server-1
// go through it.
const (
	otherVPN      = "othervpn0"
	otherVPNPort  = "51999"
	otherVPNNet   = "100.64.0.0/16"
	otherVPNTable = "7120"
	otherVPNMark  = "0x1bd00"
)

// otherVPNRules are NetBird's policy rules, both families.
var otherVPNRules = [][]string{
	{"pref", "105", "lookup", "main", "suppress_prefixlength", "0"},
	{"pref", "110", "not", "fwmark", otherVPNMark, "lookup", otherVPNTable},
}

// markCounter is an nftables table on device-a that counts the packets it
// sends with the links' firewall mark (0x7470): with routes "overlay" the
// links' sockets must carry none.
const markCounter = "tp296mark"

// TestOverlayRoutesLeaveTheRestToAnotherVPN runs device-a with routes
// "overlay" beside a stand-in for another VPN's full tunnel whose rules
// come ahead of thinkpol's: only the other nodes' overlay addresses go
// into the TUN; the other VPN keeps its subnet inside the space's network
// (the node addresses' neighbours too), its exit, and the links to
// server-1, which carry no mark. A crash that takes the TUN along leaves
// the node addresses unreachable, never sent to the other VPN's routes
// around them or, in its own table, on one of them exactly. A route of
// its own in main on a node address keeps that address (the start isn't
// refused). The route table's routes in main follow the nodes: none are
// left after a mode switch, a node leaving or a stop. The kill switch
// can't be turned on, there is no leak guard, and a stop leaves the other
// VPN's routes as they were.
func TestOverlayRoutesLeaveTheRestToAnotherVPN(t *testing.T) {
	t.Parallel()
	l := tunnelPool.Acquire(t)
	server, dev, router := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.Router)
	space := newM0Space(t, router, server)
	envelope, v1 := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
		defer cancel()
		_, _ = dev.Exec(ctx, "ip", "link", "del", otherVPN) // its routes go with it
		for _, r := range otherVPNRules {
			_, _ = dev.Exec(ctx, append([]string{"ip", "-4", "rule", "del"}, r...)...)
			_, _ = dev.Exec(ctx, append([]string{"ip", "-6", "rule", "del"}, r...)...)
		}
		_, _ = dev.Exec(ctx, "nft", "delete", "table", "inet", markCounter)
		_, _ = router.Exec(ctx, "ip", "link", "del", otherVPN)
	})
	link4, link6 := server.IPv4(lab.NetServers), server.IPv6(lab.NetServers)
	keys := map[*lab.Node]string{}
	for _, n := range []*lab.Node{dev, router} {
		n.MustExec(t, "sh", "-ec", "umask 077 && wg genkey > /tmp/othervpn.key")
		keys[n] = strings.TrimSpace(n.MustExec(t, "sh", "-ec", "wg pubkey < /tmp/othervpn.key"))
	}
	// wg's own fopen of the key file is refused in a lab node: a pipe.
	router.MustExec(t, "bash", "-ec", `ip link add `+otherVPN+` type wireguard
		wg set `+otherVPN+` private-key <(cat /tmp/othervpn.key) listen-port `+otherVPNPort+` peer `+keys[dev]+` allowed-ips 10.97.0.2/32,fd97::2/128
		ip addr add 10.97.0.1/24 dev `+otherVPN+`
		ip addr add fd97::1/64 dev `+otherVPN+`
		ip link set `+otherVPN+` up`)
	dev.MustExec(t, "bash", "-ec", `ip link add `+otherVPN+` type wireguard
		wg set `+otherVPN+` private-key <(cat /tmp/othervpn.key) fwmark `+otherVPNMark+` peer `+keys[router]+` allowed-ips 0.0.0.0/0,::/0 endpoint `+router.IPv4(lab.NetDevices).String()+`:`+otherVPNPort+`
		ip addr add 10.97.0.2/24 dev `+otherVPN+`
		ip addr add fd97::2/64 dev `+otherVPN+`
		ip link set `+otherVPN+` up
		ip route add 0.0.0.0/0 dev `+otherVPN+` table `+otherVPNTable+`
		ip -6 route add ::/0 dev `+otherVPN+` table `+otherVPNTable+`
		ip route add `+otherVPNNet+` dev `+otherVPN)
	for _, r := range otherVPNRules {
		dev.MustExec(t, append([]string{"ip", "-4", "rule", "add"}, r...)...)
		dev.MustExec(t, append([]string{"ip", "-6", "rule", "add"}, r...)...)
	}
	s4, s6 := space.overlay(1)
	b4, b6 := space.overlay(3) // device-b's: node addresses, though device-b isn't in this lab
	// Another route on a node address itself, in the other VPN's table
	// (a peer of its own): main's copy of the node route comes first, so
	// it never gets device-b's traffic. And one in main on device-b's
	// IPv6 address, which the route table leaves alone: it keeps that
	// address, ahead of the tunnel's lookup.
	dev.MustExec(t, "ip", "route", "add", b4.String()+"/32", "dev", otherVPN, "table", otherVPNTable)
	dev.MustExec(t, "ip", "-6", "route", "add", b6.String()+"/128", "dev", otherVPN)
	// The stand-in carries: server-1 answers through it.
	ping(t, dev, link4)
	ping(t, dev, link6)
	otherRoutes := func() string {
		t.Helper()
		return dev.MustExec(t, "sh", "-c", "ip route show dev "+otherVPN+"; ip -6 route show dev "+otherVPN+" | grep -v fe80")
	}
	before := otherRoutes()
	dev.MustExec(t, "sh", "-ec", `nft add table inet `+markCounter+`
		nft add chain inet `+markCounter+` out '{ type filter hook output priority 0; }'
		nft add rule inet `+markCounter+` out meta mark 0x7470 counter`)
	marked := func() uint64 {
		t.Helper()
		m := regexp.MustCompile(`counter packets (\d+)`).FindStringSubmatch(dev.MustExec(t, "nft", "list", "chain", "inet", markCounter, "out"))
		if m == nil {
			t.Fatal("no mark counter")
		}
		n, _ := strconv.ParseUint(m[1], 10, 64)
		return n
	}
	sent := func() uint64 {
		t.Helper()
		n, err := strconv.ParseUint(strings.TrimSpace(dev.MustExec(t, "cat", "/sys/class/net/"+otherVPN+"/statistics/tx_packets")), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	routes := func(when string, want map[string]string) {
		t.Helper()
		for dst, to := range want {
			got, err := routeDev(dev, execTimeout, dst)
			if err != nil {
				t.Fatal(err)
			}
			if to == otherVPN && strings.Contains(got, "dev "+otherVPN) {
				continue
			}
			if got != to {
				t.Errorf("%s: route to %s: %s, want %s", when, dst, strings.TrimSpace(got), to)
			}
		}
	}

	// mainRoutes are the route table's routes in main (protocol 86).
	mainRoutes := func() (string, string) {
		t.Helper()
		return dev.MustExec(t, "ip", "-4", "route", "show", "table", "main", "proto", "86"),
			dev.MustExec(t, "ip", "-6", "route", "show", "table", "main", "proto", "86")
	}

	srv := startUp(t, server, "-map-poll", "1s")
	up := startUp(t, dev, "-map-poll", "1s", "-routes", "overlay")
	waitLog(t, srv, workerApplied(v1))
	st := waitStatus(t, dev, mapApplied(v1), routeTableEnforced, linkUp)
	if st.RouteScope != "overlay" {
		t.Errorf("status route_scope %q, want overlay", st.RouteScope)
	}
	waitLog(t, up, `routes: overlay only`)
	tx := sent()
	ping(t, dev, s4)
	ping(t, dev, s6)
	if got := sent(); got <= tx {
		t.Errorf("the overlay's pings sent nothing through the other VPN: the links didn't go through it")
	}
	if n := marked(); n != 0 {
		t.Errorf("%d packets left with the links' mark", n)
	}

	routes("connected", map[string]string{
		s4.String(): "thinkpol0", s6.String(): "thinkpol0", b4.String(): "thinkpol0", // the nodes
		b6.String():  otherVPN,                           // a foreign route in main on it
		"100.64.0.9": otherVPN, "100.64.200.1": otherVPN, // the other VPN's subnet, around the node addresses
		"100.80.0.1":  otherVPN,                             // the space's network, no node: the OS's routing (the exit)
		"203.0.113.7": otherVPN, "2001:db8:ab::7": otherVPN, // the other VPN's exit
		link4.String(): otherVPN, link6.String(): otherVPN, // the links, unmarked
	})
	tx = sent()
	if _, _, err := pingAnswers(dev, pingNoReplyOrRoute, "-c", "2", "-W", "1", "100.64.0.9"); err != nil {
		t.Fatal(err)
	}
	if got := sent(); got < tx+2 {
		t.Errorf("the other VPN sent %d packets for 2 pings into its subnet", got-tx)
	}

	v4, v6, err := policyRules(dev, execTimeout)
	if err != nil {
		t.Fatal(err)
	}
	for _, rules := range []string{v4, v6} {
		if !strings.Contains(rules, "5299:") || strings.Contains(rules, "5298:") || strings.Contains(rules, "5300:") || strings.Contains(rules, "5301:") {
			t.Errorf("policy rules, want 5299 alone:\n%s", rules)
		}
	}
	if res, err := dev.Exec(context.Background(), "nft", "list", "table", "inet", "thinkpol-guard"); err == nil {
		t.Errorf("the IPv6 leak guard is in place:\n%s", res.Stdout)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := dev.Exec(ctx, "thinkpol", "kill-switch", "on")
	if err == nil || res.ExitCode != 1 || !strings.Contains(res.Stderr, "[kill_switch_overlay_routes]") {
		t.Errorf("kill-switch on: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	if out := dev.MustExec(t, "thinkpol", "status"); !strings.Contains(out, "overlay only") {
		t.Errorf("the status doesn't say overlay only:\n%s", out)
	}

	// A crash takes the TUN along: the node addresses stay unreachable,
	// whatever the other VPN routes around them or on one of them.
	dev.MustExec(t, "pkill", "-KILL", "-f", "thinkpol up")
	select {
	case <-up.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the agent outlived its SIGKILL")
	}
	routes("the TUN gone", map[string]string{s4.String(): "unreachable", s6.String(): "unreachable", b4.String(): "unreachable", "100.64.0.9": otherVPN})
	tx = sent()
	if answered, out, err := pingAnswers(dev, pingNoReplyOrRoute, "-c", "2", "-W", "1", s4.String()); err != nil || answered {
		t.Errorf("the TUN gone, a ping to %s: answered %v, %v\n%s", s4, answered, err, out)
	}
	if got := sent(); got != tx {
		t.Errorf("the TUN gone, %d packets for a node address went to the other VPN", got-tx)
	}
	if v4, v6 := mainRoutes(); v4 == "" || v6 == "" {
		t.Errorf("the TUN gone, no unreachable routes left in main:\n%s\n%s", v4, v6)
	}

	// A start with routes "all" takes over the crashed run's routes:
	// none of the node routes in main is left.
	all := startUp(t, dev, "-map-poll", "1s")
	waitStatus(t, dev, mapApplied(v1), routeTableEnforced)
	if v4, v6 := mainRoutes(); v4 != "" || v6 != "" {
		t.Errorf("routes all: the overlay mode's routes left in main:\n%s\n%s", v4, v6)
	}
	if err := all.Stop(); err != nil {
		t.Errorf("device-a, routes all: %v", err)
	}
	allMarked := marked() // routes "all" marks its links' packets

	up = startUp(t, dev, "-map-poll", "1s", "-routes", "overlay")
	waitStatus(t, dev, mapApplied(v1), routeTableEnforced, linkUp)
	ping(t, dev, s4)
	if v4, v6 := mainRoutes(); !strings.Contains(v4, b4.String()+" dev thinkpol0") || !strings.Contains(v4, "unreachable "+b4.String()) {
		t.Errorf("before device-b leaves, main holds no route for it:\n%s\n%s", v4, v6)
	}
	// device-b leaves the space: its routes go, from main too.
	space.builder.MustExec(t, "sh", "-ec", `sed -e '/name: device-b/,+1d' -e '/\[.*device-b/d' /src/lab/maps/m0.yaml > /tmp/m0/m0-no-b.yaml`)
	space.spec = "/tmp/m0/m0-no-b.yaml"
	envelope2, v2 := space.build(t)
	putMap(t, server, envelope2)
	putMap(t, dev, envelope2)
	waitStatus(t, dev, mapApplied(v2), routeTableEnforced)
	if v4, v6 := mainRoutes(); strings.Contains(v4, b4.String()) || strings.Contains(v6, b6.String()) || !strings.Contains(v4, s4.String()) {
		t.Errorf("device-b gone, main:\n%s\n%s", v4, v6)
	}
	if v4, v6, err := routeTableRoutes(dev, execTimeout); err != nil {
		t.Fatal(err)
	} else if strings.Contains(v4, b4.String()) || strings.Contains(v6, b6.String()) {
		t.Errorf("device-b gone, its routes are left:\n%s\n%s", v4, v6)
	}
	ping(t, dev, s4)
	if err := up.Stop(); err != nil {
		t.Errorf("device-a: %v", err)
	}
	if after := otherRoutes(); after != before {
		t.Errorf("the other VPN's routes changed:\n%s\nwant\n%s", after, before)
	}
	if v4, v6, err := routeTableRoutes(dev, execTimeout); err != nil {
		t.Fatal(err)
	} else if v4 != "" || v6 != "" {
		t.Errorf("route-table routes left after the stop:\n%s\n%s", v4, v6)
	}
	if n := marked(); n != allMarked {
		t.Errorf("%d packets left with the links' mark", n-allMarked)
	}
	if err := srv.Stop(); err != nil {
		t.Errorf("server-1: %v", err)
	}
}
