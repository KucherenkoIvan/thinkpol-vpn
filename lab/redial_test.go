//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// Bounds of the loss-driven redial's lab tests (TP-303).
const (
	// redialLoss is the netem loss on a lossy connection, both ways:
	// within the 5–10 % measured on lossy connections in the field.
	redialLoss = "6%"
	// redialMoveBound: the link is on a fresh connection within this of
	// the loss starting under the ping flow (about 1.8 Mbit/s each way):
	// two 512 KiB windows (about 5 s), a sample (2 s), the candidate's
	// dial and 3 s proof, and its first window and sample (about 5 s),
	// with the design's slack for a loaded lab (path-liveness.md, "Loss":
	// within 40 s).
	redialMoveBound = 40 * time.Second
	// redialGapBound: no gap between ping replies across the move longer
	// than this: make before break loses nothing, and a lossy outer TCP's
	// own stalls (a lost retransmit waits its 200 ms RTO, doubled) stay
	// under it.
	redialGapBound = time.Second
	// redialGap is device-a's wait after a try, shortened from 2 min
	// through THINKPOL_LAB_LOSS_REDIAL_GAP, so the uniform-loss test sees
	// its three tries (waits of 10 s and 20 s after the first two) within
	// a minute or so, then the hour's wait.
	redialGap = 5 * time.Second
	// redialUniformTries: on uniform loss, the tries before the hour's
	// wait.
	redialUniformTries = 3
	// redialUniformWithin: the three tries end within this of the loss
	// starting: the first after about 7 s, the next 10 s and 20 s (±25 %)
	// after the one before, each up to 6 s of dial, 3 s of proof and a
	// trial of up to 30 s (about 5 s at the flow's rate), plus slack.
	redialUniformWithin = 2 * time.Minute
	// redialUniformQuiet: after the third try, no fourth within this:
	// without the hour's wait it would come 40 s (±25 %) later.
	redialUniformQuiet = 60 * time.Second
)

// redialLab is device-a on reality to server-1 (lab/maps/reality.yaml),
// pinging it across the overlay at 200 packets a second of 1000 bytes.
type redialLab struct {
	router, dev  *lab.Node
	server4      netip.Addr
	toDev, toSrv string // the router's interfaces towards device-a and server-1
	flow         *lab.Process
	flowStart    time.Time
}

func startRedialLab(t *testing.T) *redialLab {
	t.Helper()
	l := censorPool.Acquire(t)
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	camouflage := lab.StartCamouflage(t, l)
	space := newM0Space(t, router, server)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	space.install(t, server, "server-1", envelope)
	space.install(t, dev, "device-a", envelope)
	srv := startUp(t, server)
	waitStatusFor(t, server, 90*time.Second, nil, mapApplied(version))
	waitLog(t, srv, workerApplied(version))
	dev.Start(t, upCommand(dev, []string{"THINKPOL_LAB=1", "THINKPOL_LAB_LOSS_REDIAL_GAP=" + redialGap.String()})...)
	s4, _ := space.overlay(1)
	waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), activeLink("reality"))
	ping(t, dev, s4)
	k := &redialLab{
		router: router, dev: dev, server4: server.IPv4(lab.NetServers),
		toDev: router.Interface(lab.NetDevices), toSrv: router.Interface(lab.NetServers),
	}
	t.Cleanup(func() {
		for _, i := range []string{k.toDev, k.toSrv} {
			_, _ = execResult(router, 10*time.Second, "tc", "qdisc", "del", "dev", i, "root")
		}
	})
	k.flow = dev.Start(t, "ping", "-D", "-n", "-i", "0.005", "-s", "1000", "-W", "1", s4.String())
	k.flowStart = time.Now()
	return k
}

// ports are device-a's established TCP connections to server-1's
// reality port, by local port.
func (k *redialLab) ports(t *testing.T) []int {
	t.Helper()
	out := k.dev.MustExec(t, "ss", "-Htn", "state", "established", "dst", k.server4.String(), "( dport = :443 )")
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

// lose makes the router drop redialLoss of the packets each way of the
// connections match picks: device-a's to server-1 on the interface
// towards server-1 (sel "sport" or "dport" plus port, as device-a sends
// them), and the replies on the one towards device-a (the other end of
// the same selector).
func (k *redialLab) lose(t *testing.T, sel string, port int) {
	t.Helper()
	back := map[string]string{"sport": "dport", "dport": "sport"}[sel]
	var b strings.Builder
	for _, c := range []struct{ iface, sel string }{{k.toSrv, sel}, {k.toDev, back}} {
		_, _ = execResult(k.router, 10*time.Second, "tc", "qdisc", "del", "dev", c.iface, "root")
		fmt.Fprintf(&b, "qdisc add dev %s root handle 1: prio bands 3 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", c.iface)
		fmt.Fprintf(&b, "qdisc add dev %s parent 1:3 handle 30: netem loss %s\n", c.iface, redialLoss)
		fmt.Fprintf(&b, "filter add dev %s parent 1: protocol ip prio 1 u32 match ip %s %d 0xffff flowid 1:3\n", c.iface, c.sel, port)
	}
	k.router.WriteFile(t, "/tmp/tp303-netem", []byte(b.String()))
	k.router.MustExec(t, "tc", "-batch", "/tmp/tp303-netem")
}

// redials reads device-a's redial counters and its active link's resent
// share (-1 if not measured yet).
func (k *redialLab) redials(t *testing.T) (tried, moved, kept uint64, share float64, links int) {
	t.Helper()
	st, err := readStatus(k.dev, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	share = -1
	if st.DataPlane == nil || len(st.DataPlane.Neighbors) != 1 {
		return 0, 0, 0, share, 0
	}
	n := st.DataPlane.Neighbors[0]
	num := func(s string) uint64 { v, _ := strconv.ParseUint(s, 10, 64); return v }
	for _, l := range n.Links {
		if l.Active && l.ResentShare != nil {
			share = *l.ResentShare
		}
	}
	return num(n.RedialsTried), num(n.RedialsMoved), num(n.RedialsKept), share, len(n.Links)
}

// TestALossyConnectionMovesToACleanOne (TP-303): device-a's reality link
// carries a ping flow when the router starts dropping 6 % of the packets
// of its outer TCP connection, that 5-tuple only, so a fresh connection
// (a new source port) is clean. Within redialMoveBound the link is on a
// fresh connection, the lossy one closed, the move counted, and the ping
// replies never stop for longer than redialGapBound across it.
func TestALossyConnectionMovesToACleanOne(t *testing.T) {
	t.Parallel()
	k := startRedialLab(t)
	ports := k.ports(t)
	if len(ports) != 1 {
		t.Fatalf("device-a's reality connections: %v, want 1", ports)
	}
	lossy := ports[0]
	time.Sleep(3 * time.Second) // the flow's rate settles
	k.lose(t, "sport", lossy)
	lost := time.Now()
	var second time.Time
	var tried, moved, kept uint64
	var share float64
	deadline := lost.Add(redialMoveBound + 20*time.Second)
	for {
		var links int
		tried, moved, kept, share, links = k.redials(t)
		if second.IsZero() && links == 2 {
			second = time.Now()
		}
		if moved > 0 && links == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no move %v after the loss started: redials tried %d, moved %d, kept %d; %d links", time.Since(lost), tried, moved, kept, links)
		}
		time.Sleep(250 * time.Millisecond)
	}
	took := time.Since(lost)
	after := k.ports(t)
	settled := time.Now()
	time.Sleep(2 * time.Second)
	if err := k.flow.Stop(); err != nil {
		t.Logf("ping: %v", err)
	}
	if second.IsZero() {
		second = lost
	}
	before := longestReplyGap(k.flow.Output(), k.flowStart.Add(time.Second), lost)
	gap := longestReplyGap(k.flow.Output(), second, settled)
	t.Logf("TP303 per-connection: moved %v after the loss started (second connection seen %v after); redials tried %d, moved %d, kept %d; the new connection's resent share %v; the longest gap between ping replies across the move %v (before the loss %v); connections %v, then %v",
		took.Round(time.Millisecond), second.Sub(lost).Round(time.Millisecond), tried, moved, kept, share, gap.Round(time.Millisecond), before.Round(time.Millisecond), ports, after)
	if took > redialMoveBound {
		t.Errorf("moved %v after the loss started, want within %v", took, redialMoveBound)
	}
	if kept != 0 {
		t.Errorf("%d tries kept the lossy connection, want none: a fresh connection is clean", kept)
	}
	if len(after) != 1 || after[0] == lossy {
		t.Errorf("connections after the move %v, want one other than the lossy %d", after, lossy)
	}
	if gap > redialGapBound {
		t.Errorf("ping replies stopped for %v across the move, want at most %v", gap, redialGapBound)
	}
}

// TestUniformLossDoesNotChurn (TP-303): the router drops 6 % of the
// packets of every connection to server-1's reality port, so each fresh
// connection is as lossy as the old one. Under the ping flow device-a
// tries redialUniformTries fresh connections, each kept off (the old one
// carries on), within redialUniformWithin, and then no more for
// redialUniformQuiet: the hour's wait. The link stays up throughout.
func TestUniformLossDoesNotChurn(t *testing.T) {
	lab.LongTest(t)
	t.Parallel()
	k := startRedialLab(t)
	time.Sleep(3 * time.Second)
	k.lose(t, "dport", 443)
	lost := time.Now()
	var tried, moved, kept uint64
	var share float64
	var links int
	for {
		tried, moved, kept, share, links = k.redials(t)
		if tried >= redialUniformTries && links == 1 {
			break
		}
		if time.Since(lost) > redialUniformWithin {
			t.Fatalf("redials tried %d, moved %d, kept %d after %v; want %d tries", tried, moved, kept, time.Since(lost), redialUniformTries)
		}
		time.Sleep(time.Second)
	}
	third := time.Since(lost)
	time.Sleep(redialUniformQuiet)
	tried2, moved2, kept2, share2, links2 := k.redials(t)
	if err := k.flow.Stop(); err != nil {
		t.Logf("ping: %v", err)
	}
	t.Logf("TP303 uniform: %d tries by %v after the loss started (moved %d, kept %d, resent %v); %v later tried %d, moved %d, kept %d, resent %v, %d links",
		tried, third.Round(time.Millisecond), moved, kept, share, redialUniformQuiet, tried2, moved2, kept2, share2, links2)
	if tried2 != redialUniformTries || kept2 != redialUniformTries || moved2 != 0 {
		t.Errorf("redials tried %d, moved %d, kept %d; want %d tried and kept, none moved", tried2, moved2, kept2, redialUniformTries)
	}
	if links2 != 1 {
		t.Errorf("%d links, want the one", links2)
	}
	if share2 < 0.02 {
		t.Errorf("the link's resent share %v, want 2 %% or more under %s loss", share2, redialLoss)
	}
	waitStatusFor(t, k.dev, 10*time.Second, nil, connection("connected"), activeLink("reality"))
}
