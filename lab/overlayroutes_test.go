//go:build lab

package lab_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// otherVPN is the stand-in for another VPN's full tunnel on the device: a
// link of its own carrying both families' split defaults, which beat
// main's default routes as an exit node's do.
const otherVPN = "othervpn0"

// TestOverlayRoutesLeaveTheRestToAnotherVPN runs device-a with routes
// "overlay" beside a stand-in for another VPN's full tunnel (TP-296): the
// overlay works through the TUN, everything else keeps following the
// other VPN's routes, the links to server-1 included, and the route
// table holds only the overlay's lookup (no catch-all rule 5301, no leak
// guard). The kill switch can't be turned on, and a stop leaves the
// other VPN's routes as they were.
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
	})
	// A dummy link drops what it is given, where a real VPN would carry
	// the links to server-1 through its own tunnel: host routes via the
	// router stand in for that.
	link4, link6 := server.IPv4(lab.NetServers), server.IPv6(lab.NetServers)
	dev.MustExec(t, "sh", "-ec", `ip link add `+otherVPN+` type dummy
		ip link set `+otherVPN+` up
		ip route add 0.0.0.0/1 dev `+otherVPN+`
		ip route add 128.0.0.0/1 dev `+otherVPN+`
		ip -6 route add ::/1 dev `+otherVPN+`
		ip -6 route add 8000::/1 dev `+otherVPN+`
		ip route add `+link4.String()+` via `+router.IPv4(lab.NetDevices).String()+`
		ip -6 route add `+link6.String()+` via `+router.IPv6(lab.NetDevices).String())
	otherRoutes := func() string {
		t.Helper()
		return dev.MustExec(t, "sh", "-c", "ip route show dev "+otherVPN+"; ip -6 route show dev "+otherVPN+" | grep -v fe80")
	}
	before := otherRoutes()

	srv := startUp(t, server, "-map-poll", "1s")
	up := startUp(t, dev, "-map-poll", "1s", "-routes", "overlay")
	waitLog(t, srv, workerApplied(v1))
	st := waitStatus(t, dev, mapApplied(v1), routeTableEnforced, linkUp)
	if st.Routes != "overlay" {
		t.Errorf("status routes %q, want overlay", st.Routes)
	}
	waitLog(t, up, `routes: overlay only`)
	s4, s6 := space.overlay(1)
	ping(t, dev, s4)
	ping(t, dev, s6)

	for dst, want := range map[string]string{
		s4.String(): "thinkpol0", s6.String(): "thinkpol0",
		"203.0.113.7": otherVPN, "2001:db8:ab::7": otherVPN, "198.51.100.7": otherVPN,
		// The links follow main, unmarked: here the stand-in's routes.
		link4.String(): "eth", link6.String(): "eth",
	} {
		got, err := routeDev(dev, execTimeout, dst)
		if err != nil {
			t.Fatal(err)
		}
		if want == otherVPN && strings.Contains(got, "dev "+otherVPN) {
			continue
		}
		if got != want {
			t.Errorf("route to %s: %s, want %s", dst, strings.TrimSpace(got), want)
		}
	}
	// And traffic outside the overlay goes there: the dummy link counts
	// what it is given.
	sent := func() uint64 {
		t.Helper()
		n, err := strconv.ParseUint(strings.TrimSpace(dev.MustExec(t, "cat", "/sys/class/net/"+otherVPN+"/statistics/tx_packets")), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	tx := sent()
	if _, _, err := pingAnswers(dev, pingNoReplyOrRoute, "-c", "2", "-W", "1", "203.0.113.7"); err != nil {
		t.Fatal(err)
	}
	if got := sent(); got < tx+2 {
		t.Errorf("the other VPN's link sent %d packets for the 2 pings", got-tx)
	}

	v4, v6, err := policyRules(dev, execTimeout)
	if err != nil {
		t.Fatal(err)
	}
	for _, rules := range []string{v4, v6} {
		if !strings.Contains(rules, "5299:") || strings.Contains(rules, "5300:") || strings.Contains(rules, "5301:") {
			t.Errorf("policy rules, want 5299 and no 5300 or 5301:\n%s", rules)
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
	if err := srv.Stop(); err != nil {
		t.Errorf("server-1: %v", err)
	}
}
