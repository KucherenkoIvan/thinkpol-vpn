//go:build lab

package lab_test

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// notsentRTT bounds the overlay's median round trip under a saturating
// TCP upload at 2 Mbit/s and sendQueueRTT with the kernel's default
// buffers and the product's unsent bound. Measured (TP-305's Notes):
// NOTSENT_RTT_MEASURED; with the kernel's own bound (-notsent-lowat 0,
// master's socket) 0.7–0.8 s (TP-302: 720 ms).
const notsentRTT = 400 * time.Millisecond

// notsentHandshakeLate bounds how long after falling due each handshake
// completes in that cell: WireGuard's retry at the lab's timer scale is
// 0.5 s, past which a handshake answered late is answered too late.
// Measured: NOTSENT_LATE_MEASURED; with the kernel's own bound about 7 s.
const notsentHandshakeLate = 500 * time.Millisecond

// notsentGoodputShare is the least share of the kernel's own bound's
// median goodput the product's unsent bound keeps at 100 Mbit/s and
// sendQueueRTT, over notsentGoodputRuns runs of each, interleaved.
// Measured: NOTSENT_GOODPUT_MEASURED.
const (
	notsentGoodputShare = 0.9
	notsentGoodputRuns  = 3
)

// TestNotSentLowatUnderSaturation (TP-305) is TP-302's saturated upload
// with what the product runs: the kernel's default buffers and the
// product's unsent bound on the outer TCP. Packets queued behind the
// upload wait in the link's queue, where its WireGuard control lane and
// CoDel act, not in the kernel's: WireGuard's handshakes complete on time
// (notsentHandshakeLate) and the pings' median round trip stays under
// notsentRTT. THINKPOL_LAB_TP305_LOWAT, if set, is given to
// -notsent-lowat instead: 0, the kernel's own bound, fails both.
func TestNotSentLowatUnderSaturation(t *testing.T) {
	t.Parallel()
	k := newSendQueueLab(t, "")
	c := k.run(sendQueueSpec{rate: 2, rtt: sendQueueRTT, lowat: os.Getenv("THINKPOL_LAB_TP305_LOWAT"), d: 30 * time.Second})
	t.Logf("TP305 %s", c)
	if c.handshakes < 2 {
		t.Errorf("%d WireGuard handshakes completed in %v of saturation, want 2 or more (a rekey every %v)", c.handshakes, c.dur, rekeyAfter())
	}
	if c.hsExtra > notsentHandshakeLate {
		t.Errorf("a handshake completed %v after it fell due, want within %v", c.hsExtra, notsentHandshakeLate)
	}
	if c.pingMedian <= 0 || c.pingMedian > notsentRTT {
		t.Errorf("median overlay round trip under load %v, want at most %v", c.pingMedian, notsentRTT)
	}
}

// TestNotSentLowatKeepsThroughput (TP-305): at 100 Mbit/s and
// sendQueueRTT, the product's unsent bound keeps at least
// notsentGoodputShare of the goodput the kernel's own bound (-notsent-lowat
// 0, master's socket) gets, each the median of notsentGoodputRuns
// uploads, the two interleaved. THINKPOL_LAB_TP305_LOWAT, if set, is the
// bound measured instead of the product's.
func TestNotSentLowatKeepsThroughput(t *testing.T) {
	lab.LongTest(t)
	t.Parallel()
	k := newSendQueueLab(t, "")
	lowat := os.Getenv("THINKPOL_LAB_TP305_LOWAT")
	var bounded, kernel []float64
	for range notsentGoodputRuns {
		b := k.run(sendQueueSpec{rate: 100, rtt: sendQueueRTT, lowat: lowat, d: 20 * time.Second})
		t.Logf("TP305 %s", b)
		o := k.run(sendQueueSpec{rate: 100, rtt: sendQueueRTT, lowat: "0", d: 20 * time.Second})
		t.Logf("TP305 %s", o)
		bounded, kernel = append(bounded, b.goodput), append(kernel, o.goodput)
	}
	mb, mk := median(bounded), median(kernel)
	t.Logf("TP305 goodput at 100 Mbit/s: bounded %v (median %.2f), the kernel's own bound %v (median %.2f)", bounded, mb, kernel, mk)
	if mk <= 0 || mb < notsentGoodputShare*mk {
		t.Errorf("median goodput %.2f Mbit/s with the unsent bound, %.2f without: want at least %.0f%%", mb, mk, 100*notsentGoodputShare)
	}
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

// TestNotSentLowatSweep measures, with THINKPOL_LAB_TP305_SWEEP=1, the
// outer TCP's unsent bound (TP-305) on the send queue's lab, the kernel's
// default buffers: every cell of THINKPOL_LAB_TP305_CELLS (rate in Mbit/s
// @ round trip, default 2@100ms,20@100ms,100@100ms,1000@1ms) with every
// bound of THINKPOL_LAB_TP305_LOWATS (bytes given to -notsent-lowat, 0
// the kernel's default; "default" the product's; default
// 0,8192,16384,32768,131072), THINKPOL_LAB_TP305_RUNS times each (default
// 1), the upload THINKPOL_LAB_TP305_FOR long (default 25s): the table to
// the log, nothing judged.
func TestNotSentLowatSweep(t *testing.T) {
	if os.Getenv("THINKPOL_LAB_TP305_SWEEP") == "" {
		t.Skip("a measurement: THINKPOL_LAB_TP305_SWEEP=1 runs it")
	}
	t.Parallel()
	type cell struct {
		rate float64
		rtt  time.Duration
	}
	cells := []cell{{2, 100 * time.Millisecond}, {20, 100 * time.Millisecond}, {100, 100 * time.Millisecond}, {1000, time.Millisecond}}
	if s := os.Getenv("THINKPOL_LAB_TP305_CELLS"); s != "" {
		cells = nil
		for _, f := range strings.Split(s, ",") {
			rate, rtt, ok := strings.Cut(f, "@")
			r, err := strconv.ParseFloat(rate, 64)
			if err != nil || !ok {
				t.Fatalf("cell %q: want rate@rtt", f)
			}
			d, err := time.ParseDuration(rtt)
			if err != nil {
				t.Fatalf("cell %q: %v", f, err)
			}
			cells = append(cells, cell{r, d})
		}
	}
	lowats := []string{"0", "8192", "16384", "32768", "131072"}
	if s := os.Getenv("THINKPOL_LAB_TP305_LOWATS"); s != "" {
		lowats = strings.Split(s, ",")
	}
	runs := 1
	if n, err := strconv.Atoi(os.Getenv("THINKPOL_LAB_TP305_RUNS")); err == nil && n > 0 {
		runs = n
	}
	d := 25 * time.Second
	if v, err := time.ParseDuration(os.Getenv("THINKPOL_LAB_TP305_FOR")); err == nil && v > 0 {
		d = v
	}
	k := newSendQueueLab(t, "")
	var table []string
	for _, c := range cells {
		for run := 0; run < runs; run++ {
			// The bounds interleaved within a run, so a slow stretch of
			// the machine falls on all of them.
			for _, lw := range lowats {
				if lw == "default" {
					lw = ""
				}
				m := k.run(sendQueueSpec{rate: c.rate, rtt: c.rtt, lowat: lw, d: d})
				t.Logf("TP305 %s", m)
				table = append(table, m.String())
			}
		}
	}
	t.Logf("TP305 table:\n%s", strings.Join(table, "\n"))
}
