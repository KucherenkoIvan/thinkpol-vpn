//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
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

// sendQueueCappedRTT bounds the overlay's median round trip under a
// saturating TCP upload at 2 Mbit/s and sendQueueRTT, with the outer
// TCP's send buffer at sendQueueWmem: the path's round trip, the router's
// queue (up to 100 ms), and the link queue's. Measured (TP-302's Notes):
// 135–150 ms with CoDel, 700–750 ms with the legacy queue of 256
// packets, 450–460 ms with one of 64.
const sendQueueCappedRTT = 400 * time.Millisecond

// sendQueueHandshakeLate bounds how long after falling due (rekeyAfter
// after the last) each handshake completes in the capped cell: the path's
// round trip and the outer TCP's buffer. Measured: 150–190 ms with the
// WireGuard control lane, 450 ms to 4.1 s through the legacy queue.
const sendQueueHandshakeLate = 300 * time.Millisecond

// sendQueueWmem caps device-a's TCP send buffers in the capped cell.
const sendQueueWmem = "65536"

// sendQueueDefaultRTT and sendQueueDefaultRetrans bound the overlay's
// median round trip and the inner TCP's retransmits under the same upload
// with the kernel's default buffers, where the outer TCP's unsent bytes
// (100–150 KB at 2 Mbit/s) add their own 0.4–0.6 s whatever the link
// queue. Measured (TP-302's Notes, 3 runs each): 734–794 ms and 182–194
// with CoDel, 1.58–1.68 s and 609–636 with the legacy queue of 256
// packets; the bounds sit about halfway.
const (
	sendQueueDefaultRTT     = 1200 * time.Millisecond
	sendQueueDefaultRetrans = 400
)

// TestSendQueueBelowCappedOuterBuffer (TP-302) checks the link queue on
// its own: device-a uploads over its one reality link to server-1 as fast
// as TCP goes, through a router that shapes the link to 2 Mbit/s with a
// 100 ms round trip, while it pings server-1 across the overlay and
// WireGuard rekeys (every 12 s at the lab's timer scale), with its outer
// TCP's send buffer capped at sendQueueWmem. Left to grow, that buffer's
// unsent bytes delay handshakes past WireGuard's retry at the lab's timer
// scale (0.5 s) under any link queue (TestSendQueueUnderSaturation). A
// component check, not what the product runs: the cap stood in for
// TCP_NOTSENT_LOWAT before TP-305, whose own bound is left at the
// kernel's (unsent_limit_bytes 0) here, so the cell measures what it
// measured then (TestNotSentLowatUnderSaturation is the product's).
// WireGuard's handshakes must complete on time (sendQueueHandshakeLate)
// and the pings' median round trip stay under sendQueueCappedRTT: a link
// queue that holds seconds of packets fails both
// (THINKPOL_LAB_TP302_POLICY=taildrop runs the cell with the legacy
// queue).
func TestSendQueueBelowCappedOuterBuffer(t *testing.T) {
	t.Parallel()
	k := newSendQueueLab(t, sendQueueWmem)
	c := k.run(sendQueueSpec{rate: 2, rtt: sendQueueRTT, policy: os.Getenv("THINKPOL_LAB_TP302_POLICY"), lowat: "0", d: 30 * time.Second})
	t.Logf("TP302 %s", c)
	if c.handshakes < 2 {
		t.Errorf("%d WireGuard handshakes completed in %v of saturation, want 2 or more (a rekey every %v)", c.handshakes, c.dur, rekeyAfter())
	}
	if c.hsExtra > sendQueueHandshakeLate {
		t.Errorf("a handshake completed %v after it fell due, want within %v", c.hsExtra, sendQueueHandshakeLate)
	}
	if c.pingMedian <= 0 || c.pingMedian > sendQueueCappedRTT {
		t.Errorf("median overlay round trip under load %v, want at most %v", c.pingMedian, sendQueueCappedRTT)
	}
}

// TestSendQueueUnderSaturation (TP-302) is the same upload with the
// kernel's default buffers and its own unsent bound (unsent_limit_bytes 0,
// what the product ran before TP-305). The pings' median round trip must
// stay under sendQueueDefaultRTT and the inner TCP's retransmits under
// sendQueueDefaultRetrans, both of which the legacy queue of 256 packets
// fails (THINKPOL_LAB_TP302_POLICY=taildrop). Handshakes are only logged:
// here they wait behind the outer TCP's unsent bytes, longer than
// WireGuard's retry at the lab's timer scale, under any link queue.
func TestSendQueueUnderSaturation(t *testing.T) {
	t.Parallel()
	k := newSendQueueLab(t, "")
	c := k.run(sendQueueSpec{rate: 2, rtt: sendQueueRTT, policy: os.Getenv("THINKPOL_LAB_TP302_POLICY"), lowat: "0", d: 30 * time.Second})
	t.Logf("TP302 %s", c)
	if c.pingMedian <= 0 || c.pingMedian > sendQueueDefaultRTT {
		t.Errorf("median overlay round trip under load %v, want at most %v", c.pingMedian, sendQueueDefaultRTT)
	}
	if c.goodput <= 0 || c.retransmits > sendQueueDefaultRetrans {
		t.Errorf("inner TCP: %d retransmits at %.2f Mbit/s, want at most %d (and a measured upload)", c.retransmits, c.goodput, sendQueueDefaultRetrans)
	}
}

// TestSendQueueSweep measures, with THINKPOL_LAB_TP302_SWEEP=1, every
// cell of THINKPOL_LAB_TP302_RATES (Mbit/s, default 2,5,20,100) and
// THINKPOL_LAB_TP302_POLICIES ("taildrop" for the legacy queue of 256
// packets, "taildrop<n>" of n, "default" for the product's; default
// taildrop,taildrop64,default), the outer TCP's send buffer capped at
// THINKPOL_LAB_TP302_WMEM bytes if set, the outer TCP's unsent bound the
// product's (TP-305): the table to the log, nothing judged.
func TestSendQueueSweep(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_TP302_SWEEP") == "" {
		t.Skip("a measurement: THINKPOL_LAB_TP302_SWEEP=1 runs it")
	}
	t.Parallel()
	cell := startSendQueueLab(t, os.Getenv("THINKPOL_LAB_TP302_WMEM"))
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

// startSendQueueLab starts the send queue's lab, device-a's outer TCP
// send buffer capped at wmem bytes unless wmem is empty, and returns its
// cell: shaped to rate Mbit/s, device-a's agent started with policy's
// link queue ("" or "default": the product's; "taildrop[n]": the legacy
// queue of n packets, 256 by default), a saturating upload for d.
func startSendQueueLab(t *testing.T, wmem string) func(rate float64, policy string, d time.Duration) sendQueueCell {
	return newSendQueueLab(t, wmem).cell
}

// sendQueueLab is the send queue's lab: device-a on one reality link to
// server-1 (in container mode, serving iperf3 on its overlay address),
// through a router that shapes the link.
type sendQueueLab struct {
	t                   *testing.T
	router, dev, server *lab.Node
	ifaces              []string // the router's, towards device-a and towards server-1
	target              netip.Addr
	version             string
	iperf               *lab.Process
	devUp               *lab.Process // device-a's agent, the cell's
	// serverUp is server-1's agent, and serverLowat its
	// reality's unsent_limit_bytes ("" the product's default).
	serverUp    *lab.Process
	serverLowat string
}

// newSendQueueLab starts the send queue's lab, device-a's outer TCP send
// buffer capped at wmem bytes unless wmem is empty.
func newSendQueueLab(t *testing.T, wmem string) *sendQueueLab {
	return newSendQueueLabOn(t, "reality.yaml", wmem)
}

// newSendQueueLabOn is newSendQueueLab with another of lab/maps.
func newSendQueueLabOn(t *testing.T, spec, wmem string) *sendQueueLab {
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
	if wmem != "" {
		// The outer TCP's send buffer, capped in device-a's namespace.
		dev.MustExec(t, "sysctl", "-w", "net.ipv4.tcp_wmem=4096 16384 "+wmem)
	}
	ifaces := []string{router.Interface(lab.NetDevices), router.Interface(lab.NetRelay)}
	camouflage := lab.StartCamouflage(t, l)
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/" + spec
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	space.install(t, dev, "device-a", envelope)
	space.install(t, server, "server-1", envelope)
	target, _ := space.overlay(1)
	k := &sendQueueLab{t: t, router: router, dev: dev, server: server, ifaces: ifaces, target: target, version: version}
	k.startServer("")
	return k
}

// startServer (re)starts server-1's agent with lowat as reality's
// unsent_limit_bytes ("" leaves the product's default), and waits for its worker.
func (k *sendQueueLab) startServer(lowat string) {
	t := k.t
	k.serverLowat = lowat
	if k.serverUp != nil {
		_ = k.serverUp.Stop()
		if k.iperf != nil {
			_ = k.iperf.Stop()
			k.iperf = nil
		}
	}
	over := []string{containerIsolation}
	if lowat != "" {
		over = append(over, `{"transports": {"reality": {"options": `+unsentLimit(lowat)+`}}}`)
	}
	configure(t, k.server, over...)
	k.serverUp = startUp(t, k.server)
	waitStatus(t, k.server, inMode("server"), mapApplied(k.version))
	waitLog(t, k.serverUp, workerApplied(k.version))
}

// unsentLimit is reality's options object with lowat, bytes or "auto", as
// its unsent_limit_bytes.
func unsentLimit(lowat string) string {
	if _, err := strconv.Atoi(lowat); err != nil {
		lowat = strconv.Quote(lowat)
	}
	return `{"unsent_limit_bytes": ` + lowat + `}`
}

// cell measures one cell: the link shaped to rate Mbit/s, device-a's
// agent started with policy's link queue ("" or "default": the product's;
// "taildrop[n]": the legacy queue of n packets, 256 by default), a
// saturating upload for d.
func (k *sendQueueLab) cell(rate float64, policy string, d time.Duration) sendQueueCell {
	return k.run(sendQueueSpec{rate: rate, rtt: sendQueueRTT, policy: policy, d: d})
}

// sendQueueSpec is one cell's setup: the link shaped to rate Mbit/s with
// rtt's round trip; device-a's link queue (policy, as cell's) and its
// outer TCP's unsent bound (lowat: "" for the product's default, else
// the bytes given to unsent_limit_bytes, "0" the kernel's default), and its
// TCP send buffer capped at wmem bytes for this cell if set; a saturating
// upload for d. With down the transfer is a download instead, server-1
// writing: lowat is then server-1's (its agent restarted
// when it changes), and device-a keeps the product's.
type sendQueueSpec struct {
	rate   float64
	rtt    time.Duration
	policy string
	lowat  string
	wmem   string
	// coalesce is device-a's reality option coalesce, "on" or "off", set
	// with no lowat; "" leaves it as configure wrote it.
	coalesce string
	down     bool
	d        time.Duration
}

// run measures one cell.
func (k *sendQueueLab) run(s sendQueueSpec) sendQueueCell {
	t := k.t
	var env, args []string
	if s.policy != "" && s.policy != "default" {
		n := strings.TrimPrefix(s.policy, "taildrop")
		if n == "" {
			n = "256"
		}
		env = []string{"THINKPOL_LAB=1", "THINKPOL_LAB_PATH_LEGACY_QUEUE=" + n}
	}
	if s.down && s.lowat != k.serverLowat {
		k.startServer(s.lowat)
	}
	if s.lowat != "" && !s.down {
		args = []string{"-transports.reality.options", unsentLimit(s.lowat)}
	}
	if s.coalesce != "" {
		args = []string{"-transports.reality.options", fmt.Sprintf(`{"coalesce": %t}`, s.coalesce == "on")}
	}
	// A cell starts from what the kernel learned of none before it: each
	// cell's outer TCP would otherwise start from the ssthresh and round
	// trip the last one left in the route's cache.
	if os.Getenv("THINKPOL_LAB_TP305_KEEP_METRICS") == "" {
		for _, n := range []*lab.Node{k.dev, k.server} {
			_, _ = execResult(n, 10*time.Second, "ip", "tcp_metrics", "flush")
		}
	}
	if s.wmem != "" {
		was := strings.TrimSpace(k.dev.MustExec(t, "sysctl", "-n", "net.ipv4.tcp_wmem"))
		k.dev.MustExec(t, "sysctl", "-w", "net.ipv4.tcp_wmem=4096 16384 "+s.wmem)
		defer k.dev.MustExec(t, "sysctl", "-w", "net.ipv4.tcp_wmem="+strings.Join(strings.Fields(was), " "))
	}
	stop := k.up(s.rate, s.rtt, env, args...)
	defer stop()
	devFrom, serverFrom := len(k.devUp.Output()), len(k.serverUp.Output())
	c := measureSendQueue(t, k.dev, k.target.String(), s.down, s.d)
	c.rate, c.rtt, c.policy, c.lowat, c.down = s.rate, s.rtt, s.policy, s.lowat, s.down
	// Read before the agent stops, which closes its link.
	for _, out := range []string{k.devUp.Output()[devFrom:], k.serverUp.Output()[serverFrom:]} {
		c.closed = append(c.closed, linkClosed.FindAllString(out, -1)...)
	}
	return c
}

// up shapes the link to rate Mbit/s with rtt's round trip, starts
// device-a's agent with env and args, waits for its link and server-1's
// iperf3, and returns what stops the agent. The shaping goes on before
// the agent starts, so its outer TCP sees it from its first segment (a
// delay switched on under a live link ends slow start early).
func (k *sendQueueLab) up(rate float64, rtt time.Duration, env []string, args ...string) (stop func()) {
	t := k.t
	shapeLink(t, k.router, k.ifaces, rate, rtt)
	up := k.dev.Start(t, upCommand(env, args...)...)
	k.devUp = up
	waitStatus(t, k.dev, mapApplied(k.version), linkUp)
	ping(t, k.dev, k.target)
	if k.iperf == nil {
		k.iperf = k.server.Start(t, "iperf3", "-s", "-B", k.target.String())
		waitListeners(t, k.server, 5201, 1)
	}
	return func() { _ = up.Stop() }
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
		fmt.Fprintf(&b, "qdisc add dev %s root netem delay %dus rate %gmbit limit %d\n", i, (rtt / 2).Microseconds(), rate, limit)
	}
	router.WriteFile(t, "/tmp/tp302-netem", []byte(b.String()))
	router.MustExec(t, "tc", "-batch", "/tmp/tp302-netem")
}

// sendQueueCell is one measurement: a saturating upload, pings across it,
// and the handshakes and drops on device-a meanwhile.
type sendQueueCell struct {
	rate   float64
	rtt    time.Duration
	policy string
	lowat  string
	down   bool
	dur    time.Duration

	goodput     float64 // Mbit/s the receiver got
	retransmits int     // the inner TCP's
	pingMedian  time.Duration
	pingP95     time.Duration
	pingLoss    float64
	notsent     int           // bytes device-a's outer TCP held unsent, mid-upload
	notsentMax  int           // the most, read every second from the 3rd
	boundLo     int           // the least unsent_bound device-a's active link reported, read alike over the upload's second half
	boundHi     int           // the most
	sndbuf      float64       // the share of its busy time device-a's outer TCP says its send buffer limited it; -1 unread
	handshakes  int           // completed during the upload
	hsExtra     time.Duration // the longest gap between handshakes, less rekeyAfter
	counters    map[string]uint64
	redials     string   // device-a's redials of a degraded link after the upload
	closed      []string // both ends' close lines of links closed meanwhile
	resent      float64  // its outer connection's latest judged resent share
}

func (c sendQueueCell) String() string {
	cs := make([]string, 0, len(c.counters))
	for _, k := range []string{"path.queue_full", "path.queue_expired", "path.wg_control_queue_full"} {
		cs = append(cs, fmt.Sprintf("%s=%d", k, c.counters[k]))
	}
	policy := c.policy
	if policy == "" {
		policy = "default"
	}
	lowat := c.lowat
	if lowat == "" {
		lowat = "default"
	}
	dir := "up"
	if c.down {
		dir = "down"
	}
	return fmt.Sprintf("rate=%gMbit rtt=%v %s policy=%s lowat=%s | goodput=%.2fMbit retrans=%d | ping median=%v p95=%v loss=%.0f%% | outer notsent=%dB max=%dB bound 2nd half=%d–%dB sndbuf limited=%.0f%% resent=%.2f%% | handshakes=%d extra=%v | %s | redials %s",
		c.rate, c.rtt, dir, policy, lowat, c.goodput, c.retransmits, c.pingMedian.Round(time.Millisecond), c.pingP95.Round(time.Millisecond), 100*c.pingLoss,
		c.notsent, c.notsentMax, c.boundLo, c.boundHi, 100*c.sndbuf, 100*c.resent, c.handshakes, c.hsExtra.Round(time.Millisecond), strings.Join(cs, " "), c.redials)
}

var (
	pingTime  = regexp.MustCompile(`time=([0-9.]+) ms`)
	notsentRe = regexp.MustCompile(`notsent:([0-9]+)`)
	busyRe    = regexp.MustCompile(`busy:([0-9]+)ms`)
	sndbufRe  = regexp.MustCompile(`sndbuf_limited:([0-9]+)ms`)
)

func measureSendQueue(t *testing.T, dev *lab.Node, target string, down bool, d time.Duration) sendQueueCell {
	t.Helper()
	c := sendQueueCell{dur: d, sndbuf: -1}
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
		// Under an unsent bound the most read is about the bound. A
		// download's writer is server-1, whose links are its worker's:
		// only device-a's are read.
		start := time.Now()
		time.Sleep(3 * time.Second)
		first, half := true, false
		for time.Since(start) < d && !down {
			at := time.Since(start)
			res, _ := execResult(dev, 10*time.Second, "ss", "-tin", "( dport = :443 )")
			if m := notsentRe.FindStringSubmatch(res.Stdout); m != nil {
				n, _ := strconv.Atoi(m[1])
				if at >= d/2 && !half {
					c.notsent, half = n, true
				}
				c.notsentMax = max(c.notsentMax, n)
			}
			if m := busyRe.FindStringSubmatch(res.Stdout); m != nil {
				busy, _ := strconv.Atoi(m[1])
				limited := 0 // ss leaves a zero out
				if m := sndbufRe.FindStringSubmatch(res.Stdout); m != nil {
					limited, _ = strconv.Atoi(m[1])
				}
				c.sndbuf = float64(limited) / float64(max(busy, 1))
			}
			if at < d/2 {
				time.Sleep(time.Second)
				continue
			}
			if st, err := readStatus(dev, 5*time.Second); err == nil && st.DataPlane != nil {
				for _, nb := range st.DataPlane.Neighbors {
					for _, l := range nb.Links {
						if b, ok := l.unsentBound(); ok && l.Active {
							if first {
								c.boundLo, first = b, false
							}
							c.boundLo, c.boundHi = min(c.boundLo, b), max(c.boundHi, b)
						}
					}
				}
			}
			time.Sleep(time.Second)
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
	iperf := []string{"iperf3", "-c", target, "-t", strconv.Itoa(int(d.Seconds())), "-J"}
	if down {
		iperf = append(iperf, "-R")
	}
	res, err := execResult(dev, d+60*time.Second, iperf...)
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
	for _, k := range []string{"path.queue_full", "path.queue_expired", "path.wg_control_queue_full"} {
		c.counters[k] = after[k] - before[k]
	}
	// The outer TCP's own loss at the bottleneck, and whether it made
	// device-a open a fresh connection: logged, not judged.
	if st, err := readStatus(dev, 10*time.Second); err == nil && st.DataPlane != nil && len(st.DataPlane.Neighbors) == 1 {
		n := st.DataPlane.Neighbors[0]
		c.redials = n.Redials
		for _, l := range n.Links {
			if s, ok := l.resentShare(); l.Active && ok {
				c.resent = s
			}
		}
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
