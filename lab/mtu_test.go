//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestTCPCrossesAUDPLinkOnAnMTU1450Underlay: the network between device-a
// and server-1 carries 1450-byte packets, and the router drops what is
// longer without a word back (no ICMP "fragmentation needed" or "packet
// too big" leaves it, as on a path where those are filtered). On udp's
// default network MTU the overlay is 1280 and its full-size packets cross:
// a ping of 1280 bytes with DF set, and a TCP upload at the default MSS.
// The control is the old budget, 1500 in the map for its links (the
// default before TP-300): an overlay of 1320, whose full-size datagrams
// (1480 bytes over IPv4) the path loses, so the ping fails and the upload
// stalls. Where the router's word does come back, the sender's kernel fragments
// them and they cross.
func TestTCPCrossesAUDPLinkOnAnMTU1450Underlay(t *testing.T) {
	t.Parallel()
	l := tunnelPool.Acquire(t)
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	router.MustExec(t, "sh", "-ec", fmt.Sprintf(`ip link set %s mtu 1450
nft add table inet tp300
nft add chain inet tp300 out '{ type filter hook output priority 0; }'
nft add rule inet tp300 out icmp type destination-unreachable icmp code frag-needed drop
nft add rule inet tp300 out icmpv6 type packet-too-big drop`, router.Interface(lab.NetServers)))

	space := newM0Space(t, router, server)
	router.MustExec(t, "sh", "-ec", `sed 's/^    relay: true$/&\n    link_mtu: 1500/' /src/lab/maps/m0.yaml > /tmp/m0/mtu1500.yaml
grep -q 'link_mtu: 1500' /tmp/m0/mtu1500.yaml`)
	s4, _ := space.overlay(1)
	t.Cleanup(func() { dev.MustExec(t, "ip", "route", "flush", "cache") }) // what it was told

	for _, c := range []struct {
		name  string
		spec  string
		mtu   int
		told  bool
		cross bool
	}{
		{"udp's default", space.spec, 1280, false, true},
		{"the old 1500", "/tmp/m0/mtu1500.yaml", 1320, false, false},
		{"the old 1500, told", "/tmp/m0/mtu1500.yaml", 1320, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.told {
				router.MustExec(t, "nft", "delete", "table", "inet", "tp300")
			}
			space.spec = c.spec
			envelope, version := space.build(t)
			space.install(t, server, "server-1", envelope)
			space.install(t, dev, "device-a", envelope)
			srv := startUp(t, server)
			waitStatusFor(t, server, 90*time.Second, nil, mapApplied(version))
			waitLog(t, srv, workerApplied(version))
			d := startUp(t, dev)
			st := waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), linkUp)
			if st.DataPlane.MTU != c.mtu {
				t.Fatalf("overlay MTU %d, want %d", st.DataPlane.MTU, c.mtu)
			}
			ping(t, dev, s4) // small packets cross either way
			if c.told {
				// The first datagram too long is lost, and brings the router's word.
				_, _ = execResult(dev, 30*time.Second, "ping", "-M", "do", "-s", fmt.Sprint(c.mtu-28), "-c", "1", "-W", "1", s4.String())
			}

			res, err := execResult(dev, 30*time.Second, "ping", "-M", "do", "-s", fmt.Sprint(c.mtu-28), "-c", "3", "-i", "0.3", "-W", "1", s4.String())
			if crossed := err == nil; crossed != c.cross {
				t.Errorf("a %d-byte ping with DF set: crossed %v, want %v\n%s%s", c.mtu, crossed, c.cross, res.Stdout, res.Stderr)
			}
			// The upload that must stall gets 5 s: a working link moves 1 MB in
			// well under one.
			timeout := 30 * time.Second
			if !c.cross {
				timeout = 5 * time.Second
			}
			if got := upload(t, server, dev, s4, 1_000_000, timeout); (got == 1_000_000) != c.cross {
				t.Errorf("a 1 MB TCP upload: %d bytes arrived within %v, want all: %v", got, timeout, c.cross)
			}
			if err := d.Stop(); err != nil {
				t.Logf("device-a: %v", err)
			}
			if err := srv.Stop(); err != nil {
				t.Logf("server-1: %v", err)
			}
		})
	}
}

// upload sends n bytes over TCP from from to a listener in server's worker
// at dst, and returns how many arrived within timeout (0 if the transfer
// didn't finish).
func upload(t *testing.T, server, from *lab.Node, dst netip.Addr, n int, timeout time.Duration) int {
	t.Helper()
	pid := strings.TrimSpace(server.MustExec(t, "pgrep", "-f", "thinkpol worker"))
	file := fmt.Sprintf("/tmp/upload-%d", time.Now().UnixNano())
	server.Start(t, "nsenter", "--net=/proc/"+pid+"/ns/net", "sh", "-c",
		`socat -u TCP4-LISTEN:5001,bind="$0",reuseaddr - | wc -c > "$1.part" && mv "$1.part" "$1"`, dst.String(), file)
	lab.Eventually(t, 10*time.Second, func() error {
		_, err := execRead(server, pollTimeout, "nsenter", "--net=/proc/"+pid+"/ns/net", "sh", "-c", `ss -H -lnt 'sport = :5001' | grep -q .`)
		return err
	})
	_, _ = execResult(from, timeout+5*time.Second, "sh", "-c",
		fmt.Sprintf(`head -c %d /dev/zero | timeout %d socat -u - TCP4:%s:5001`, n, int(timeout/time.Second), dst))
	got := 0
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if out, err := execRead(server, pollTimeout, "cat", file); err == nil {
			_, _ = fmt.Sscan(strings.TrimSpace(out), &got)
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	return got
}
