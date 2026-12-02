package path

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// paceWindow is how long a link's highest send rate and shortest round
// trip are kept (transport.PathView), as BBR keeps its min_rtt: a sample
// counts for paceWindow/2 to paceWindow.
const paceWindow = 10 * time.Second

// pace is what a link measures of its rate and round trip for its
// transport (transport.PathView), from what the writer, the reader and
// liveness already see. No timer or goroutine of its own: the node's
// watcher samples the rate and hands the view over (observe).
type pace struct {
	// The link's lmu guards these. One frame at a time is timed: seq,
	// written at timedAt (0: none timed), until an ack covers it. The
	// write may wait on the transport's own unsent bound; that wait is
	// part of the round trip, as the bound's bytes are.
	timedSeq uint32
	timedAt  int64
	rtt      extremum

	// Only the watcher touches these: the link's bytesOut at its last
	// tick (at).
	bytes uint64
	at    int64
	rate  extremum
}

// extremum keeps the least (or, with max, the greatest) of its samples
// over paceWindow: the best of the current half window and the one
// before, so a sample counts for paceWindow/2 to paceWindow. A window
// starts with a sample: without new samples the last ones stand.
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
	case e.start == 0 || now-e.start >= int64(paceWindow):
		e.cur, e.prev, e.start = v, v, now
	case now-e.start >= int64(paceWindow/2):
		e.prev, e.cur, e.start = e.cur, v, now
	case e.better(v, e.cur):
		e.cur = v
	}
}

// value is the best sample in the window; 0 before any.
func (e *extremum) value() int64 {
	if e.better(e.prev, e.cur) {
		return e.prev
	}
	return e.cur
}

// timeLocked starts timing seq, which the transport took in a write
// begun at now, unless a frame is timed already.
func (p *pace) timeLocked(seq uint32, now int64) {
	if p.timedAt == 0 {
		p.timedSeq, p.timedAt = seq, now
	}
}

// ackedLocked takes an ack read at now, valid for a link whose newest seq
// written is latest: one that covers the timed frame is a round trip.
func (p *pace) ackedLocked(ack, latest uint32, now int64) {
	if p.timedAt == 0 || int32(ack-p.timedSeq) < 0 || int32(ack-latest) > 0 {
		return
	}
	p.rtt.add(max(now-p.timedAt, 1), now)
	p.timedAt = 0
}

// sampleRate takes the link's bytesOut at now, from the watcher: the rate
// since its last tick is a sample.
func (p *pace) sampleRate(out uint64, now int64) {
	if p.at != 0 && now > p.at && out >= p.bytes {
		p.rate.add(int64(float64(out-p.bytes)*float64(time.Second)/float64(now-p.at)), now)
	}
	p.bytes, p.at = out, now
}

// observe samples the link's rate and hands its transport the view, if
// the transport takes one (transport.PathObserver). Only the watcher calls
// it.
func (l *link) observe(now int64) {
	po, ok := l.tl.(transport.PathObserver)
	if !ok || l.closed() {
		return
	}
	l.pace.sampleRate(l.bytesOut.Load(), now)
	l.lmu.Lock()
	minRTT := l.pace.rtt.value()
	l.lmu.Unlock()
	po.ObservePath(transport.PathView{SendRate: uint64(max(l.pace.rate.value(), 0)), MinRTT: time.Duration(minRTT)})
}
