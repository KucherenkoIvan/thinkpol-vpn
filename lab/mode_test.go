//go:build lab

package lab_test

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestTheModeAndAddressesChangeByACallAlone: connected, with the kill switch on,
// device-a goes to mode lan and back by `thinkpol mode` alone. Its internet traffic
// follows, server-1 answers in both, and going back nothing leaves in the clear once
// the kill switch is in place, which is before the routes go; traffic for the space
// never does. Then each way to send an address, at once. A restart keeps all of it.
func TestTheModeAndAddressesChangeByACallAlone(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, abroadTopology)
	server, dev, router, internet, far := l.Node(lab.Server1), l.Node(lab.DeviceA), l.Node(lab.Router), l.Node(lab.Internet), l.Node(abroad)
	for site, addrs := range map[*lab.Node][2]netip.Addr{internet: {domestic4, domestic6}, far: {foreign4, foreign6}} {
		site.MustExec(t, "ip", "addr", "add", addrs[0].String()+"/32", "dev", "lo")
		site.MustExec(t, "ip", "addr", "add", addrs[1].String()+"/128", "dev", "lo")
		router.MustExec(t, "ip", "route", "add", addrs[0].String(), "via", site.IPv4(lab.NetServers).String())
		router.MustExec(t, "ip", "-6", "route", "add", addrs[1].String(), "via", site.IPv6(lab.NetServers).String())
	}
	space := newM0Space(t, internet, server)
	space.spec = "/src/lab/maps/routetable.yaml"
	space.env = append(space.env, "DM_LIST=/tmp/m0/lists/dm.geoip")
	internet.WriteFile(t, "/tmp/m0/domestic.csv", []byte(domesticList))
	internet.MustExec(t, "sh", "-ec", "cd /tmp/m0 && tpol-admin lists build -only dm -out lists domestic.csv >/dev/null")
	envelope, v1 := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	waitLog(t, startUp(t, server), workerApplied(v1))
	up := startUp(t, dev)
	waitStatus(t, dev, mapApplied(v1), routeTableEnforced, linkUp)
	s4, s6 := space.overlay(1)
	thinkpol := func(args ...string) string {
		t.Helper()
		return dev.MustExec(t, append([]string{"thinkpol"}, args...)...)
	}
	// inTheClear are the packets to dst that left by the device's own network.
	inTheClear := func(c *lab.Capture, dst netip.Addr) (at []time.Time) {
		for _, p := range c.Packets() {
			if p.Dst == dst && p.Network != "" {
				at = append(at, p.Time)
			}
		}
		return at
	}
	goes := func(when string, dst netip.Addr, want string) {
		t.Helper()
		c := dev.Capture(t, "icmp or icmp6")
		answered, out, err := pingAnswers(dev, pingNoReplyOrRoute, "-c", "10", "-i", "0.2", "-W", "2", dst.String())
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Complete(); err != nil {
			t.Fatal(err)
		}
		got := "nowhere"
		switch clear := len(inTheClear(c, dst)) > 0; {
		case clear && answered:
			got = "direct"
		case clear:
			got = "direct, unanswered"
		case answered:
			got = "tunnel"
		}
		if got != want {
			t.Errorf("%s: %s goes %s, want %s\n%s", when, dst, got, want, out)
		}
	}
	mode := func(when, name string) {
		t.Helper()
		if got := thinkpol("mode"); !strings.HasPrefix(got, "mode: "+name+"; ") {
			t.Errorf("%s: %q, want mode %s", when, got, name)
		}
		if on, active := strings.Contains(thinkpol("kill-switch"), "on, "), strings.Contains(thinkpol("kill-switch"), "(in place)"); !on || active != (name == "tunnel") {
			t.Errorf("%s: kill switch on %v, in place %v", when, on, active)
		}
		ping(t, dev, s4)
		ping(t, dev, s6)
	}

	thinkpol("kill-switch", "on")
	mode("at first", "tunnel")
	goes("at first", foreign4, "tunnel")

	whole := dev.Capture(t, "icmp or icmp6")
	thinkpol("mode", "lan")
	mode("to lan", "lan")
	goes("to lan", foreign4, "direct")
	goes("to lan", foreign6, "direct")

	var streams []*lab.Process
	for _, dst := range []netip.Addr{foreign4, foreign6, s4} {
		streams = append(streams, dev.Start(t, "ping", "-i", "0.02", "-W", "1", dst.String()))
	}
	whole.WaitFor(t, 10*time.Second, func(p lab.Packet) bool { return p.Dst == foreign6 && p.Network != "" })
	said := len(up.Output())
	thinkpol("mode", "tunnel")
	mode("back to tunnel", "tunnel")
	for _, p := range streams {
		_ = p.Stop()
	}
	goes("back to tunnel", foreign4, "tunnel")
	if err := whole.Complete(); err != nil {
		t.Fatal(err)
	}
	// The one of the break has no TUN to let out.
	closed := regexp.MustCompile(`time=(\S+) level=INFO msg="kill switch in place" .*tunnel=off`).FindStringSubmatch(up.Output()[said:])
	if closed == nil {
		t.Fatalf("no kill switch for the break:\n%s", up.Output()[said:])
	}
	from, err := time.Parse(time.RFC3339Nano, closed[1])
	if err != nil {
		t.Fatal(err)
	}
	from = from.Add(time.Millisecond) // the log's precision
	for _, dst := range []netip.Addr{foreign4, foreign6} {
		if at := inTheClear(whole, dst); len(at) == 0 || slices.MaxFunc(at, time.Time.Compare).After(from) {
			t.Errorf("%d packets to %s in the clear, the last at %v; want some, none after %v", len(at), dst, at[max(len(at)-1, 0):], from)
		}
	}
	for _, dst := range []netip.Addr{s4, s6} {
		if at := inTheClear(whole, dst); len(at) != 0 {
			t.Errorf("%d packets for the space's own %s in the clear", len(at), dst)
		}
	}

	thinkpol("address", "203.0.113.0/24", "direct")
	goes("its network direct", foreign4, "direct")
	thinkpol("address", foreign4.String(), "tunnel")
	goes("itself by the tunnel", foreign4, "tunnel")
	thinkpol("address", foreign4.String(), "block")
	goes("itself blocked", foreign4, "nowhere")
	thinkpol("address", domestic4.String(), "direct")
	goes("another direct", domestic4, "direct")

	own := thinkpol("address")
	restart := func() {
		t.Helper()
		if err := up.Stop(); err != nil {
			t.Fatal(err)
		}
		up = startUp(t, dev)
		waitStatus(t, dev, mapApplied(v1), routeTableEnforced, linkUp)
	}
	restart()
	mode("restarted", "tunnel")
	if got := thinkpol("address"); got != own || strings.Count(own, "\n") != 3 {
		t.Errorf("restarted: address rules\n%s, had\n%s", got, own)
	}
	goes("restarted", foreign4, "nowhere")
	goes("restarted", domestic4, "direct")
	thinkpol("mode", "lan")
	restart()
	mode("restarted in lan", "lan")
	goes("restarted in lan", foreign4, "direct")
}
