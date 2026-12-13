package transport_test

import (
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// lossFeed feeds a LossWindows readings of a connection that sent and
// resent what windows of its add.
type lossFeed struct {
	w   *transport.LossWindows
	s   transport.Resends
	now time.Time
}

// add sends sent bytes, share of them resent, over d, and reads.
func (f *lossFeed) add(sent uint64, share float64, d time.Duration) transport.Report {
	f.s.Sent += sent
	f.s.Resent += uint64(float64(sent) * share)
	f.now = f.now.Add(d)
	f.w.Add(f.s, f.now)
	return f.w.Report()
}

// Two judged windows in a row at or over the threshold make a link
// degraded for loss; a window under it makes it healthy again. A reading
// short of a window judges nothing.
func TestLossWindowsDegradeOnTwoLossyWindowsInARow(t *testing.T) {
	degraded := transport.Report{Health: transport.Degraded, Reason: transport.ReasonLoss}
	f := &lossFeed{w: &transport.LossWindows{Window: 1000}, now: time.Unix(1_000_000, 0)}
	f.add(0, 0, 0) // the first reading starts the first window
	for i, c := range []struct {
		sent  uint64
		share float64
		want  transport.Report
	}{
		{1000, 0.06, transport.Report{}},
		{999, 0.06, transport.Report{}}, // short of a window: not judged
		{1, 0, degraded},                // completes the second, at 5.9 %
		{1000, 0.05, degraded},
		{1000, 0.039, transport.Report{}},
		{1000, 0.04, transport.Report{}}, // at the threshold: lossy, one in a row
		{2000, 0.04, degraded},
	} {
		if got := f.add(c.sent, c.share, time.Second); got != c.want {
			t.Fatalf("reading %d (%d bytes, %v resent): %v, want %v", i, c.sent, c.share, got, c.want)
		}
	}
	if share, ok := f.w.Share(); !ok || share != 0.04 {
		t.Fatalf("latest share %v (%t), want 0.04", share, ok)
	}
	if got := degraded.String(); got != "degraded: loss" {
		t.Fatalf("report %q, want %q", got, "degraded: loss")
	}
	if got := (transport.Report{}).String(); got != "healthy" {
		t.Fatalf("report %q, want healthy", got)
	}
}

// A window older than its age when it completes, and counters that went
// back (another connection), start a new window unjudged: the lossy run
// goes on from where it was, and the verdict stands until a window is
// judged.
func TestLossWindowsStartOverOnAStaleWindowOrCountersThatWentBack(t *testing.T) {
	f := &lossFeed{w: &transport.LossWindows{Window: 1000, Age: time.Minute}, now: time.Unix(1_000_000, 0)}
	f.add(0, 0, 0)
	f.add(1000, 0.1, time.Second)
	if got := f.add(1000, 0.1, time.Minute+time.Second); got.Health != transport.Healthy {
		t.Fatalf("a stale window judged: %v", got)
	}
	if got := f.add(1000, 0.1, time.Minute); got.Health != transport.Degraded {
		t.Fatalf("the second lossy window, within its age: %v, want degraded", got)
	}
	f.s = transport.Resends{Sent: 10, Resent: 0} // a fresh connection's counters
	if got := f.add(0, 0, time.Second); got.Health != transport.Degraded {
		t.Fatalf("counters that went back judged as a window: %v", got)
	}
	if share, _ := f.w.Share(); share != 0.1 {
		t.Fatalf("latest share %v after counters that went back, want the last window's 0.1", share)
	}
	if got := f.add(1000, 0, time.Second); got.Health != transport.Healthy {
		t.Fatalf("a clean window after the fresh start: %v, want healthy", got)
	}
}

// Zero fields take the defaults: windows of 512 KiB, two lossy ones in a
// row at 4 % or more.
func TestLossWindowsDefaults(t *testing.T) {
	f := &lossFeed{w: &transport.LossWindows{}, now: time.Unix(1_000_000, 0)}
	f.add(0, 0, 0)
	if _, ok := f.w.Share(); ok {
		t.Fatal("a share before any window")
	}
	const window = 512 << 10
	f.add(window-1, 0.05, time.Second)
	if _, ok := f.w.Share(); ok {
		t.Fatal("a window judged short of 512 KiB")
	}
	f.add(1, 0, time.Second)
	if got := f.add(window, 0.05, time.Second); got.Health != transport.Degraded {
		t.Fatalf("two windows at 5 %%: %v, want degraded", got)
	}
	if got := f.add(window, 0.039, time.Second); got.Health != transport.Healthy {
		t.Fatalf("a window at 3.9 %%: %v, want healthy", got)
	}
}
