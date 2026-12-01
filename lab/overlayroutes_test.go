//go:build lab

package lab_test

import (
	"context"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// otherVPN is the stand-in for another VPN's full tunnel on device-a: a
// kernel WireGuard link to server-1, over server-1's IPv6 address (pinned
// to the physical route, as a VPN pins its server's). It carries both
// families' split defaults (an exit node's), so the IPv4 link to
// server-1 goes through it, and its own /16 inside the space's network
// (100.64.0.0/10), which holds the node addresses and their neighbours.
const (
	otherVPN     = "othervpn0"
	otherVPNPort = "51999"
	otherVPNNet  = "100.64.0.0/16"
)

// markCounter is an nftables table on device-a that counts the packets it
// sends with the links' firewall mark (0x7470): with routes "overlay" the
// links' sockets must carry none.
const markCounter = "tp296mark"

// TestOverlayRoutesLeaveTheRestToAnotherVPN runs device-a with routes
// "overlay" beside a stand-in for another VPN's full tunnel: only the
// other nodes' overlay addresses go into the TUN; the other VPN keeps its
// subnet inside the space's network (the node addresses' neighbours too),
// its exit, and the links to server-1, which carry no mark. A crash that
// takes the TUN along leaves the node addresses unreachable, never sent
// to the other VPN's routes around them or on one of them exactly. The
// kill switch can't be turned on, there is no leak guard, and a stop
// leaves the other VPN's routes as they were.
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
		_, _ = dev.Exec(ctx, "nft", "delete", "table", "inet", markCounter)
		_, _ = server.Exec(ctx, "ip", "link", "del", otherVPN)
	})
	link4, link6 := server.IPv4(lab.NetServers), server.IPv6(lab.NetServers)
	keys := map[*lab.Node]string{}
	for _, n := range []*lab.Node{dev, server} {
		n.MustExec(t, "sh", "-ec", "umask 077 && wg genkey > /tmp/othervpn.key")
		keys[n] = strings.TrimSpace(n.MustExec(t, "sh", "-ec", "wg pubkey < /tmp/othervpn.key"))
	}
	// wg's own fopen of the key file is refused in a lab node: a pipe.
	server.MustExec(t, "bash", "-ec", `ip link add `+otherVPN+` type wireguard
		wg set `+otherVPN+` private-key <(cat /tmp/othervpn.key) listen-port `+otherVPNPort+` peer `+keys[dev]+` allowed-ips 10.97.0.2/32,fd97::2/128
		ip addr add 10.97.0.1/24 dev `+otherVPN+`
		ip addr add fd97::1/64 dev `+otherVPN+`
		ip link set `+otherVPN+` up`)
	dev.MustExec(t, "bash", "-ec", `ip -6 route add `+link6.String()+`/128 via `+router.IPv6(lab.NetDevices).String()+`
		ip link add `+otherVPN+` type wireguard
		wg set `+otherVPN+` private-key <(cat /tmp/othervpn.key) peer `+keys[server]+` allowed-ips 0.0.0.0/0,::/0 endpoint [`+link6.String()+`]:`+otherVPNPort+`
		ip addr add 10.97.0.2/24 dev `+otherVPN+`
		ip addr add fd97::2/64 dev `+otherVPN+`
		ip link set `+otherVPN+` up
		ip route add 0.0.0.0/1 dev `+otherVPN+`
		ip route add 128.0.0.0/1 dev `+otherVPN+`
		ip -6 route add ::/1 dev `+otherVPN+`
		ip -6 route add 8000::/1 dev `+otherVPN+`
		ip route add `+otherVPNNet+` dev `+otherVPN)
	s4, s6 := space.overlay(1)
	b4, _ := space.overlay(3) // device-b's: a node address, though device-b isn't in this lab
	// Another route on a node address itself: the tunnel's lookup comes
	// first, so it never gets device-b's traffic.
	dev.MustExec(t, "ip", "route", "add", b4.String()+"/32", "dev", otherVPN)
	// The stand-in carries: server-1 answers through it.
	ping(t, dev, link4)
	ping(t, dev, netip.MustParseAddr("10.97.0.1"))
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
		"100.64.0.9": otherVPN, "100.64.200.1": otherVPN, // the other VPN's subnet, around the node addresses
		"100.80.0.1":  otherVPN,                             // the space's network, no node: the OS's routing (the exit)
		"203.0.113.7": otherVPN, "2001:db8:ab::7": otherVPN, // the other VPN's exit
		link4.String(): otherVPN, link6.String(): "eth", // the links, unmarked: the IPv4 one through the other VPN, the IPv6 one its pinned underlay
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

	up = startUp(t, dev, "-map-poll", "1s", "-routes", "overlay")
	waitStatus(t, dev, mapApplied(v1), routeTableEnforced, linkUp)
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
	if n := marked(); n != 0 {
		t.Errorf("%d packets left with the links' mark", n)
	}
	if err := srv.Stop(); err != nil {
		t.Errorf("server-1: %v", err)
	}
}
