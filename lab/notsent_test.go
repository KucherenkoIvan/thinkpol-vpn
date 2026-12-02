//go:build lab

package lab_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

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
