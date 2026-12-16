//go:build lab

package lab_test

import (
	"fmt"
	"math"
	"os"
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
	// dial and 3 s proof, its skipped first window and the two it is
	// judged on (about 8 s, a sample each), with the design's slack for a
	// loaded lab (path-liveness.md, "Loss": within 40 s).
	redialMoveBound = 40 * time.Second
	// redialGapBound: no gap between ping replies across the move longer
	// than this: make before break loses nothing, and a lossy outer TCP's
	// own stalls (a lost retransmit waits its 200 ms RTO, doubled) stay
	// under it.
	redialGapBound = time.Second
	// redialMinWait is device-a's wait after a try in the uniform-loss
	// test, the node setting's least (redial_min_wait), so it sees its
	// three tries (waits of 20 s and 40 s after the first two) within two
	// minutes or so, then the hour's wait.
	redialMinWait = "10s"
	// redialUniformTries: on uniform loss, the tries before the hour's
	// wait.
	redialUniformTries = 3
	// redialUniformWithin: the three tries end within this of the loss
	// starting: the first after about 7 s, the next 20 s and 40 s (±25 %)
	// after the one before started, each up to 6 s of dial, 3 s of proof,
	// a trial of three windows (about 8 s at the flow's rate, 2 min at
	// most) and the hand-back, plus slack (measured: 136 s).
	redialUniformWithin = 180 * time.Second
	// redialUniformQuiet: after the third try, no fourth within this:
	// without the hour's wait it would start 80 s (±25 %) after the
	// third started.
	redialUniformQuiet = 110 * time.Second
)

// redialLab is device-a on reality to server-1 (lab/maps/reality.yaml),
// pinging it across the overlay at 200 packets a second of 1000 bytes.
type redialLab struct {
	router, dev  *lab.Node
	toDev, toSrv string // the router's interfaces towards device-a and server-1
	flow         *lab.Process
	flowStart    time.Time
}

func startRedialLab(t *testing.T, args ...string) *redialLab {
	return startRedialLabWith(t, "", args...)
}

// startRedialLabWith is startRedialLab with nodeFile as device-a's
// node.json, if not empty.
func startRedialLabWith(t *testing.T, nodeFile string, args ...string) *redialLab {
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
	if nodeFile != "" {
		dev.WriteFile(t, stateDir+"/node.json", []byte(nodeFile))
		dev.MustExec(t, "chmod", "600", stateDir+"/node.json")
	}
	dev.Start(t, upCommand(dev, nil, args...)...)
	s4, _ := space.overlay(1)
	waitStatusFor(t, dev, 90*time.Second, nil, connection("connected"), activeLink("reality"))
	ping(t, dev, s4)
	k := &redialLab{
		router: router, dev: dev,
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
	return reality443Ports(t, k.dev)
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
	return deviceRedials(t, k.dev)
}

// deviceRedials reads dev's redial counters for its one neighbor, its
// active link's resent share (-1 if not measured yet) and its links.
func deviceRedials(t *testing.T, dev *lab.Node) (tried, moved, kept uint64, share float64, links int) {
	t.Helper()
	st, err := readStatus(dev, 10*time.Second)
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
		if s, ok := l.resentShare(); l.Active && ok {
			share = s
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
	time.Sleep(3 * time.Second) // the flow's rate settles
	k.checkLossyMove(t, "per-connection")
}

// redialShadowBound is how long the newest of a neighbor's accepted links
// of a transport must have been up before a server retires the others
// but the one it sends on (path's shadowAfter: a 2 min trial, the
// loser's 30 s, and a minute).
const redialShadowBound = 3*time.Minute + 30*time.Second

// TestALossyConnectionOlderThanTheShadowBoundMoves (TP-303): as
// TestALossyConnectionMovesToACleanOne, on a link up past
// redialShadowBound when the loss starts. Server-1 doesn't take that
// link for a shadow while device-a's candidate is young: the candidate
// is judged and the move counted, not left unjudged after server-1
// closed the old link.
func TestALossyConnectionOlderThanTheShadowBoundMoves(t *testing.T) {
	lab.LongTest(t)
	t.Parallel()
	k := startRedialLab(t)
	time.Sleep(time.Until(k.flowStart.Add(redialShadowBound + 10*time.Second)))
	if tried, _, _, _, links := k.redials(t); tried != 0 || links != 1 {
		t.Fatalf("before the loss: redials tried %d, %d links; want none, one link", tried, links)
	}
	if share := k.checkLossyMove(t, "older than the shadow bound"); share < 0 {
		t.Errorf("the new connection's resent share not measured: its candidate wasn't judged")
	}
}

// checkLossyMove starts the loss on device-a's one connection and checks
// that the link moves to a clean one, as TestALossyConnectionMovesToACleanOne
// says; it returns the new connection's resent share (-1 if not
// measured).
func (k *redialLab) checkLossyMove(t *testing.T, name string) float64 {
	t.Helper()
	ports := k.ports(t)
	if len(ports) != 1 {
		t.Fatalf("device-a's reality connections: %v, want 1", ports)
	}
	lossy := ports[0]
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
	t.Logf("TP303 %s: moved %v after the loss started (second connection seen %v after); redials tried %d, moved %d, kept %d; the new connection's resent share %v; the longest gap between ping replies across the move %v (before the loss %v); connections %v, then %v",
		name, took.Round(time.Millisecond), second.Sub(lost).Round(time.Millisecond), tried, moved, kept, share, gap.Round(time.Millisecond), before.Round(time.Millisecond), ports, after)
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
	return share
}

// TestTheNodeFileSetsTheLossRule (TP-303): device-a's node.json sets
// every key of the loss rule and the connect timeout, redials off among
// them: under 6 % loss on its one connection the link is judged lossy and
// shows its share, and no fresh connection is tried within a minute (a
// lossy connection that liveness closes, silent past its deadline, is
// redialed as any other: that is no try).
func TestTheNodeFileSetsTheLossRule(t *testing.T) {
	t.Parallel()
	k := startRedialLabWith(t, `{"redial_on_loss": false, "redial_loss_threshold": 2.5, "redial_min_wait": "30s", "redial_max_per_hour": 2, "connect_timeout": "1500ms"}`+"\n")
	ports := k.ports(t)
	if len(ports) != 1 {
		t.Fatalf("device-a's reality connections: %v, want 1", ports)
	}
	time.Sleep(3 * time.Second)
	k.lose(t, "sport", ports[0])
	lost := time.Now()
	var share float64
	for share < 0.04 {
		if time.Since(lost) > 30*time.Second {
			t.Fatalf("the link's resent share %v %v after the loss started, want 4 %% or more", share, time.Since(lost))
		}
		time.Sleep(time.Second)
		_, _, _, share, _ = k.redials(t)
	}
	judged := time.Since(lost)
	time.Sleep(time.Minute)
	tried, moved, kept, share2, links := k.redials(t)
	after := k.ports(t)
	if err := k.flow.Stop(); err != nil {
		t.Logf("ping: %v", err)
	}
	t.Logf("TP303 node file, redials off: judged lossy at %v %v after the loss started; a minute later tried %d, moved %d, kept %d, resent %v, %d links, connections %v then %v",
		share, judged.Round(time.Millisecond), tried, moved, kept, share2, links, ports, after)
	if tried != 0 || links != 1 || len(after) != 1 {
		t.Errorf("redials tried %d, %d links, connections %v; want none tried, one link", tried, links, after)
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
	k := startRedialLab(t, "-redial-min-wait", redialMinWait)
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
	if share2 < 0.04 {
		t.Errorf("the link's resent share %v, want 4 %% or more under %s loss", share2, redialLoss)
	}
	waitStatusFor(t, k.dev, 10*time.Second, nil, connection("connected"), activeLink("reality"))
}

// Bounds of the saturated-uplink tests (TP-303, on TP-302's rig: a
// router shaping device-a's one reality link with a 100 ms round trip,
// the kernel's default buffers).
const (
	// saturatedFor is how long each rate's upload runs, unless
	// THINKPOL_LAB_TP303_SATURATE_FOR says otherwise (the review's
	// evidence runs take 10 minutes).
	saturatedFor = 3 * time.Minute
	// saturatedLossyBound: under a saturating upload at 2 Mbit/s, the
	// link is on a fresh connection within this of its outer connection
	// starting to lose redialLoss: at 2 Mbit/s a 512 KiB window takes
	// about 2 s, and the rest is as redialMoveBound.
	saturatedLossyBound = 60 * time.Second
)

// TestASaturatedCleanUplinkDoesNotRedial (TP-303): an upload as fast as
// TCP goes over a clean link shaped to 1 and then 2 Mbit/s makes the
// outer TCP lose some of its own segments at the router's queue (TP-302's
// sweep: 1.62 % at 1 Mbit/s, 0.60–1.66 % at 2), below the 4 % threshold:
// device-a never tries a fresh connection, and neither end closes the link.
func TestASaturatedCleanUplinkDoesNotRedial(t *testing.T) {
	lab.LongTest(t)
	t.Parallel()
	d := saturatedFor
	if v, err := time.ParseDuration(os.Getenv("THINKPOL_LAB_TP303_SATURATE_FOR")); err == nil && v > 0 {
		d = v
	}
	k := newSendQueueLab(t, "")
	for _, rate := range []float64{1, 2} {
		c := k.cell(rate, "", d)
		t.Logf("TP303 saturated %g Mbit/s for %v: %s", rate, d, c)
		if c.redials == "" {
			t.Errorf("%g Mbit/s: no redial counts read", rate)
		} else if c.tried != 0 {
			t.Errorf("%g Mbit/s: redials %s on a clean link, want none", rate, c.redials)
		}
		// The writer waits on the unsent bound nearly all the time: no
		// liveness rule may take that for a dead link.
		if len(c.closed) != 0 {
			t.Errorf("%g Mbit/s: links closed on a clean link, want none:\n%s", rate, strings.Join(c.closed, "\n"))
		}
	}
}

// TestALossyConnectionUnderASaturatingUploadMoves (TP-303): device-a
// uploads as fast as TCP goes over its reality link, shaped to 2 Mbit/s,
// its outer TCP's send buffer capped at sendQueueWmem (TP-302's capped
// cell), when the router starts dropping redialLoss of the packets of
// that connection's 5-tuple (a fresh connection is shaped alike, but
// clean). Within saturatedLossyBound the link is on a fresh connection,
// and stays there: no try hands it back to the lossy one. The fresh one
// is judged under the upload (its slow start, whose overshoot the
// router's queue drops, is the window the judge skips), unless the lossy
// one, idle behind its own backlog, closes first, which counts as no try;
// the log says which.
func TestALossyConnectionUnderASaturatingUploadMoves(t *testing.T) {
	t.Parallel()
	k := newSendQueueLab(t, sendQueueWmem)
	stop := k.up(2, sendQueueRTT, nil)
	defer stop()
	upload := k.dev.Start(t, "iperf3", "-c", k.target.String(), "-t", "150")
	defer func() { _ = upload.Stop() }()
	time.Sleep(5 * time.Second) // the upload fills the path
	ports := reality443Ports(t, k.dev)
	if len(ports) != 1 {
		t.Fatalf("device-a's reality connections: %v, want 1", ports)
	}
	lossy := ports[0]
	k.loseOnPort(t, 2, lossy)
	lost := time.Now()
	var tried, moved, kept uint64
	var share float64
	var after []int
	for {
		var links int
		tried, moved, kept, share, links = deviceRedials(t, k.dev)
		if links == 1 {
			if after = reality443Ports(t, k.dev); len(after) == 1 && after[0] != lossy {
				break
			}
		}
		if time.Since(lost) > saturatedLossyBound+20*time.Second {
			t.Fatalf("no move %v after the loss started: redials tried %d, moved %d, kept %d; %d links", time.Since(lost), tried, moved, kept, links)
		}
		time.Sleep(500 * time.Millisecond)
	}
	took := time.Since(lost)
	// The fresh connection keeps the traffic: no try hands it back.
	time.Sleep(20 * time.Second)
	tried2, moved2, kept2, share2, _ := deviceRedials(t, k.dev)
	final := reality443Ports(t, k.dev)
	how := "judged cleaner"
	switch {
	case tried == 0:
		how = "not judged: the lossy connection closed first"
	case moved == 1 && share < 0:
		how = "not judged within the trial"
	}
	t.Logf("TP303 lossy under upload: on a fresh connection %v after the loss started (%s); redials tried %d, moved %d, kept %d, its resent share %v; 20 s later tried %d, moved %d, kept %d, resent %v; connections %v, then %v, then %v",
		took.Round(time.Millisecond), how, tried, moved, kept, share, tried2, moved2, kept2, share2, ports, after, final)
	if took > saturatedLossyBound {
		t.Errorf("on a fresh connection %v after the loss started, want within %v", took, saturatedLossyBound)
	}
	if kept2 != 0 || tried2 > 1 {
		t.Errorf("redials tried %d, kept %d; want at most the one try, and none handed back: the fresh connection is clean", tried2, kept2)
	}
	if len(final) != 1 || final[0] != after[0] {
		t.Errorf("connections %v 20 s after the move to %d, want it alone", final, after[0])
	}
}

// loseOnPort shapes the link to rate Mbit/s as shapeLink does, and drops
// redialLoss of the packets each way of device-a's connection from port:
// those go to a band of their own, shaped alike.
func (k *sendQueueLab) loseOnPort(t *testing.T, rate float64, port int) {
	t.Helper()
	pps := rate * 1e6 / 8 / 1500
	limit := int(math.Ceil(pps*(sendQueueRTT/2+100*time.Millisecond).Seconds())) + 10
	netem := fmt.Sprintf("netem delay %dms rate %gmbit limit %d", (sendQueueRTT / 2).Milliseconds(), rate, limit)
	var b strings.Builder
	// ifaces[0] faces device-a (its connection's replies: dport),
	// ifaces[1] server-1 (what device-a sends: sport).
	for i, sel := range []string{"dport", "sport"} {
		iface := k.ifaces[i]
		_, _ = execResult(k.router, 10*time.Second, "tc", "qdisc", "del", "dev", iface, "root")
		fmt.Fprintf(&b, "qdisc add dev %s root handle 1: prio bands 3 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", iface)
		fmt.Fprintf(&b, "qdisc add dev %s parent 1:1 handle 10: %s\n", iface, netem)
		fmt.Fprintf(&b, "qdisc add dev %s parent 1:3 handle 30: %s loss %s\n", iface, netem, redialLoss)
		fmt.Fprintf(&b, "filter add dev %s parent 1: protocol ip prio 1 u32 match ip %s %d 0xffff flowid 1:3\n", iface, sel, port)
	}
	k.router.WriteFile(t, "/tmp/tp303-netem", []byte(b.String()))
	k.router.MustExec(t, "tc", "-batch", "/tmp/tp303-netem")
}
