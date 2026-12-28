//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// quietFor is how long a link without traffic is kept (decide's keptAwake) in the lab's build.
var quietFor = 3 * time.Minute / time.Duration(wgTimerScale)

// suspended: n of the node's neighbors have a link that is suspended.
func suspended(n int) statusCheck {
	return func(st nodeStatus) error {
		got := 0
		if st.DataPlane != nil {
			for _, nb := range st.DataPlane.Neighbors {
				if nb.State == "suspended" {
					got++
				}
			}
		}
		if got != n {
			return fmt.Errorf("%d links suspended, want %d", got, n)
		}
		return nil
	}
}

// TestAQuietDeviceHasNoLink: device-a's chain has two entry nodes and a relay behind them.
// With nobody using it, its links close, nothing crosses the router any more, and nobody
// says that something is wrong. A page asked for long after (WireGuard's session is over
// too) comes at once, also with the first entry node dead. Over reality the map says of each
// link that it suspends, over udp config.json of all.
func TestAQuietDeviceHasNoLink(t *testing.T) {
	t.Parallel()
	for transport, spec := range map[string]string{"reality": "suspend.yaml", "udp": "failover.yaml"} {
		for name, dead := range map[string]bool{"": false, ", its first entry node dead": true} {
			t.Run(transport+name, func(t *testing.T) {
				t.Parallel()
				c := startTwoEntries(t, spec)
				if transport == "udp" {
					configure(t, c.dev, `{"suspend_idle_links": true}`)
				}
				c.startDevice(t)
				c.movesTo(t, 0, returnTime) // the second's link may have been up first
				waitStatusFor(t, c.dev, quietFor+time.Minute, nil, suspended(2), reach(2, 2), health("ok"))
				for _, entry := range c.servers[:2] {
					waitStatus(t, entry, suspended(1), health("ok"))
				}

				time.Sleep(5 * time.Second) //nolint:forbidigo // nothing says that the last connection is closed on both sides
				wire := c.router.Capture(t, "(tcp or udp) and host "+c.dev.IPv4(lab.NetDevices).String())
				if dead {
					c.servers[0].MustExec(t, "pkill", "-KILL", "-f", "thinkpol")
				} else {
					time.Sleep(40 * time.Second) //nolint:forbidigo // silence is what is judged
				}
				if got := wire.Packets(); len(got) != 0 {
					t.Fatalf("with its links suspended %d packets of the device crossed the router, the first %v:%d > %v:%d", len(got), got[0].Src, got[0].SrcPort, got[0].Dst, got[0].DstPort)
				}

				// A lost packet costs TCP a second or more, on the bad links here and there.
				start := time.Now()
				if _, err := execRead(c.dev, 15*time.Second, "curl", "-sf", "--max-time", "10", c.site+"/"); err != nil {
					t.Fatalf("the first page: %v", err)
				}
				took := time.Since(start)
				t.Logf("the first page took %v", took.Round(time.Millisecond))
				if took > 5*time.Second {
					t.Errorf("the first page took %v", took)
				}
				if dead {
					waitStatusFor(t, c.dev, time.Minute, nil, via(c.ids[1]), reach(1, 2), health("degraded", "neighbor_down"))
					return
				}
				waitStatus(t, c.dev, reach(2, 2), suspended(0), health("ok"))
				dials := map[netip.Addr]map[uint16]bool{}
				for _, p := range wire.Packets() {
					if p.Src != c.dev.IPv4(lab.NetDevices) {
						continue
					}
					if dials[p.Dst] == nil {
						dials[p.Dst] = map[uint16]bool{}
					}
					dials[p.Dst][p.SrcPort] = true
				}
				for _, entry := range c.servers[:2] {
					if n := len(dials[entry.IPv4(lab.NetServers)]); n != 1 {
						t.Errorf("%s was dialed %d times, want once", entry.Name, n)
					}
				}
			})
		}
	}
}
