//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// TestARefreshAsksEveryLinkNow: device-a has a link to each of two entry nodes, one busy
// both ways and one at rest, and may dial an endpoint once in ten minutes. A delay that the
// router adds shows on both within 2 s of a refresh, twenty of them in a second send one
// probe over each, and an entry node that comes back has its link again within 2 s.
func TestARefreshAsksEveryLinkNow(t *testing.T) {
	t.Parallel()
	const soon, added = 2 * time.Second, 200 * time.Millisecond
	c := startTwoEntries(t, "failover.yaml")
	configure(t, c.dev, `{"link_redial_interval_ms": 600000}`)
	c.startDevice(t)
	c.movesTo(t, 0, returnTime) // the second's link may have been up first
	c.dev.Start(t, "ping", "-i", "0.02", c.inet.IPv4(lab.NetServers).String())

	refresh := func(times string) time.Duration {
		start := time.Now()
		c.dev.MustExec(t, "labctl", "refresh", times)
		return time.Since(start)
	}
	delays := func(atLeast time.Duration) statusCheck {
		return func(st nodeStatus) error {
			for _, n := range st.DataPlane.Neighbors {
				for _, l := range n.Links {
					if rtt, err := time.ParseDuration(l.RTT); err != nil || rtt < atLeast {
						return fmt.Errorf("%s: delay %q, want %v or more", n.NodeID, l.RTT, atLeast)
					}
				}
			}
			return nil
		}
	}

	c.router.MustExec(t, "tc", "qdisc", "add", "dev", c.router.Interface(lab.NetDevices), "root", "netem", "delay", fmt.Sprint(added.Milliseconds(), "ms"))
	took := refresh("1")
	checkStatus(t, c.dev, reach(2, 2), delays(added))
	t.Logf("both delays after %v", took.Round(time.Millisecond))
	if took > soon {
		t.Errorf("the refresh took %v", took)
	}

	probes := c.router.Capture(t, fmt.Sprintf("inbound and udp port 4500 and src host %s and ip[2:2] = %d",
		c.dev.IPv4(lab.NetDevices), 20+8+probeFrame+udp.Overhead))
	time.Sleep(2100 * time.Millisecond) //nolint:forbidigo // a refresh rests, and nothing says when it has
	refresh("20")
	sent := map[netip.Addr]int{}
	for _, p := range probes.Packets() {
		sent[p.Dst]++
	}
	for _, entry := range c.servers[:2] {
		if n := sent[entry.IPv4(lab.NetServers)]; n != 1 {
			t.Errorf("twenty refreshes sent %s %d probes, want one", entry.Name, n)
		}
	}

	back := c.servers[1]
	back.MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
	waitStatus(t, c.dev, reach(1, 2))
	c.up[back] = startUp(t, back)
	waitStatus(t, back, mapApplied(c.version))
	checkStatus(t, c.dev, reach(1, 2))
	took = refresh("1")
	checkStatus(t, c.dev, reach(2, 2))
	t.Logf("%s is back after %v", back.Name, took.Round(time.Millisecond))
	if took > soon {
		t.Errorf("%s is back only after %v", back.Name, took)
	}
}
