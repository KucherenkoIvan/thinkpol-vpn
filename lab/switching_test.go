//go:build lab

package lab_test

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

const (
	// How soon device-a must have switched, the lab's own delays included.
	//
	// lossy: about 15 s to send the two 512 KiB windows that show it, the
	// dial, the 10 s the old connection stays open.
	lossyBound = 60 * time.Second
	// dead: found within busyBound, then one dial.
	deadBound = busyBound + loadSlack + 4*time.Second
	// back: at most the 6 s of a try that began blocked, and the wait after it.
	backBound = 30 * time.Second
	// movePause: no longer without a ping reply while a working connection is
	// left for another. A lost segment of the outer TCP alone holds replies up
	// for a few hundred ms here.
	movePause = 2 * time.Second
)

// TestConnectionsSwitchOnABadNetwork: one TCP upload across the overlay keeps
// going while device-a's connection to server-1 turns lossy and is replaced,
// while the replacement dies and udp takes over, and while the traffic goes
// back to reality. The path has 40 ms of round trip, 0.5 % loss and 10 Mbit/s.
func TestConnectionsSwitchOnABadNetwork(t *testing.T) {
	t.Parallel()
	k := newSendQueueLabOn(t, "fallback.yaml")
	badNetwork(t, k, 0)
	k.devUp = startUp(t, k.dev)
	waitStatus(t, k.dev, activeLink("reality"), overlayMTU(1370), unsentBounds)
	ping(t, k.dev, k.target)
	waitStatus(t, k.server, activeLink("reality"), unsentBounds)
	k.server.Start(t, "iperf3", "-s", "-B", k.target.String())
	waitListeners(t, k.server, 5201, 1)
	pings := k.dev.Start(t, "ping", "-D", "-i", "0.1", "-W", "1", k.target.String())
	upload := k.dev.Start(t, "iperf3", "-c", k.target.String(), "-t", "600", "-i", "1", "--forceflush")
	goesOn := func(when string) { t.Helper(); uploadGoesOn(t, upload, when) }
	goesOn("at first")

	first := reality443Ports(t, k.dev)
	if len(first) != 1 {
		t.Fatalf("device-a's reality connections: %v, want 1", first)
	}
	badNetwork(t, k, first[0])
	lossy := time.Now()
	lab.Eventually(t, lossyBound, func() error {
		if now := reality443Ports(t, k.dev); len(now) != 1 || now[0] == first[0] {
			return fmt.Errorf("device-a's reality connections %v, want one other than the lossy %d", now, first[0])
		}
		return nil
	})
	replaced := time.Now()
	waitStatusFor(t, k.dev, 10*time.Second, nil, activeLink("reality"), linksTo(1), redialedOnce)
	goesOn("after the lossy connection was replaced")

	server4 := k.server.IPv4(lab.NetRelay)
	k.router.MustExec(t, "sh", "-ec", fmt.Sprintf(`nft add table inet switching
nft add chain inet switching blocked '{ type filter hook forward priority 0; }'
nft add rule inet switching blocked ip daddr %[1]s tcp dport 443 drop
nft add rule inet switching blocked ip saddr %[1]s tcp sport 443 drop`, server4))
	cut := time.Now()
	waitStatusFor(t, k.dev, deadBound, nil, activeLink("udp"), overlayMTU(1280))
	onUDP := time.Now()
	goesOn("after the connection died")

	k.router.MustExec(t, "nft", "delete", "table", "inet", "switching")
	unblocked := time.Now()
	waitStatusFor(t, k.dev, backBound, nil, activeLink("reality"))
	back := time.Now()
	waitStatusFor(t, k.dev, 30*time.Second, nil, linksTo(1), overlayMTU(1370))
	settled := time.Now()
	goesOn("after going back to reality")

	_ = pings.Stop()
	replies := pings.Output()
	moved := longestReplyGap(replies, lossy, replaced)
	returned := longestReplyGap(replies, unblocked, settled)
	t.Logf("lossy: replaced and closed in %v, longest pause %v; dead: on udp in %v; back on reality in %v, longest pause %v",
		replaced.Sub(lossy).Round(time.Millisecond), moved.Round(time.Millisecond), onUDP.Sub(cut).Round(time.Millisecond),
		back.Sub(unblocked).Round(time.Millisecond), returned.Round(time.Millisecond))
	if moved > movePause || returned > movePause {
		t.Errorf("no ping reply for %v while the lossy connection was replaced and %v while going back, want at most %v", moved, returned, movePause)
	}
}

// uploaded matches an iperf3 interval that moved data.
var uploaded = regexp.MustCompile(`(?m)sec +[0-9.]*[1-9][0-9.]* [KMG]?Bytes`)

// uploadGoesOn: iperf3's upload moves data in three more of its seconds.
func uploadGoesOn(t *testing.T, upload *lab.Process, when string) {
	t.Helper()
	seen := len(uploaded.FindAllString(upload.Output(), -1))
	lab.Eventually(t, 30*time.Second, func() error {
		select {
		case <-upload.Done():
			t.Fatalf("the upload ended %s: %v\n%s", when, upload.Err(), upload.Output())
		default:
		}
		if n := len(uploaded.FindAllString(upload.Output(), -1)) - seen; n < 3 {
			return fmt.Errorf("the upload moved data in %d of the seconds %s, want 3:\n%s", n, when, upload.Output())
		}
		return nil
	})
}

// badNetwork gives the path between device-a and server-1 20 ms each way,
// 10 Mbit/s and 0.5 % loss, and 6 % loss for device-a's connection from port
// lossy, unless that is 0.
func badNetwork(t *testing.T, k *sendQueueLab, lossy int) {
	t.Helper()
	const netem = "netem delay 20ms rate 10mbit limit 120 loss"
	var b strings.Builder
	for i, sel := range []string{"dport", "sport"} { // towards device-a, towards server-1
		iface := k.ifaces[i]
		_, _ = execResult(k.router, 10*time.Second, "tc", "qdisc", "del", "dev", iface, "root")
		fmt.Fprintf(&b, "qdisc add dev %s root handle 1: prio bands 3 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", iface)
		fmt.Fprintf(&b, "qdisc add dev %s parent 1:1 handle 10: %s 0.5%%\n", iface, netem)
		fmt.Fprintf(&b, "qdisc add dev %s parent 1:3 handle 30: %s 6%%\n", iface, netem)
		if lossy != 0 {
			fmt.Fprintf(&b, "filter add dev %s parent 1: protocol ip prio 1 u32 match ip %s %d 0xffff flowid 1:3\n", iface, sel, lossy)
		}
	}
	k.router.WriteFile(t, "/tmp/bad-network", []byte(b.String()))
	k.router.MustExec(t, "tc", "-batch", "/tmp/bad-network")
}

// redialedOnce: the link was replaced for its loss, not because it died.
func redialedOnce(st nodeStatus) error {
	if st.DataPlane == nil || len(st.DataPlane.Neighbors) != 1 || st.DataPlane.Neighbors[0].Redials != "1" {
		return fmt.Errorf("not redialed once")
	}
	return nil
}

// TestASaturatedCleanUplinkDoesNotRedial: an upload as fast as TCP goes over a
// clean link shaped to 1 and then 2 Mbit/s makes the outer TCP lose some of its
// own segments at the router's queue (up to 1.9 % measured), below the 4 %
// threshold: device-a never opens a fresh connection, and neither end closes
// the link.
func TestASaturatedCleanUplinkDoesNotRedial(t *testing.T) {
	t.Parallel()
	for _, rate := range []float64{1, 2} {
		t.Run(fmt.Sprintf("%g Mbit/s", rate), func(t *testing.T) {
			t.Parallel()
			c := newSendQueueLab(t).run(rate, time.Minute)
			t.Log(c)
			if c.redials != "0" {
				t.Errorf("%q redials on a clean link, want 0", c.redials)
			}
			if len(c.closed) != 0 {
				t.Errorf("links closed on a clean link, want none:\n%s", strings.Join(c.closed, "\n"))
			}
		})
	}
}

// reality443Ports are dev's established TCP connections to port 443 (the
// lab's reality port), by local port.
func reality443Ports(t *testing.T, dev *lab.Node) []int {
	t.Helper()
	out := dev.MustExec(t, "ss", "-Htn", "state", "established", "( dport = :443 )")
	var ports []int
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		i := strings.LastIndexByte(f[len(f)-2], ':')
		p, err := strconv.Atoi(f[len(f)-2][i+1:])
		if err != nil {
			t.Fatalf("ss line %q: %v", line, err)
		}
		ports = append(ports, p)
	}
	slices.Sort(ports)
	return ports
}

// activeLink: a device's link to its one neighbor goes out over transport.
func activeLink(transport string) statusCheck {
	return func(st nodeStatus) error {
		if st.DataPlane != nil {
			for _, n := range st.DataPlane.Neighbors {
				for _, l := range n.Links {
					if l.Active && l.Up && l.Transport == transport {
						return nil
					}
				}
			}
		}
		return fmt.Errorf("no active %s link", transport)
	}
}

// unsentBounds: every reality link that is up shows its connection's bound.
func unsentBounds(st nodeStatus) error {
	for _, n := range st.DataPlane.Neighbors {
		for _, l := range n.Links {
			if _, ok := l.unsentBound(); l.Transport == "reality" && l.Up && !ok {
				return fmt.Errorf("the link to %s shows no unsent_bound", n.NodeID)
			}
		}
	}
	return nil
}

// linksTo: a device has n links to its neighbors, all told.
func linksTo(n int) statusCheck {
	return func(st nodeStatus) error {
		got := 0
		if st.DataPlane != nil {
			for _, nb := range st.DataPlane.Neighbors {
				got += len(nb.Links)
			}
		}
		if got != n {
			return fmt.Errorf("%d links, want %d", got, n)
		}
		return nil
	}
}

// overlayMTU: a node's overlay MTU is mtu.
func overlayMTU(mtu int) statusCheck {
	return func(st nodeStatus) error {
		if st.DataPlane == nil || st.DataPlane.MTU != mtu {
			return fmt.Errorf("overlay MTU not %d", mtu)
		}
		return nil
	}
}

var timedPingReply = regexp.MustCompile(`(?m)^\[(\d+\.\d+)\] \d+ bytes from `)

// longestReplyGap is the longest time without a reply in ping -D's output
// between from and to, the window's edges included.
func longestReplyGap(out string, from, to time.Time) time.Duration {
	prev, gap := from, time.Duration(0)
	for _, m := range timedPingReply.FindAllStringSubmatch(out, -1) {
		s, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		at := time.Unix(0, int64(s*1e9))
		if at.Before(from) {
			continue
		}
		if at.After(to) {
			break
		}
		gap = max(gap, at.Sub(prev))
		prev = at
	}
	return max(gap, to.Sub(prev))
}
