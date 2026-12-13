package transport

import (
	"strconv"
	"sync"
	"time"
)

// Health is a transport's verdict on one of its links (Link.Health). The
// path layer acts on it alone, never on the numbers behind it
// (docs/design/link-health.md).
type Health uint8

const (
	// Healthy is the zero value: nothing the transport sees is wrong.
	Healthy Health = iota
	// Degraded: the link works, worse than a fresh one may.
	Degraded
	// Down: the link no longer carries; the path layer closes it.
	Down
)

func (h Health) String() string {
	switch h {
	case Healthy:
		return "healthy"
	case Degraded:
		return "degraded"
	case Down:
		return "down"
	}
	return "health(" + strconv.Itoa(int(h)) + ")"
}

// Report is a link's health and, unless healthy, a short reason
// (ReasonLoss).
type Report struct {
	Health Health
	Reason string
}

// String is the report as the status shows it: "healthy", "degraded: loss".
func (r Report) String() string {
	if r.Reason == "" {
		return r.Health.String()
	}
	return r.Health.String() + ": " + r.Reason
}

// ReasonLoss: the link's outer connection keeps resending (LossWindows).
const ReasonLoss = "loss"

// The loss rule's numbers (LossWindows' defaults): a window is
// DefaultLossWindow bytes sent within DefaultLossWindowAge, and
// DefaultLossRun windows in a row at or over DefaultLossThreshold make a
// link degraded.
const (
	DefaultLossThreshold = 0.04
	DefaultLossWindow    = 512 << 10
	DefaultLossWindowAge = time.Minute
	DefaultLossRun       = 2
)

// LossWindows is a stream link's loss rule, its absolute part
// (docs/design/link-health.md, "The built-in transports' reports"): it
// cuts the outer connection's send counters, as read (Add), into windows
// of at least Window bytes sent and judges each by its resent share. Run
// windows in a row at or over Threshold make the link Degraded with
// ReasonLoss; a window under it makes it Healthy again. A window older
// than Age when it completes, or counters that went back (another
// connection), start a new window unjudged, so a verdict rests on recent
// traffic. Zero fields take the defaults. It is safe for concurrent use.
type LossWindows struct {
	Threshold float64
	Window    uint64
	Age       time.Duration
	Run       int

	mu     sync.Mutex
	base   Resends
	baseAt time.Time // zero before the first reading
	lossy  int       // judged windows in a row at or over the threshold
	share  float64   // the latest judged window's
	judged bool
}

// Add takes a reading of the counters at now and judges the window it
// completes, if it does.
func (w *LossWindows) Add(s Resends, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.baseAt.IsZero() || s.Sent < w.base.Sent || s.Resent < w.base.Resent || now.Sub(w.baseAt) > w.age() {
		w.base, w.baseAt = s, now
		return
	}
	sent := s.Sent - w.base.Sent
	if sent < w.window() {
		return
	}
	w.share, w.judged = float64(s.Resent-w.base.Resent)/float64(sent), true
	w.base, w.baseAt = s, now
	if w.share >= w.threshold() {
		w.lossy++
	} else {
		w.lossy = 0
	}
}

// Report is the verdict on the windows judged so far.
func (w *LossWindows) Report() Report {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lossy >= w.run() {
		return Report{Health: Degraded, Reason: ReasonLoss}
	}
	return Report{}
}

// Share is the latest judged window's resent share; false before one.
func (w *LossWindows) Share() (float64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.share, w.judged
}

// FormatShare is a resent share as a link's Diag shows it
// (`resent_share`): a fraction, to the millionth.
func FormatShare(share float64) string { return strconv.FormatFloat(share, 'f', 6, 64) }

func (w *LossWindows) threshold() float64 {
	if w.Threshold > 0 {
		return w.Threshold
	}
	return DefaultLossThreshold
}

func (w *LossWindows) window() uint64 {
	if w.Window > 0 {
		return w.Window
	}
	return DefaultLossWindow
}

func (w *LossWindows) age() time.Duration {
	if w.Age > 0 {
		return w.Age
	}
	return DefaultLossWindowAge
}

func (w *LossWindows) run() int {
	if w.Run > 0 {
		return w.Run
	}
	return DefaultLossRun
}
