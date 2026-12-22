//go:build lab

package lab_test

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// Bounds of TestALinkReturnsToRealityAfterFallingBackToUDP.
const (
	// returnBound: after reality answers again, device-a's link is back on
	// it within the next round of its background dials (2 s, doubling,
	// from when the udp link came up: the test unblocks within seconds of
	// that, so the round is at most 16 s off), one dial timeout for a
	// round that started into the block (6 s), and the 3 s proof.
	returnBound = 30 * time.Second
	// gapBound: no gap between ping replies across the move longer than
	// this; pings go every 200 ms, and make before break loses none.
	gapBound = time.Second
	// raiseBound: the overlay MTU is back up within the raise hold of the
	// traffic moving to reality (raiseHold, the lab's), plus the slack of a
	// loaded lab.
	raiseBound = raiseHold + 5*time.Second
	// raiseHold is device-a's overlay MTU raise hold, shortened from
	// 10 s through THINKPOL_LAB_MTU_RAISE_HOLD.
	raiseHold = 2 * time.Second
	// keepBound: the udp link, kept open idle while the move is young,
	// closes 30 s (10 times the 3 s proof) after the move, plus slack.
	keepBound = 40 * time.Second
)

// TestALinkReturnsToRealityAfterFallingBackToUDP: device-a's link to
// server-1 has a reality endpoint first and a udp one second. With reality
// blocked at the router it falls back to udp and the overlay MTU drops to
// udp's 1280; once reality is unblocked the link moves back to it, make
// before break, within returnBound and without a gap in a ping flow
// longer than gapBound; the overlay MTU goes back to reality's 1370 within
// raiseBound of the move, while the udp link is still open, and the udp
// link closes within keepBound of the move.
func TestALinkReturnsToRealityAfterFallingBackToUDP(t *testing.T) {
	t.Parallel()
	l := camouflagePool.Acquire(t)
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	camouflage := lab.StartCamouflage(t, l)
	space := newM0Space(t, router, server)
	space.spec = "/src/lab/maps/fallback.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	srv := startUp(t, server)
	waitStatusFor(t, server, 90*time.Second, nil, mapApplied(version))
	waitLog(t, srv, workerApplied(version))
	dev.Start(t, upCommand([]string{"THINKPOL_LAB=1", "THINKPOL_LAB_MTU_RAISE_HOLD=" + raiseHold.String()})...)
	s4, _ := space.overlay(1)
	waitStatusFor(t, dev, 90*time.Second, nil, tunnelRunning, activeLink("reality"), overlayMTU(1370))
	ping(t, dev, s4)
	waitStatus(t, server, tunnelServing, activeLink("reality"), unsentBounds)
	flow := dev.Start(t, "ping", "-D", "-i", "0.2", "-W", "1", s4.String())

	// Reality between device-a and server-1 only: server-1's own
	// connections to the camouflage site go on.
	server4 := server.IPv4(lab.NetServers)
	router.MustExec(t, "sh", "-ec", fmt.Sprintf(`nft add table inet tp300
nft add chain inet tp300 blocked '{ type filter hook forward priority 0; }'
nft add rule inet tp300 blocked ip daddr %[1]s tcp dport 443 drop
nft add rule inet tp300 blocked ip saddr %[1]s tcp sport 443 drop`, server4))
	waitStatusFor(t, dev, 60*time.Second, nil, activeLink("udp"), overlayMTU(1280))

	router.MustExec(t, "nft", "delete", "table", "inet", "tp300")
	unblocked := time.Now()
	waitStatusFor(t, dev, returnBound+10*time.Second, nil, activeLink("reality"))
	moved := time.Now()
	back := moved.Sub(unblocked)
	waitStatusFor(t, dev, raiseBound+10*time.Second, nil, overlayMTU(1370))
	raised := time.Since(moved)
	st := waitStatusFor(t, dev, keepBound+10*time.Second, nil, linksTo(1))
	closed := time.Since(moved)
	if err := flow.Stop(); err != nil {
		t.Logf("ping: %v", err)
	}
	gap := longestReplyGap(flow.Output(), unblocked, unblocked.Add(back+2*time.Second))
	t.Logf("back on reality %v after the unblock; the longest gap between ping replies across the move %v; MTU back up %v and the udp link closed %v after the move; links %+v",
		back.Round(time.Millisecond), gap.Round(time.Millisecond), raised.Round(time.Millisecond), closed.Round(time.Millisecond), st.DataPlane.Neighbors)
	if back > returnBound {
		t.Errorf("back on reality %v after the unblock, want within %v", back, returnBound)
	}
	if gap > gapBound {
		t.Errorf("ping replies stopped for %v across the move, want at most %v", gap, gapBound)
	}
	if raised > raiseBound {
		t.Errorf("overlay MTU back up %v after the move, want within %v", raised, raiseBound)
	}
	if closed > keepBound {
		t.Errorf("the udp link closed %v after the move, want within %v", closed, keepBound)
	}
	ping(t, dev, s4)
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
