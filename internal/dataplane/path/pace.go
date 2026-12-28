package path

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// paceWindow is how long samples are kept (as BBR keeps its min_rtt), in two
// half windows.
const paceWindow = 10 * time.Second

// A watcher tick that comes sooner after the last (a ticker catching up)
// leaves its bytes to the next.
const paceMinInterval = 250 * time.Millisecond

// pace is measured from what the writer, the reader and liveness already see:
// no timer or goroutine of its own.
type pace struct {
	// The link's lmu guards these. One frame at a time is timed, until an ack
	// covers it (timedAt 0: none). The write may wait on the transport's own
	// unsent bound; that wait is part of the round trip, as the bound's bytes
	// are.
	timedSeq uint32
	timedAt  int64
	rtt      extremum

	// Only the watcher touches these. skip: the transport's unsent bound changed
	// since the last rate sample.
	bytes  uint64
	at     int64
	skip   bool
	unsent int
	rate   extremum
}

// extremum keeps the least (or, with max, the greatest) of its samples in two
// half windows. A sample counts for at least paceWindow/2, and over a silence
// as long as the silence lasts, so one late sample never discards a better one
// before it.
type extremum struct {
	max       bool
	cur, prev int64
	start     int64 // node time the current half began; 0 before a sample
}

func (e *extremum) better(a, b int64) bool {
	if e.max {
		return a > b
	}
	return a < b
}

func (e *extremum) add(v, now int64) {
	switch {
	case e.start == 0:
		e.cur, e.prev, e.start = v, v, now
	case now-e.start >= int64(paceWindow/2):
		e.prev, e.cur, e.start = e.cur, v, now
	case e.better(v, e.cur):
		e.cur = v
	}
}

func (e *extremum) value() int64 {
	if e.better(e.prev, e.cur) {
		return e.prev
	}
	return e.cur
}

// timeLocked gives up on a timed frame after r, the top of the answer window
// (Options.Response.Max): its ack would come too late to count. Not R itself:
// R follows the probes' round trips, which a busy link doesn't send, so it
// would keep a path that grew longer from ever being measured.
func (p *pace) timeLocked(seq uint32, w int64, expects bool, r int64) {
	if expects && (p.timedAt == 0 || w-p.timedAt > r) {
		p.timedSeq, p.timedAt = seq, w
	}
}

// An ack later than r (timeLocked's) is the far end having had nothing to
// write, not the path.
func (p *pace) ackedLocked(ack, latest uint32, now, r int64) {
	if p.timedAt == 0 || int32(ack-p.timedSeq) < 0 || int32(ack-latest) > 0 {
		return
	}
	if rtt := now - p.timedAt; rtt <= r {
		p.rtt.add(max(rtt, 1), now)
	}
	p.timedAt = 0
}

// The far end replies to a probe at once, so every one counts.
func (p *pace) probedLocked(rtt, now int64) {
	p.rtt.add(max(rtt, 1), now)
}

// An interval in which the unsent bound changed gives no sample: the socket
// took up or held back the difference, which isn't the link's rate.
func (p *pace) sampleRate(out uint64, now int64) {
	if p.at != 0 && now-p.at < int64(paceMinInterval) {
		return
	}
	if p.at != 0 && !p.skip && out >= p.bytes {
		p.rate.add(int64(float64(out-p.bytes)*float64(time.Second)/float64(now-p.at)), now)
	}
	p.bytes, p.at, p.skip = out, now, false
}

func (p *pace) bound(unsent int) {
	if unsent != p.unsent {
		p.unsent, p.skip = unsent, true
	}
}

func (p *pace) view(minRTT int64) transport.PathView {
	return transport.PathView{SendRate: uint64(max(p.rate.value(), 0)), CurrentRate: uint64(max(p.rate.cur, 0)), MinRTT: time.Duration(minRTT)}
}

// Only the watcher calls observe.
func (l *link) observe() {
	po, ok := l.tl.(transport.PathObserver)
	if !ok || l.closed() {
		return
	}
	now := l.node.now()
	l.pace.sampleRate(l.bytesOut.Load(), now)
	l.lmu.Lock()
	minRTT := l.pace.rtt.value()
	l.lmu.Unlock()
	unsent, err := po.ObservePath(l.pace.view(minRTT))
	l.pace.bound(unsent)
	if err != nil {
		l.node.counters.unsentBoundRefused.Add(1)
		l.node.opts.Log.Warn("a link's socket refused its unsent bound: the link keeps the bound it had", append(l.logAttrs(now), "unsent_bound", unsent, "err", redact.Error(err))...)
	}
}
