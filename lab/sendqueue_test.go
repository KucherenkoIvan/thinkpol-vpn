//go:build lab

package lab_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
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

// sendQueueLab is the send queue's lab: device-a on one reality link to
// server-1 (in container mode, serving iperf3 on its overlay address),
// through a router that shapes the link.
type sendQueueLab struct {
	t                   *testing.T
	router, dev, server *lab.Node
	ifaces              []string // the router's, towards device-a and towards server-1
	target              netip.Addr
	version             string
	space               *m0Space
	iperf               *lab.Process
	devUp               *lab.Process // device-a's agent, the cell's
	serverLog           *lab.Process
}

// newSendQueueLab starts the send queue's lab.
func newSendQueueLab(t *testing.T) *sendQueueLab {
	return newSendQueueLabOn(t, "reality.yaml")
}

// newSendQueueLabOn is newSendQueueLab with another of lab/maps.
func newSendQueueLabOn(t *testing.T, spec string) *sendQueueLab {
	// server-1 in container mode: its worker's overlay address is in the
	// container, where iperf3 can listen on it.
	l := lab.Start(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.Server1, lab.Camouflage).
		WithCleanLinks("each test shapes the router's queues itself"))
	router, dev, server := l.Node(lab.Router), l.Node(lab.DeviceA), l.Node(lab.Server1)
	ifaces := []string{router.Interface(lab.NetDevices), router.Interface(lab.NetRelay)}
	camouflage := lab.StartCamouflage(t, l)
	space := newM0SpaceOn(t, router, server, lab.NetRelay)
	space.spec = "/src/lab/maps/" + spec
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	space.install(t, dev, "device-a", envelope)
	space.install(t, server, "server-1", envelope)
	target, _ := space.overlay(1)
	k := &sendQueueLab{t: t, router: router, dev: dev, server: server, ifaces: ifaces, target: target, version: version, space: space}
	configure(t, server, containerIsolation)
	startUp(t, server)
	waitStatus(t, server, closedOff(true), mapApplied(version))
	k.serverLog = followLog(t, server)
	waitLog(t, k.serverLog, workerApplied(version))
	return k
}

// run measures one cell: the link shaped to rate Mbit/s with
// sendQueueRTT's round trip, device-a's agent started with args, and a
// saturating upload for d.
func (k *sendQueueLab) run(rate float64, d time.Duration, args ...string) sendQueueCell {
	t := k.t
	// A cell starts from what the kernel learned of none before it: each
	// cell's outer TCP would otherwise start from the ssthresh and round
	// trip the last one left in the route's cache.
	for _, n := range []*lab.Node{k.dev, k.server} {
		n.MustExec(t, "ip", "tcp_metrics", "flush")
	}
	stop := k.up(rate, sendQueueRTT, args...)
	defer stop()
	devFrom, serverFrom := len(k.devUp.Output()), len(k.serverLog.Output())
	c := measureSendQueue(t, k.dev, k.target.String(), d)
	c.rate = rate
	// Read before the agent stops, which closes its link.
	for _, out := range []string{k.devUp.Output()[devFrom:], k.serverLog.Output()[serverFrom:]} {
		c.closed = append(c.closed, linkClosed.FindAllString(out, -1)...)
	}
	return c
}

// up shapes the link to rate Mbit/s with rtt's round trip, starts
// device-a's agent with args, waits for its link and server-1's
// iperf3, and returns what stops the agent. The shaping goes on before
// the agent starts, so its outer TCP sees it from its first segment (a
// delay switched on under a live link ends slow start early).
func (k *sendQueueLab) up(rate float64, rtt time.Duration, args ...string) (stop func()) {
	t := k.t
	shapeLink(t, k.router, k.ifaces, rate, rtt)
	up := k.dev.Start(t, upCommand(nil, args...)...)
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
func rekeyAfter() time.Duration { return 120 * time.Second / time.Duration(wgTimerScale) }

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
	router.WriteFile(t, "/tmp/labnetem", []byte(b.String()))
	router.MustExec(t, "tc", "-batch", "/tmp/labnetem")
}

// sendQueueCell is one measurement: a saturating upload, pings across it,
// and the handshakes and drops on device-a meanwhile.
type sendQueueCell struct {
	rate float64
	dur  time.Duration

	goodput     float64 // Mbit/s the receiver got
	retransmits int     // the inner TCP's
	pingMedian  time.Duration
	pingP95     time.Duration
	pingLoss    float64
	notsent     int           // bytes device-a's outer TCP held unsent, mid-upload
	notsentMax  int           // the most, read every second from the 3rd
	boundLo     int           // the least unsent_bound device-a's active link reported, read alike over the upload's second half
	boundHi     int           // the most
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
	return fmt.Sprintf("rate=%gMbit | goodput=%.2fMbit retrans=%d | ping median=%v p95=%v loss=%.0f%% | outer notsent=%dB max=%dB bound 2nd half=%d–%dB resent=%.2f%% | handshakes=%d extra=%v | %s | redials %s",
		c.rate, c.goodput, c.retransmits, c.pingMedian.Round(time.Millisecond), c.pingP95.Round(time.Millisecond), 100*c.pingLoss,
		c.notsent, c.notsentMax, c.boundLo, c.boundHi, 100*c.resent, c.handshakes, c.hsExtra.Round(time.Millisecond), strings.Join(cs, " "), c.redials)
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
		// Samples a second apart. Under an unsent bound the most read is
		// about the bound.
		start := time.Now()
		time.Sleep(3 * time.Second) //nolint:forbidigo // the upload fills the queue first
		first, half := true, false
		for time.Since(start) < d {
			at := time.Since(start)
			res, _ := execResult(dev, 10*time.Second, "ss", "-tin", "( dport = :443 )")
			if m := notsentRe.FindStringSubmatch(res.Stdout); m != nil {
				n, _ := strconv.Atoi(m[1])
				if at >= d/2 && !half {
					c.notsent, half = n, true
				}
				c.notsentMax = max(c.notsentMax, n)
			}
			if at < d/2 {
				time.Sleep(time.Second) //nolint:forbidigo // a sample a second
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
			time.Sleep(time.Second) //nolint:forbidigo // a sample a second
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(3 * time.Second) //nolint:forbidigo // the upload fills the queue first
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
	t.Logf("handshakes at %v from the upload's start (%v long)", at, end.Sub(start).Round(100*time.Millisecond))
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
