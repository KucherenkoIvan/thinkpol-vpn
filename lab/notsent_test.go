//go:build lab

package lab_test

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// TestNotSentLowatFollowsTheRate: under an upload at 100 Mbit/s and sendQueueRTT the
// product's unsent bound leaves its 16 KiB floor, too little there, and doesn't run
// away; and it bounds only what isn't sent yet, so the send buffer isn't what limits
// the outer TCP. Goodput isn't judged: it is the machine's. On a loaded one single
// uploads got 25–74 Mbit/s with the bound and without it alike, their sockets with
// nothing unsent; the bound follows what the link gets, and leaves the floor from
// 8 Mbit/s. The kernel counts as limited by the send buffer up to an eighth of an
// upload with its own bound, and nearly all of one whose buffer is capped.
// THINKPOL_LAB_TP305_LOWAT, if set, is the bound instead (16384 fails the first
// check), and THINKPOL_LAB_TP305_BOUNDED_WMEM caps the send buffer at that many bytes
// (65536 fails both).
func TestNotSentLowatFollowsTheRate(t *testing.T) {
	t.Parallel()
	const (
		floor = 16 << 10
		// A third of 100 Mbit/s times the path with its queue full, 0.8 MB,
		// is the most the rule rests at; the rule's own ceiling is 4 MiB.
		most = 1 << 20
	)
	k := newSendQueueLab(t, "")
	c := k.run(sendQueueSpec{rate: 100, rtt: sendQueueRTT, lowat: os.Getenv("THINKPOL_LAB_TP305_LOWAT"), wmem: os.Getenv("THINKPOL_LAB_TP305_BOUNDED_WMEM"), d: 20 * time.Second})
	t.Logf("TP305 %s", c)
	if c.boundLo <= floor || c.boundHi > most {
		t.Errorf("the link's unsent bound over the second half %d–%d B, want over %d and at most %d", c.boundLo, c.boundHi, floor, most)
	}
	if c.sndbuf < 0 || c.sndbuf > 0.5 {
		t.Errorf("the send buffer limited the outer TCP for %.0f%% of the upload, want at most half", 100*c.sndbuf)
	}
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
