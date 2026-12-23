//go:build lab

package lab_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// The lab's measurements of coalescing (TP-304; docs/design/transports.md
// "Writing what is already queued") judge rates and round trips, which
// depend on what else the lab's machine runs. So `make lab-test` runs only
// TestCoalescingReachesEveryWriter, which counts records, and
// THINKPOL_LAB_COALESCE=1 runs the rest, alone.

// coalesceConfig is a node's reality option coalesce (configure): arm is
// on, off, or empty for the product's default.
func coalesceConfig(arm string) string {
	if arm == "" {
		return `{}`
	}
	return fmt.Sprintf(`{"transports": {"reality": {"options": {"coalesce": %t}}}}`, arm == "on")
}

// coalesceRuns skips a measurement nobody asked for, and says how many
// runs each arm gets (THINKPOL_LAB_COALESCE_RUNS, default 3).
func coalesceRuns(t *testing.T) int {
	t.Helper()
	if os.Getenv("THINKPOL_LAB_COALESCE") == "" {
		t.Skip("a measurement: THINKPOL_LAB_COALESCE=1 runs it")
	}
	if s := os.Getenv("THINKPOL_LAB_COALESCE_RUNS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			t.Fatalf("THINKPOL_LAB_COALESCE_RUNS=%q", s)
		}
		return n
	}
	return 3
}

// abba runs f for each arm runs times, in the order a b b a a b …, so that
// a drift of the machine falls on them alike.
func abba(runs int, arms []string, f func(arm string)) {
	for i := range runs {
		order := slices.Clone(arms)
		if i%2 == 1 {
			slices.Reverse(order)
		}
		for _, arm := range order {
			f(arm)
		}
	}
}

func medianOf[T cmp.Ordered](v []T) (m T) {
	if len(v) == 0 {
		return m
	}
	s := slices.Sorted(slices.Values(v))
	return s[len(s)/2]
}

// coalesceLab is device-a → server-1 → device-b over reality, server-1 in
// container mode.
type coalesceLab struct {
	t                         *testing.T
	router, relay, devA, devB *lab.Node
	a4, b4                    netip.Addr
	version                   string
	procs                     []*lab.Process
	// device-b's coalescing, if not the arm's, and its agent's environment.
	peerArm string
	peerEnv []string
}

func newCoalesceLab(t *testing.T) *coalesceLab {
	t.Helper()
	l := lab.Start(t, lab.Upstream().WithConfined(lab.Server1).Only(lab.Router, lab.DeviceA, lab.DeviceB, lab.Server1, lab.Camouflage))
	k := &coalesceLab{t: t, router: l.Node(lab.Router), relay: l.Node(lab.Server1), devA: l.Node(lab.DeviceA), devB: l.Node(lab.DeviceB)}
	camouflage := lab.StartCamouflage(t, l)
	space := newM0SpaceOn(t, k.router, k.relay, lab.NetRelay)
	space.spec = "/src/lab/maps/reality.yaml"
	space.env = append(space.env, "CAMOUFLAGE_IPV4="+camouflage[0].Addr().String())
	envelope, version := space.build(t)
	k.version = version
	space.install(t, k.relay, "server-1", envelope)
	space.install(t, k.devA, "device-a", envelope)
	space.install(t, k.devB, "device-b", envelope)
	k.a4, _ = space.overlay(2)
	k.b4, _ = space.overlay(3)
	return k
}

// start starts every agent afresh with coalescing as arm says, and waits
// until the devices reach each other.
func (k *coalesceLab) start(arm string) {
	t := k.t
	t.Helper()
	k.stop()
	configure(t, k.relay, containerIsolation, coalesceConfig(arm))
	configure(t, k.devA, coalesceConfig(arm))
	configure(t, k.devB, coalesceConfig(cmp.Or(k.peerArm, arm)))
	relay := startUp(t, k.relay)
	waitStatus(t, k.relay, inMode("server"), mapApplied(k.version))
	waitLog(t, relay, workerApplied(k.version))
	k.procs = []*lab.Process{relay, startUp(t, k.devA), k.devB.Start(t, upCommand(k.peerEnv)...)}
	waitStatus(t, k.devA, mapApplied(k.version), linkUp)
	waitStatus(t, k.devB, mapApplied(k.version), linkUp)
	ping(t, k.devA, k.b4)
	ping(t, k.devB, k.a4)
}

func (k *coalesceLab) stop() {
	for _, p := range slices.Backward(k.procs) {
		_ = p.Stop()
	}
	k.procs = nil
}

// iperfCell is one iperf3 transfer.
type iperfCell struct {
	mbit float64 // the receiver's
	lost float64 // UDP's, percent
	// resent is how many segments TCP sent again.
	resent int
}

// iperf runs one transfer from one device to the other for d with flags,
// against a server of its own.
func (k *coalesceLab) iperf(from, to *lab.Node, addr netip.Addr, d time.Duration, flags ...string) iperfCell {
	t := k.t
	t.Helper()
	srv := to.Start(t, "iperf3", "-s", "-1", "-B", addr.String())
	defer func() { _ = srv.Stop() }()
	waitListeners(t, to, 5201, 1)
	res, err := execResult(from, d+30*time.Second, append([]string{"iperf3", "-c", addr.String(), "-t", strconv.Itoa(int(d.Seconds())), "-J"}, flags...)...)
	if err != nil {
		t.Errorf("iperf3 %v: %v\n%s", flags, err, res.Stdout)
		return iperfCell{}
	}
	var out struct {
		End struct {
			Sent struct {
				Retransmits int `json:"retransmits"`
			} `json:"sum_sent"`
			Received struct {
				BitsPerSecond float64 `json:"bits_per_second"`
			} `json:"sum_received"`
			Sum struct {
				BitsPerSecond float64 `json:"bits_per_second"`
				LostPercent   float64 `json:"lost_percent"`
			} `json:"sum"`
		} `json:"end"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Errorf("iperf3's JSON: %v", err)
	}
	c := iperfCell{mbit: out.End.Received.BitsPerSecond / 1e6, lost: out.End.Sum.LostPercent, resent: out.End.Sent.Retransmits}
	if c.mbit == 0 {
		c.mbit = out.End.Sum.BitsPerSecond / 1e6 * (1 - c.lost/100)
	}
	return c
}

// written is what a device's active link wrote so far.
type written struct{ packets, bytes, records, atCap uint64 }

// writtenBy reads what n's active link wrote.
func writtenBy(t *testing.T, n *lab.Node) written {
	t.Helper()
	l, err := activeLinkOf(n)
	if err != nil {
		t.Fatal(err)
	}
	num := func(s string) uint64 {
		v, _ := strconv.ParseUint(s, 10, 64)
		return v
	}
	return written{num(l.PacketsOut), num(l.BytesOut), num(l.Diag["records_out"]), num(l.Diag["records_at_cap"])}
}

func activeLinkOf(n *lab.Node) (linkStatus, error) {
	st, err := readStatus(n, 10*time.Second)
	if err != nil {
		return linkStatus{}, err
	}
	if st.DataPlane != nil {
		for _, nb := range st.DataPlane.Neighbors {
			for _, l := range nb.Links {
				if l.Active {
					return l, nil
				}
			}
		}
	}
	return linkStatus{}, fmt.Errorf("%s has no active link", n.Name)
}

func (w written) since(b written) written {
	return written{w.packets - b.packets, w.bytes - b.bytes, w.records - b.records, w.atCap - b.atCap}
}

func (w written) String() string {
	per := func(a, b uint64) float64 { return float64(a) / max(float64(b), 1) }
	return fmt.Sprintf("%d frames in %d records (%.1f a record, %.0f records/MB, %.0f%% at the cap, %.0f frames a run)",
		w.packets, w.records, per(w.packets, w.records), 1e6*per(w.records, w.bytes), 100*per(w.atCap, w.records), per(w.packets, w.records-w.atCap))
}

// TestCoalescingReachesEveryWriter: with nothing set, device-a's writer and
// the relay's, a worker's, write records of several frames each under a
// saturating transfer, and device-a's full ones; with reality's option
// coalesce off in each node's config.json, which the worker gets from its
// supervisor, every record is one frame's. Read from the router's capture, so a node
// that says one thing and writes another fails.
func TestCoalescingReachesEveryWriter(t *testing.T) {
	t.Parallel()
	k := newCoalesceLab(t)
	// Slow enough that a capture keeps up and the links' writers wait for
	// their sockets, fast enough for full records (26 Mbit/s).
	shapeLink(t, k.router, []string{k.router.Interface(lab.NetDevices), k.router.Interface(lab.NetRelay)}, 60, 20*time.Millisecond)
	relay, devA, devB := k.relay.IPv4(lab.NetRelay), k.devA.IPv4(lab.NetDevices), k.devB.IPv4(lab.NetDevices)
	// Only what is read below: on a busy machine a capture of it all loses
	// packets, which fails the test.
	sent := fmt.Sprintf("outbound and tcp port 443 and ((src host %s and dst host %s) or (src host %s and dst host %s))", devA, relay, relay, devB)
	for _, arm := range []string{"", "off"} {
		c := k.router.Capture(t, sent)
		k.start(arm)
		got := k.iperf(k.devA, k.devB, k.b4, 4*time.Second)
		l, err := activeLinkOf(k.devA)
		if err != nil {
			t.Fatal(err)
		}
		k.stop()
		packets := c.Stop()
		up, down := recordSizes(packets, devA, relay), recordSizes(packets, relay, devB)
		t.Logf("coalesce %q: %.1f Mbit/s; device-a wrote %s; server-1 wrote %s; device-a's diag %v", arm, got.mbit, sizeSummary(up), sizeSummary(down), l.Diag)
		if len(up) < 1000 || len(down) < 1000 && arm == "off" || len(down) < 200 {
			t.Fatalf("coalesce %q: %d and %d records captured: the transfer didn't load the links", arm, len(up), len(down))
		}
		_, counts := l.Diag["records_at_cap"]
		if arm == "off" {
			if m := max(slices.Max(up), slices.Max(down)); m > oneFrameRecord || counts {
				t.Errorf("coalesce %q: a record of %d bytes, want at most one full packet's, under %d; diag %v", arm, m, oneFrameRecord, l.Diag)
			}
			continue
		}
		if n := countOver(up, 16405); n < 50 || !counts {
			t.Errorf("by default device-a wrote %d full records, want 50 or more; diag %v", n, l.Diag)
		}
		if n := countOver(down, oneFrameRecord); n < 100 {
			t.Errorf("by default server-1 wrote %d records of more than one frame, want 100 or more: its worker doesn't coalesce", n)
		}
	}
}

// oneFrameRecord is over the record of one packet at any MTU the lab's
// overlay has (about 1,500 bytes), and under one of two full packets.
const oneFrameRecord = 1600

func countOver(sizes []int, n int) (count int) {
	for _, s := range sizes {
		if s > n {
			count++
		}
	}
	return count
}

func sizeSummary(sizes []int) string {
	if len(sizes) == 0 {
		return "no records"
	}
	return fmt.Sprintf("%d records, median %d bytes, largest %d, %d full", len(sizes), medianOf(sizes), slices.Max(sizes), countOver(sizes, 16405))
}

// TestCoalescingThroughputFloor: through a relay at LAN speed, with
// nothing shaping the links, coalescing at every node carries at least
// twice what one record per packet does, each way. UDP offered at
// 400 Mbit/s, the relay's CPU and the sender's records are logged.
func TestCoalescingThroughputFloor(t *testing.T) {
	runs := coalesceRuns(t)
	k := newCoalesceLab(t)
	const d = 20 * time.Second
	ab, ba := map[string][]float64{}, map[string][]float64{}
	abba(runs, []string{"on", "off"}, func(arm string) {
		k.start(arm)
		for _, way := range []struct {
			name     string
			from, to *lab.Node
			addr     netip.Addr
			got      map[string][]float64
		}{{"a→b", k.devA, k.devB, k.b4, ab}, {"b→a", k.devB, k.devA, k.a4, ba}} {
			before, ticks := writtenBy(t, way.from), cpuTicks(k.relay)
			rtts := make(chan []time.Duration)
			go func() { rtts <- pings(way.from, way.addr, d-2*time.Second) }()
			c := k.iperf(way.from, way.to, way.addr, d)
			way.got[arm] = append(way.got[arm], c.mbit)
			t.Logf("coalesce %s %s: ping beside the transfer %s", arm, way.name, spread(<-rtts))
			cpu := float64(cpuTicks(k.relay)-ticks) / d.Seconds()
			t.Logf("TP304 %s %s: TCP %.0f Mbit/s, the relay at %.0f%% of a CPU; the sender wrote %s", arm, way.name, c.mbit, cpu, writtenBy(t, way.from).since(before))
		}
		full := queueFull(k.devA)
		u := k.iperf(k.devA, k.devB, k.b4, 10*time.Second, "-u", "-b", "400M", "-l", "1200")
		t.Logf("TP304 %s UDP 400 Mbit/s offered: %.0f received, %.1f%% lost; device-a's queue_full +%d", arm, u.mbit, u.lost, queueFull(k.devA)-full)
	})
	for name, got := range map[string]map[string][]float64{"a→b": ab, "b→a": ba} {
		on, off := medianOf(got["on"]), medianOf(got["off"])
		t.Logf("TP304 %s medians: on %.0f, off %.0f Mbit/s (%.1f×); runs on %.0f, off %.0f", name, on, off, on/off, got["on"], got["off"])
		if off <= 0 || on < 2*off {
			t.Errorf("%s: coalescing carries %.0f Mbit/s against %.0f, want at least twice", name, on, off)
		}
	}
}

// queueFull is path.queue_full of n's status, 0 where it shows none.
func queueFull(n *lab.Node) uint64 {
	c, err := deviceCounters(n, 10*time.Second)
	if err != nil {
		return 0
	}
	return c["path.queue_full"]
}

// pings pings to from from every 200 ms for d, and returns the round trips.
func pings(from *lab.Node, to netip.Addr, d time.Duration) []time.Duration {
	res, _ := execResult(from, d+20*time.Second, "ping", "-n", "-i", "0.2", "-W", "3", "-c", strconv.Itoa(int(d/(200*time.Millisecond))), to.String())
	var rtts []time.Duration
	for _, m := range pingTime.FindAllStringSubmatch(res.Stdout, -1) {
		ms, _ := strconv.ParseFloat(m[1], 64)
		rtts = append(rtts, time.Duration(ms*float64(time.Millisecond)))
	}
	slices.Sort(rtts)
	return rtts
}

// TestCoalescingKeepsLightLoadLatency: an overlay ping through the relay,
// on an idle link and beside a transfer held to 50 Mbit/s, takes no longer
// with coalescing than without: the median within the larger of 0.2 ms and
// 10 %, the 95th percentile within 25 %, each the median of the runs'.
//
// The arms are compared with the CPUs kept from sleeping. Left alone, a
// ping's round trip is likely mostly CPUs waking up, and the arm that
// writes a record per packet keeps them awake by its own work. There each
// arm is held to itself: its ping beside the transfer takes no longer than
// on its idle link.
func TestCoalescingKeepsLightLoadLatency(t *testing.T) {
	runs := coalesceRuns(t)
	k := newCoalesceLab(t)
	const d = 30 * time.Second
	type key struct{ arm, load string }
	p50, p95 := map[key][]time.Duration{}, map[key][]time.Duration{}
	measure := func(arm, load string) {
		before := writtenBy(t, k.devA)
		rtts := pings(k.devA, k.b4, d)
		wrote := writtenBy(t, k.devA).since(before)
		if want := int(d / (200 * time.Millisecond)); len(rtts) < want*9/10 {
			t.Errorf("coalesce %s, %s: %d of %d pings answered", arm, load, len(rtts), want)
			return
		}
		at := func(pct int) time.Duration { return rtts[len(rtts)*pct/100] }
		cell := key{arm, load}
		p50[cell] = append(p50[cell], at(50))
		p95[cell] = append(p95[cell], at(95))
		t.Logf("TP304 coalesce %s, %s: ping p10 %v, p25 %v, median %v, p75 %v, p90 %v, p95 %v; device-a wrote %s", arm, load, at(10), at(25), at(50), at(75), at(90), at(95), wrote)
	}
	loaded := func(arm, load string) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			k.iperf(k.devA, k.devB, k.b4, d+4*time.Second, "-b", "50M")
		}()
		time.Sleep(2 * time.Second)
		measure(arm, load)
		<-done
	}
	abba(runs, []string{"on", "off"}, func(arm string) {
		k.start(arm)
		// A process on each CPU that sleeps 50 µs at a time.
		awake := k.router.Start(t, "sh", "-c", fmt.Sprintf(`for i in $(seq 0 $(($(nproc)-1))); do timeout %d taskset -c $i perl -e 'select(undef,undef,undef,0.00005) while 1' & done; wait`, int(2*d.Seconds())+20))
		measure(arm, "idle, CPUs awake")
		loaded(arm, "50 Mbit/s, CPUs awake")
		_ = awake.Stop()
		k.router.MustExec(t, "sh", "-c", "while pgrep -x perl >/dev/null; do sleep 0.5; done")
		measure(arm, "idle")
		loaded(arm, "50 Mbit/s")
	})
	for _, load := range []string{"idle, CPUs awake", "50 Mbit/s, CPUs awake", "idle", "50 Mbit/s"} {
		m, m0 := medianOf(p50[key{"on", load}]), medianOf(p50[key{"off", load}])
		q, q0 := medianOf(p95[key{"on", load}]), medianOf(p95[key{"off", load}])
		t.Logf("TP304 %s: ping median on %v, off %v; p95 on %v, off %v", load, m, m0, q, q0)
		if load == "50 Mbit/s" {
			for _, arm := range []string{"on", "off"} {
				if busy, idle := medianOf(p50[key{arm, load}]), medianOf(p50[key{arm, "idle"}]); busy == 0 || busy > idle {
					t.Errorf("coalesce %s: ping median %v beside the transfer, want no more than its idle link's %v", arm, busy, idle)
				}
			}
		}
		if !strings.HasSuffix(load, "CPUs awake") {
			continue
		}
		if m0 == 0 || m > m0+max(200*time.Microsecond, m0/10) || q > q0+q0/4 {
			t.Errorf("%s: coalescing's ping median %v and p95 %v, want near %v and %v", load, m, q, m0, q0)
		}
	}
}

// TestCoalescingOnASlowLink: under a saturating upload at 2 and 5 Mbit/s
// with a 100 ms round trip, coalescing adds at most 10 % to the median
// round trip. Once the rate is measured, no record holds more than the
// cap: one full packet at 2 Mbit/s, two at 5. The link's own round trips
// and its control frames are logged.
func TestCoalescingOnASlowLink(t *testing.T) {
	runs := coalesceRuns(t)
	k := newSendQueueLab(t, "")
	relay, dev := k.server.IPv4(lab.NetRelay), k.dev.IPv4(lab.NetDevices)
	for _, cell := range []struct {
		rate float64
		most int // a record's size
	}{{2, 1 * 1452}, {5, 1452 + 1430}} {
		got := map[string][]time.Duration{}
		abba(runs, []string{"on", "off"}, func(arm string) {
			c := k.router.Capture(t, "ip and tcp port 443")
			done := make(chan struct{})
			var rtts, mins []string
			go func() {
				defer close(done)
				for range 40 {
					time.Sleep(time.Second)
					if l, err := activeLinkOf(k.dev); err == nil {
						rtts, mins = append(rtts, l.RTT), append(mins, l.MinRTT)
					}
				}
			}()
			r := k.run(sendQueueSpec{rate: cell.rate, rtt: sendQueueRTT, coalesce: arm, d: 30 * time.Second})
			<-done
			sizes := recordSizes(c.Stop(), dev, relay)
			got[arm] = append(got[arm], r.pingMedian)
			t.Logf("TP304 coalesce %s %s", arm, r)
			t.Logf("TP304 coalesce %s at %g Mbit/s: %s, commonest %s; rtt %v, min_rtt %v", arm, cell.rate, sizeSummary(sizes), commonest(sizes, 6), rtts, mins)
			if len(sizes) < 1000 {
				t.Fatalf("coalesce %s at %g Mbit/s: %d records captured, want 1000 or more: the upload didn't load the link", arm, cell.rate, len(sizes))
			}
			if arm == "on" {
				late := sizes[len(sizes)/2:]
				if over := countOver(late, cell.most); over > 0 {
					t.Errorf("at %g Mbit/s %d of the last %d records are over %d bytes, the cap's whole frames: largest %d", cell.rate, over, len(late), cell.most, slices.Max(late))
				}
			}
		})
		on, off := medianOf(got["on"]), medianOf(got["off"])
		t.Logf("TP304 at %g Mbit/s: ping median under load on %v, off %v; runs on %v, off %v", cell.rate, on, off, got["on"], got["off"])
		if off == 0 || on > off+off/10 {
			t.Errorf("at %g Mbit/s coalescing's median round trip is %v against %v, want at most 10 %% more", cell.rate, on, off)
		}
	}
}

// TestCoalescingPageLoads shows how long a person waits for the pages of
// TestOutsideTools through reality with coalescing on and off, on a link
// just used and after 10 s of idle, and beside the downloads a ping.
// Nothing is judged.
func TestCoalescingPageLoads(t *testing.T) {
	runs := coalesceRuns(t)
	arms := []string{"on", "off"}
	labs, sites := map[string]*dpiLab{}, map[string]netip.AddrPort{}
	for _, arm := range arms {
		labs[arm] = newDPILab(t, nil)
		sites[arm] = labs[arm].startServer("/src/lab/maps/reality.yaml", arm)
	}
	type key struct{ link, load, arm string }
	waits, rtts := map[key][]time.Duration{}, map[key][]time.Duration{}
	var cells []key // in the order they ran
	abba(runs, arms, func(arm string) {
		k, site := labs[arm], sites[arm]
		load := func(link, load string) {
			cell := key{link, load, arm}
			if !slices.Contains(cells, cell) {
				cells = append(cells, cell)
			}
			if load == "bulk" {
				beside := k.dev.Start(t, "ping", "-n", "-D", "-i", "0.2", site.Addr().String())
				defer func() { _ = beside.Stop() }()
				page := k.browse(load, site)
				waits[cell] = append(waits[cell], page.waited)
				for _, m := range pingAt.FindAllStringSubmatch(beside.Output(), -1) {
					at, _ := strconv.ParseFloat(m[1], 64)
					ms, _ := strconv.ParseFloat(m[2], 64)
					if got := time.UnixMicro(int64(at * 1e6)); got.After(page.from) && got.Before(page.until) {
						rtts[cell] = append(rtts[cell], time.Duration(ms*float64(time.Millisecond)))
					}
				}
				return
			}
			waits[cell] = append(waits[cell], k.browse(load, site).waited)
		}
		// The idle spells are what is measured, so they are slept.
		k.shape(dpiLink)
		k.startDevice()
		load("20 Mbit/s", "bulk")
		load("20 Mbit/s", "browse")
		time.Sleep(10 * time.Second)
		load("20 Mbit/s, after idle", "browse")
		time.Sleep(10 * time.Second)
		load("20 Mbit/s, after idle", "bulk")
		_ = k.up.Stop()
		k.shape("delay 50ms rate 5mbit loss 0.2% limit 100")
		k.startDevice()
		load("5 Mbit/s", "bulk")
		load("5 Mbit/s", "browse")
		_ = k.up.Stop()
		// Loss spreads the waits above by seconds; without it a small
		// difference shows.
		k.shape("delay 20ms rate 20mbit limit 200")
		k.startDevice()
		load("20 Mbit/s, no loss", "bulk")
		load("20 Mbit/s, no loss", "browse")
		time.Sleep(10 * time.Second)
		load("20 Mbit/s, no loss, after idle", "browse")
		_ = k.up.Stop()
	})
	for _, c := range cells {
		t.Logf("%s, %s, coalesce %s: waited %s; pings beside %s; runs %v", c.load, c.link, c.arm, spread(waits[c]), spread(rtts[c]), waits[c])
	}
}

var pingAt = regexp.MustCompile(`(?m)^\[([0-9.]+)\].* time=([0-9.]+) ms`)

func spread(v []time.Duration) string {
	if len(v) == 0 {
		return "none"
	}
	s := slices.Sorted(slices.Values(v))
	at := func(p int) time.Duration { return s[(len(s)-1)*p/100].Round(time.Millisecond / 10) }
	return fmt.Sprintf("median %v (p10 %v, p25 %v, p75 %v, p90 %v, n %d)", at(50), at(10), at(25), at(75), at(90), len(s))
}

// commonest is the n commonest sizes, most first.
func commonest(sizes []int, n int) string {
	count := map[int]int{}
	for _, s := range sizes {
		count[s]++
	}
	type entry struct{ size, n int }
	var all []entry
	for s, c := range count {
		all = append(all, entry{s, c})
	}
	slices.SortFunc(all, func(a, b entry) int { return cmp.Or(cmp.Compare(b.n, a.n), cmp.Compare(a.size, b.size)) })
	var out []string
	for _, e := range all[:min(n, len(all))] {
		out = append(out, fmt.Sprintf("%d×%d", e.size, e.n))
	}
	return strings.Join(out, " ")
}

// TestCoalescingInterop: device-b on the thinkpol of another checkout
// (THINKPOL_LAB_COALESCE_PEER, from before coalescing), the rest
// coalescing: no device counts a failed read or a malformed frame, the
// relay logs no failed read, no link is lost, and each way of a transfer
// carries, within 10 %, what it does with device-b on this build.
// From device-b that is this build with the option off: the old one writes a
// record per packet, so it can't send as fast as one that coalesces.
func TestCoalescingInterop(t *testing.T) {
	runs := coalesceRuns(t)
	peer := os.Getenv("THINKPOL_LAB_COALESCE_PEER")
	if peer == "" {
		t.Skip("THINKPOL_LAB_COALESCE_PEER names no checkout for device-b's thinkpol")
	}
	dir := t.TempDir()
	if err := lab.BuildTools(t.Context(), peer, dir); err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(filepath.Join(dir, "thinkpol"))
	if err != nil {
		t.Fatal(err)
	}
	k := newCoalesceLab(t)
	k.devB.WriteFile(t, "/opt/peer/thinkpol", bin)
	k.devB.MustExec(t, "chmod", "755", "/opt/peer/thinkpol")
	path := strings.TrimSpace(k.devB.MustExec(t, "printenv", "PATH"))
	down, up := map[string][]float64{}, map[string][]float64{}
	abba(runs, []string{"this", "this, off", "the peer's"}, func(arm string) {
		k.peerArm, k.peerEnv = "on", nil
		switch arm {
		case "this, off":
			k.peerArm = "off"
		case "the peer's":
			k.peerEnv = []string{"PATH=/opt/peer:" + path}
		}
		k.start("on")
		was, relayFrom := linksUpSince(t, k.devA, k.devB), len(k.procs[0].Output())
		to := k.iperf(k.devA, k.devB, k.b4, 20*time.Second)
		from := k.iperf(k.devB, k.devA, k.a4, 20*time.Second)
		down[arm], up[arm] = append(down[arm], to.mbit), append(up[arm], from.mbit)
		rtts := pings(k.devA, k.b4, 4*time.Second)
		l, err := activeLinkOf(k.devB)
		if err != nil {
			t.Fatal(err)
		}
		_, coalesces := l.Diag["records_at_cap"]
		t.Logf("TP304 device-b on %s build: %.0f Mbit/s to it, %.0f from it, ping median %v; its diag %v", arm, to.mbit, from.mbit, medianOf(rtts), l.Diag)
		if coalesces != (arm == "this") || len(rtts) < 18 {
			t.Errorf("device-b on %s build: coalesces %v, %d pings answered", arm, coalesces, len(rtts))
		}
		if now := linksUpSince(t, k.devA, k.devB); now != was {
			t.Errorf("a link was replaced under the transfers: up since %s, then %s", was, now)
		}
		for _, n := range []*lab.Node{k.devA, k.devB} {
			c, err := deviceCounters(n, 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"path.read_failed", "path.malformed"} {
				if v, ok := c[name]; !ok || v != 0 {
					t.Errorf("%s: %s is %d (in its status: %v), want 0", n.Name, name, v, ok)
				}
			}
		}
		for line := range strings.Lines(k.procs[0].Output()[relayFrom:]) {
			if strings.Contains(line, "link read failed") || strings.Contains(line, "link closed") {
				t.Errorf("server-1 under the transfers: %s", line)
			}
		}
	})
	for _, way := range []struct {
		name, like string
		got        map[string][]float64
	}{{"to device-b", "this", down}, {"from device-b", "this, off", up}} {
		ours, theirs := medianOf(way.got[way.like]), medianOf(way.got["the peer's"])
		t.Logf("TP304 %s: %.0f Mbit/s with the peer's build, %.0f with %s; runs: peer's %.0f, this %.0f, this off %.0f",
			way.name, theirs, ours, way.like, way.got["the peer's"], way.got["this"], way.got["this, off"])
		if ours == 0 || math.Abs(theirs-ours) > ours/10 {
			t.Errorf("%s: %.0f Mbit/s with the peer's build, want within 10 %% of %.0f (%s)", way.name, theirs, ours, way.like)
		}
	}
}

// linksUpSince is when each node's neighbors came up.
func linksUpSince(t *testing.T, nodes ...*lab.Node) string {
	t.Helper()
	var out []string
	for _, n := range nodes {
		st, err := readStatus(n, 10*time.Second)
		if err != nil || st.DataPlane == nil {
			t.Fatalf("%s: no data plane in its status: %v", n.Name, err)
		}
		for _, nb := range st.DataPlane.Neighbors {
			out = append(out, n.Name+" "+nb.UpSince.Format(time.TimeOnly))
		}
	}
	return strings.Join(out, ", ")
}
