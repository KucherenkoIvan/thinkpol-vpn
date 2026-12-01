//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// sendQueueRTT is the underlay's round trip in the send queue's cells.
const sendQueueRTT = 100 * time.Millisecond

// sendQueueLoadedRTT bounds the overlay's median round trip under a
// saturating TCP upload at 2 Mbit/s and sendQueueRTT, with the outer
// TCP's send buffer at sendQueueWmem: the path's round trip, the router's
// queue (up to 100 ms), and the link queue's. Measured (TP-302's Notes):
// 135–150 ms with CoDel, 750 ms with the tail-drop queue of 256 packets,
// 450–460 ms with one of 64.
const sendQueueLoadedRTT = 400 * time.Millisecond

// sendQueueHandshakeLate bounds how long after falling due (rekeyAfter
// after the last) each handshake completes in the asserting cell: the
// path's round trip and the outer TCP's buffer. Measured: 150–190 ms with
// the handshake lane, 450 ms to 3.4 s through a tail-drop queue.
const sendQueueHandshakeLate = 300 * time.Millisecond

// sendQueueWmem caps device-a's TCP send buffers in the asserting cell.
// Left to grow, the outer TCP's unsent bytes reach 100–400 KB at 2–5
// Mbit/s (0.4–0.8 s), more than the link queue holds and more than
// WireGuard's handshake retry at the lab's timer scale (0.5 s): the
// handshakes would then fail with any link queue. The cap stands in for
// TCP_NOTSENT_LOWAT, which is a separate change.
const sendQueueWmem = "65536"

// TestSendQueueUnderSaturation (TP-302): device-a uploads over its one
// reality link to server-1 as fast as TCP goes, through a router that
// shapes the link to 2 Mbit/s with a 100 ms round trip, while it pings
// server-1 across the overlay and WireGuard rekeys (every 12 s at the
// lab's timer scale). WireGuard's handshakes must keep completing on time
// (sendQueueHandshakeLate), and the pings' median round trip must stay
// under sendQueueLoadedRTT: a link queue that holds seconds of packets
// fails both
// (THINKPOL_LAB_TP302_POLICY=taildrop runs the cell with the queue as it
// was before TP-302).
//
// THINKPOL_LAB_TP302_SWEEP=1 measures instead: every cell of
// THINKPOL_LAB_TP302_RATES (Mbit/s, default 2,5,20,100) and
// THINKPOL_LAB_TP302_POLICIES ("taildrop" for the queue as before, of
// 256 packets, "taildrop<n>" of n, "default" for this one; default
// taildrop,taildrop64,default), the outer TCP's send
// buffer capped at THINKPOL_LAB_TP302_WMEM bytes if set, the table to the
// log, nothing judged.
func TestSendQueueUnderSaturation(t *testing.T) {
	t.Parallel()
	// server-1 in container mode: its worker's overlay address is in the
	// container, where iperf3 can listen on it.
	l := lab.Start(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage))
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	// One segment per skb on the senders, so the router's netem queues
	// and drops packets as a real path does, not GSO super-packets.
	for _, n := range []*lab.Node{dev, server} {
		for _, nw := range []string{lab.NetDevices, lab.NetRelay} {
			if i := n.Interface(nw); i != "" {
				n.MustExec(t, "ip", "link", "set", "dev", i, "gso_max_segs", "1")
			}
		}
	}
	sweep := os.Getenv("THINKPOL_LAB_TP302_SWEEP") != ""
	w := os.Getenv("THINKPOL_LAB_TP302_WMEM")
	if !sweep {
		w = sendQueueWmem
	}
	if w != "" {
		// The outer TCP's send buffer, capped in device-a's namespace.
		dev.MustExec(t, "sysctl", "-w", "net.ipv4.tcp_wmem=4096 16384 "+w)
	}
	ifaces := []string{router.Interface(lab.NetDevices), router.Interface(lab.NetRelay)}
	camouflage := lab.StartCamouflage(t, l)
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	space.install(t, dev, "device-a", envelope)
	space.install(t, server, "server-1", envelope)
	server.WriteFile(t, stateDir+"/node.json", []byte(containerNodeFile))
	server.MustExec(t, "chmod", "600", stateDir+"/node.json")
	serverUp := startUp(t, server)
	waitStatus(t, server, inMode("server"), mapApplied(version))
	waitLog(t, serverUp, workerApplied(version))
	target, _ := space.overlay(1)
	var iperf *lab.Process

	cell := func(rate float64, policy string, d time.Duration) sendQueueCell {
		// The shaping goes on before device-a's agent starts, so its
		// outer TCP sees it from its first segment (a delay switched on
		// under a live link ends slow start early).
		shapeLink(t, router, ifaces, rate, sendQueueRTT)
		var env []string
		if policy != "" && policy != "default" {
			n := strings.TrimPrefix(policy, "taildrop")
			if n == "" {
				n = "256"
			}
			env = []string{"THINKPOL_PATH_TAILDROP=" + n}
		}
		up := dev.Start(t, upCommand(dev, env)...)
		defer func() { _ = up.Stop() }()
		waitStatus(t, dev, mapApplied(version), linkUp)
		ping(t, dev, target)
		if iperf == nil {
			iperf = server.Start(t, "iperf3", "-s", "-B", target.String())
			time.Sleep(time.Second)
		}
		c := measureSendQueue(t, dev, target.String(), d)
		c.rate, c.policy = rate, policy
		return c
	}

	if !sweep {
		c := cell(2, os.Getenv("THINKPOL_LAB_TP302_POLICY"), 30*time.Second)
		t.Logf("TP302 %s", c)
		if c.handshakes < 2 {
			t.Errorf("%d WireGuard handshakes completed in %v of saturation, want 2 or more (a rekey every %v)", c.handshakes, c.dur, rekeyAfter())
		}
		if c.hsExtra > sendQueueHandshakeLate {
			t.Errorf("a handshake completed %v after it fell due, want within %v", c.hsExtra, sendQueueHandshakeLate)
		}
		if c.pingMedian <= 0 || c.pingMedian > sendQueueLoadedRTT {
			t.Errorf("median overlay round trip under load %v, want at most %v", c.pingMedian, sendQueueLoadedRTT)
		}
		return
	}
	rates := []float64{2, 5, 20, 100}
	if s := os.Getenv("THINKPOL_LAB_TP302_RATES"); s != "" {
		rates = nil
		for _, f := range strings.Split(s, ",") {
			r, err := strconv.ParseFloat(f, 64)
			if err != nil {
				t.Fatal(err)
			}
			rates = append(rates, r)
		}
	}
	policies := []string{"taildrop", "taildrop64", "default"}
	if s := os.Getenv("THINKPOL_LAB_TP302_POLICIES"); s != "" {
		policies = strings.Split(s, ",")
	}
	var table []string
	for _, r := range rates {
		for _, p := range policies {
			c := cell(r, p, 25*time.Second)
			t.Logf("TP302 %s", c)
			table = append(table, c.String())
		}
	}
	t.Logf("TP302 table:\n%s", strings.Join(table, "\n"))
}

// rekeyAfter is WireGuard's REKEY_AFTER_TIME at the lab's timer scale.
func rekeyAfter() time.Duration {
	scale := 10
	if v, err := strconv.Atoi(os.Getenv(lab.WGTimerScaleEnv)); err == nil && v > 0 {
		scale = v
	}
	return 120 * time.Second / time.Duration(scale)
}

// shapeLink makes each of the router's interfaces send at rate Mbit/s with
// half of rtt's delay, and a queue of 100 ms at that rate beyond what the
// delay holds.
func shapeLink(t *testing.T, router *lab.Node, ifaces []string, rate float64, rtt time.Duration) {
	t.Helper()
	pps := rate * 1e6 / 8 / 1500
	limit := int(math.Ceil(pps*(rtt/2+100*time.Millisecond).Seconds())) + 10
	var b strings.Builder
	for _, i := range ifaces {
		_, _ = execResult(router, 10*time.Second, "tc", "qdisc", "del", "dev", i, "root")
		fmt.Fprintf(&b, "qdisc add dev %s root netem delay %dms rate %gmbit limit %d\n", i, (rtt / 2).Milliseconds(), rate, limit)
	}
	router.WriteFile(t, "/tmp/tp302-netem", []byte(b.String()))
	router.MustExec(t, "tc", "-batch", "/tmp/tp302-netem")
}

// sendQueueCell is one measurement: a saturating upload, pings across it,
// and the handshakes and drops on device-a meanwhile.
type sendQueueCell struct {
	rate   float64
	policy string
	dur    time.Duration

	goodput     float64 // Mbit/s the receiver got
	retransmits int     // the inner TCP's
	pingMedian  time.Duration
	pingP95     time.Duration
	pingLoss    float64
	notsent     int           // bytes device-a's outer TCP held unsent, mid-upload
	handshakes  int           // completed during the upload
	hsExtra     time.Duration // the longest gap between handshakes, less rekeyAfter
	counters    map[string]uint64
}

func (c sendQueueCell) String() string {
	cs := make([]string, 0, len(c.counters))
	for _, k := range []string{"path.queue_full", "path.queue_expired", "path.handshake_queue_full"} {
		cs = append(cs, fmt.Sprintf("%s=%d", k, c.counters[k]))
	}
	policy := c.policy
	if policy == "" {
		policy = "default"
	}
	return fmt.Sprintf("rate=%gMbit policy=%s | goodput=%.2fMbit retrans=%d | ping median=%v p95=%v loss=%.0f%% | outer notsent=%dB | handshakes=%d extra=%v | %s",
		c.rate, policy, c.goodput, c.retransmits, c.pingMedian.Round(time.Millisecond), c.pingP95.Round(time.Millisecond), 100*c.pingLoss,
		c.notsent, c.handshakes, c.hsExtra.Round(time.Millisecond), strings.Join(cs, " "))
}

var (
	pingTime  = regexp.MustCompile(`time=([0-9.]+) ms`)
	notsentRe = regexp.MustCompile(`notsent:([0-9]+)`)
)

func measureSendQueue(t *testing.T, dev *lab.Node, target string, d time.Duration) sendQueueCell {
	t.Helper()
	c := sendQueueCell{dur: d}
	before, err := deviceCounters(dev, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var pingOut string
	var handshakes []time.Time
	stop := make(chan struct{})
	wg.Add(3)
	go func() {
		defer wg.Done()
		time.Sleep(d / 2)
		res, _ := execResult(dev, 10*time.Second, "ss", "-tin", "( dport = :443 )")
		if m := notsentRe.FindStringSubmatch(res.Stdout); m != nil {
			c.notsent, _ = strconv.Atoi(m[1])
		}
	}()
	go func() {
		defer wg.Done()
		// The upload's first seconds fill the queue first.
		time.Sleep(3 * time.Second)
		n := int((d - 4*time.Second) / (200 * time.Millisecond))
		res, _ := execResult(dev, d+20*time.Second, "ping", "-n", "-i", "0.2", "-W", "3", "-c", strconv.Itoa(n), target)
		pingOut = res.Stdout
	}()
	go func() {
		defer wg.Done()
		for {
			if h := lastHandshake(dev); !h.IsZero() && (len(handshakes) == 0 || !h.Equal(handshakes[len(handshakes)-1])) {
				handshakes = append(handshakes, h)
			}
			select {
			case <-stop:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	start := time.Now()
	res, err := execResult(dev, d+60*time.Second, "iperf3", "-c", target, "-t", strconv.Itoa(int(d.Seconds())), "-J")
	end := time.Now()
	close(stop)
	wg.Wait()
	if err != nil {
		t.Logf("iperf3: %v\n%s", err, res.Stdout)
	}
	var ip struct {
		End struct {
			SumSent struct {
				Retransmits int `json:"retransmits"`
			} `json:"sum_sent"`
			SumReceived struct {
				BitsPerSecond float64 `json:"bits_per_second"`
			} `json:"sum_received"`
		} `json:"end"`
	}
	if json.Unmarshal([]byte(res.Stdout), &ip) == nil {
		c.goodput = ip.End.SumReceived.BitsPerSecond / 1e6
		c.retransmits = ip.End.SumSent.Retransmits
	}
	var rtts []time.Duration
	for _, m := range pingTime.FindAllStringSubmatch(pingOut, -1) {
		ms, _ := strconv.ParseFloat(m[1], 64)
		rtts = append(rtts, time.Duration(ms*float64(time.Millisecond)))
	}
	if sent := int((d - 4*time.Second) / (200 * time.Millisecond)); sent > 0 {
		c.pingLoss = 1 - float64(len(rtts))/float64(sent)
	}
	if len(rtts) > 0 {
		slices.Sort(rtts)
		c.pingMedian = rtts[len(rtts)/2]
		c.pingP95 = rtts[len(rtts)*95/100]
	}
	var at []string
	for _, h := range handshakes {
		at = append(at, h.Sub(start).Round(100*time.Millisecond).String())
	}
	t.Logf("TP302 handshakes at %v from the upload's start (%v long)", at, end.Sub(start).Round(100*time.Millisecond))
	// Handshakes completed while the upload ran, and the gaps between
	// them: under saturation each rekey is due rekeyAfter after the last.
	var prev time.Time
	for _, h := range handshakes {
		if h.After(start) && h.Before(end) {
			c.handshakes++
		}
		if !prev.IsZero() && h.After(start) {
			c.hsExtra = max(c.hsExtra, h.Sub(prev)-rekeyAfter())
		}
		prev = h
	}
	if len(handshakes) > 0 && end.Sub(handshakes[len(handshakes)-1]) > rekeyAfter() {
		// The last one is overdue: count the wait so far.
		c.hsExtra = max(c.hsExtra, end.Sub(handshakes[len(handshakes)-1])-rekeyAfter())
	}
	after, err := deviceCounters(dev, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.counters = map[string]uint64{}
	for _, k := range []string{"path.queue_full", "path.queue_expired", "path.handshake_queue_full"} {
		c.counters[k] = after[k] - before[k]
	}
	return c
}

// lastHandshake is device-a's latest WireGuard handshake with any peer
// (server-1 is the only one in the lab), or zero.
func lastHandshake(dev *lab.Node) time.Time {
	st, err := readStatus(dev, 5*time.Second)
	if err != nil {
		return time.Time{}
	}
	var s struct {
		DataPlane struct {
			Peers []struct {
				LastHandshake time.Time `json:"last_handshake"`
			} `json:"peers"`
		} `json:"data_plane"`
	}
	var last time.Time
	if json.Unmarshal([]byte(st.raw), &s) == nil {
		for _, p := range s.DataPlane.Peers {
			if p.LastHandshake.After(last) {
				last = p.LastHandshake
			}
		}
	}
	return last
}
