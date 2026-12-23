//go:build lab

package lab_test

import (
	"bytes"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// The harness itself: a device reaches the internet target through the
// router over IPv4 and IPv6, the router sees it, the links delay, and nothing
// else routes.
func TestSmoke(t *testing.T) {
	t.Parallel()
	l := lab.Start(t, lab.Standard().Only(lab.Router, lab.DeviceA, lab.Internet))
	device, router, internet := l.Node(lab.DeviceA), l.Node(lab.Router), l.Node(lab.Internet)

	for _, family := range []struct {
		name string
		addr func(*lab.Node, string) netip.Addr
	}{
		{"ipv4", (*lab.Node).IPv4},
		{"ipv6", (*lab.Node).IPv6},
	} {
		t.Run(family.name, func(t *testing.T) {
			src, dst := family.addr(device, lab.NetDevices), family.addr(internet, lab.NetServers)
			if !src.IsValid() || !dst.IsValid() {
				t.Fatalf("no %s addresses: %v → %v", family.name, src, dst)
			}

			capture := router.Capture(t, "udp port 9999")
			// bash's /dev/udp sends a datagram without needing a client tool;
			// a few, since the links lose some.
			device.MustExec(t, "bash", "-c", `for i in 1 2 3 4 5; do echo "hello lab" > /dev/udp/`+dst.String()+`/9999; done`)
			in := capture.WaitFor(t, 10*time.Second, func(p lab.Packet) bool {
				return p.Network == lab.NetDevices && !p.Outgoing
			})
			out := capture.WaitFor(t, 10*time.Second, func(p lab.Packet) bool {
				return p.Network == lab.NetServers && p.Outgoing
			})
			for _, p := range []lab.Packet{in, out} {
				if p.Src != src || p.Dst != dst || p.Proto != lab.ProtoUDP || p.DstPort != 9999 {
					t.Errorf("unexpected packet at the router: %+v", p)
				}
				if !bytes.Equal(p.Payload, []byte("hello lab\n")) {
					t.Errorf("payload %q", p.Payload)
				}
			}

			ping := router.Capture(t, "icmp or icmp6")
			pinged := device.MustExec(t, "ping", "-c", "5", "-i", "0.2", "-W", "2", dst.String())
			if !regexp.MustCompile(`min/avg/max/mdev = ([2-9]\d|\d{3,})\.`).MatchString(pinged) {
				t.Errorf("a round trip takes less than the links' 20 ms:\n%s", pinged)
			}
			var requests, replies int
			for _, p := range ping.Stop() {
				switch {
				case p.Src == src && p.Dst == dst:
					requests++
				case p.Src == dst && p.Dst == src:
					replies++
				}
			}
			// each one crosses the router: seen arriving and leaving
			if requests < 4 || replies < 4 {
				t.Errorf("router saw %d requests and %d replies, want 4 each", requests, replies)
			}
		})
	}

	// The lab leads nowhere else: no route out, no name but its own.
	t.Run("hermetic", func(t *testing.T) {
		if out := router.MustExec(t, "sh", "-c", "ip -4 route show default; ip -6 route show default"); out != "" {
			t.Errorf("router has a default route: %s", out)
		}
		noPing(t, device, "-c", "2", "-W", "1", "192.0.2.1")
		if out := device.MustExec(t, "getent", "ahostsv4", lab.Internet); !strings.HasPrefix(out, internet.IPv4(lab.NetServers).String()) {
			t.Errorf("internet resolves to %q", out)
		}
		wantNoLookup(t, device, "an outside name on a device", "getent", "hosts", "example.com")
	})

	// The machine's own settings, the ones a node shares with it, are out
	// of every node's reach.
	t.Run("host", func(t *testing.T) {
		for _, path := range []string{"/proc/sys/kernel/panic", "/proc/sys/vm/swappiness", "/proc/sysrq-trigger", "/sys/module/kernel/parameters/panic"} {
			if _, err := execResult(device, execTimeout, "sh", "-c", `: >> "$0"`, path); err == nil {
				t.Errorf("a node can write %s", path)
			}
		}
	})
}
