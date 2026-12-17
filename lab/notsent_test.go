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
// buffers and the product's unsent bound. Measured (TP-305's Notes, 3
// runs each): 243–267 ms with auto (which stays at its 16 KiB floor
// there), 236–253 ms with a fixed 16 KiB; with the kernel's own bound
// (unsent_limit_bytes 0, master's socket) 718–764 ms (TP-302: 720 ms).
const notsentRTT = 400 * time.Millisecond

// notsentHandshakeLate bounds how long after falling due each handshake
// completes in that cell: two of WireGuard's retries at the lab's timer
// scale (0.5 s each). Measured: 0.27–0.28 s with auto, 0.27–0.50 s with a
// fixed 16 KiB, where the kernel's own bound has every retry answered too
// late and the handshake completes 6.8–7.2 s late, once the session
// expired.
const notsentHandshakeLate = time.Second

// notsentGoodputShare is the least share of the kernel's own bound's
// median goodput the product's unsent bound keeps at 100 Mbit/s and
// sendQueueRTT, each the median of notsentGoodputRuns runs in ABBA order.
// In TP-305's balanced labs the two medians were within 1 % (77.8 against
// 78.4 Mbit/s, 16 runs each), single runs of either arm spread over 61–82,
// and a fixed order cost the arm that ran first 6–8 %: the bar sits past
// that spread, a guard against a bound that caps the rate (a capped send
// buffer: 1.9 against 74.7), not a measure of a few percent.
const (
	notsentGoodputShare = 0.85
	notsentGoodputRuns  = 6
)

// notsentBoundAt100Lo and notsentBoundAt100Hi are where the product's
// unsent bound must stay over the second half of every upload at
// 100 Mbit/s and sendQueueRTT. A quarter of the product there is about
// 300 KiB, and TP-305's labs read 245–297 KB. Below 128 KiB the bound's
// refill margin shrinks toward the 16 KiB that cost a tenth of the median
// goodput. A one-way upload may legally rest anywhere up to 0.6 × rate ×
// round trip (750 KB); the 640 KiB ceiling is a guard picked above the
// measured 236–391 KB, so a bound growing by its own bytes trips it.
const (
	notsentBoundAt100Lo = 128 << 10
	notsentBoundAt100Hi = 640 << 10
)

// TestNotSentLowatUnderSaturation (TP-305) is TP-302's saturated upload
// with what the product runs: the kernel's default buffers and the
// product's unsent bound on the outer TCP. Packets queued behind the
// upload wait in the link's queue, where its WireGuard control lane and
// CoDel act, not in the kernel's: WireGuard's handshakes complete on time
// (notsentHandshakeLate) and the pings' median round trip stays under
// notsentRTT. THINKPOL_LAB_TP305_LOWAT, if set, is given to
// unsent_limit_bytes instead: 0, the kernel's own bound, fails both.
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
// sendQueueRTT the product's unsent bound adapts to between
// notsentBoundAt100Lo and notsentBoundAt100Hi over the second half of
// every run (device-a's link reports it in its status), and keeps at
// least notsentGoodputShare of the goodput the kernel's own bound
// (unsent_limit_bytes 0, master's socket) gets, each the median of
// notsentGoodputRuns uploads, the arms in ABBA order so that neither runs
// first more often. THINKPOL_LAB_TP305_LOWAT, if set, is the bound measured
// instead of the product's: 16384, a fixed 16 KiB, fails the first check;
// the goodput check alone doesn't tell it from the kernel's own bound.
// THINKPOL_LAB_TP305_BOUNDED_WMEM caps the bounded uploads' send buffer at
// that many bytes, which, unlike the unsent bound, caps the bytes in
// flight too (TP-302's stand-in): it fails the second.
func TestNotSentLowatKeepsThroughput(t *testing.T) {
	lab.LongTest(t)
	t.Parallel()
	k := newSendQueueLab(t, "")
	lowat := os.Getenv("THINKPOL_LAB_TP305_LOWAT")
	var bounded, kernel []float64
	var bounds [][2]int
	runBounded := func() {
		b := k.run(sendQueueSpec{rate: 100, rtt: sendQueueRTT, lowat: lowat, wmem: os.Getenv("THINKPOL_LAB_TP305_BOUNDED_WMEM"), d: 20 * time.Second})
		t.Logf("TP305 %s", b)
		bounded, bounds = append(bounded, b.goodput), append(bounds, [2]int{b.boundLo, b.boundHi})
	}
	runKernel := func() {
		o := k.run(sendQueueSpec{rate: 100, rtt: sendQueueRTT, lowat: "0", d: 20 * time.Second})
		t.Logf("TP305 %s", o)
		kernel = append(kernel, o.goodput)
	}
	for i := range notsentGoodputRuns {
		if i%2 == 0 {
			runBounded()
			runKernel()
		} else {
			runKernel()
			runBounded()
		}
	}
	mb, mk := median(bounded), median(kernel)
	t.Logf("TP305 goodput at 100 Mbit/s: bounded %v (median %.2f, bounds %v), the kernel's own bound %v (median %.2f)", bounded, mb, bounds, kernel, mk)
	for i, b := range bounds {
		if b[0] < notsentBoundAt100Lo || b[1] > notsentBoundAt100Hi {
			t.Errorf("bounded run %d: the link's unsent bound over the second half %d–%d B, want within %d–%d", i+1, b[0], b[1], notsentBoundAt100Lo, notsentBoundAt100Hi)
		}
	}
	if mk <= 0 || mb < notsentGoodputShare*mk {
		t.Errorf("median goodput %.2f Mbit/s with the unsent bound, %.2f without: want at least %.0f%%", mb, mk, 100*notsentGoodputShare)
	}
}

// median is the middle of vs (the upper one of an even count).
func median(vs []float64) float64 {
	s := slices.Clone(vs)
	slices.Sort(s)
	return s[len(s)/2]
}

// TestNotSentLowatSweep measures, with THINKPOL_LAB_TP305_SWEEP=1, the
// outer TCP's unsent bound (TP-305) on the send queue's lab, the kernel's
// default buffers: every cell of THINKPOL_LAB_TP305_CELLS (rate in Mbit/s
// @ round trip, default 2@100ms,20@100ms,100@100ms,1000@1ms) with every
// bound of THINKPOL_LAB_TP305_LOWATS (bytes given to unsent_limit_bytes, 0
// the kernel's default; "default" the product's; default
// 0,8192,16384,32768,131072), THINKPOL_LAB_TP305_RUNS times each (default
// 1), the upload THINKPOL_LAB_TP305_FOR long (default 25s), a download
// instead with THINKPOL_LAB_TP305_DOWN=1 (the bounds then server-1's),
// every other run's bounds in reverse order with
// THINKPOL_LAB_TP305_ORDER=abba: the table to the log, nothing judged.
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
	down, abba := os.Getenv("THINKPOL_LAB_TP305_DOWN") != "", os.Getenv("THINKPOL_LAB_TP305_ORDER") == "abba"
	k := newSendQueueLab(t, "")
	var table []string
	for _, c := range cells {
		for run := 0; run < runs; run++ {
			// The bounds interleaved within a run, so a slow stretch of
			// the machine falls on all of them.
			order := slices.Clone(lowats)
			if abba && run%2 == 1 {
				slices.Reverse(order)
			}
			for _, lw := range order {
				if lw == "default" {
					lw = ""
				}
				m := k.run(sendQueueSpec{rate: c.rate, rtt: c.rtt, lowat: lw, down: down, d: d})
				t.Logf("TP305 %s", m)
				table = append(table, m.String())
			}
		}
	}
	t.Logf("TP305 table:\n%s", strings.Join(table, "\n"))
}
