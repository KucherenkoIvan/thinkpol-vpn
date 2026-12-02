package path

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// paceWindow is how long a link's highest send rate and shortest round
// trip are kept (transport.PathView), as BBR keeps its min_rtt: two half
// windows, the current one and the one before.
const paceWindow = 10 * time.Second

// paceMinInterval is the shortest interval a rate sample is taken over: a
// watcher tick that comes sooner after the last (a ticker catching up)
// leaves its bytes to the next.
const paceMinInterval = 250 * time.Millisecond

// pace is what a link measures of its rate and round trip for its
// transport (transport.PathView), from what the writer, the reader and
// liveness already see. No timer or goroutine of its own: the node's
// watcher samples the rate and hands the view over (observe).
type pace struct {
	// The link's lmu guards these. One frame at a time is timed: seq,
	// begun to be written at timedAt (0: none timed), until an ack covers
	// it. The write may wait on the transport's own unsent bound; that
	// wait is part of the round trip, as the bound's bytes are.
	timedSeq uint32
	timedAt  int64
	rtt      extremum

	// Only the watcher touches these: the link's bytesOut at its last
	// rate sample (at), whether the transport's unsent bound changed since
	// (skip), and that bound as the transport last returned it.
	bytes  uint64
	at     int64
	skip   bool
	unsent int
	rate   extremum
}

// extremum keeps the least (or, with max, the greatest) of its samples in
// two half windows of paceWindow: the current one, which a sample opens
// once the current one is paceWindow/2 old, and the one before. A sample
// counts until the second half window after its own opens: at least
// paceWindow/2, and over a silence as long as the silence lasts, so one
// late sample never discards a better one before it.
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

// value is the best sample in the window; 0 before any.
func (e *extremum) value() int64 {
	if e.better(e.prev, e.cur) {
		return e.prev
	}
	return e.cur
}

// timeLocked starts timing seq, a frame whose write began at w, if it
// expects an answer (liveness's rule) and no frame is timed, or the timed
// one has waited past r, the top of the answer window
// (Options.Response.Max): its ack would come too late to count. Not R
// itself: R follows the probes' round trips, which a busy link doesn't
// send, so it would keep a path that grew longer from ever being
// measured.
func (p *pace) timeLocked(seq uint32, w int64, expects bool, r int64) {
	if expects && (p.timedAt == 0 || w-p.timedAt > r) {
		p.timedSeq, p.timedAt = seq, w
	}
}

// ackedLocked takes an ack read at now, valid for a link whose newest seq
// written is latest. One that covers the timed frame is a round trip if it
// came within r (timeLocked's): a later one is the far end having had
// nothing to write, not the path.
func (p *pace) ackedLocked(ack, latest uint32, now, r int64) {
	if p.timedAt == 0 || int32(ack-p.timedSeq) < 0 || int32(ack-latest) > 0 {
		return
	}
	if rtt := now - p.timedAt; rtt <= r {
		p.rtt.add(max(rtt, 1), now)
	}
	p.timedAt = 0
}

// probedLocked takes a probe's round trip, read at now: the far end
// replies at once, so every one counts.
func (p *pace) probedLocked(rtt, now int64) {
	p.rtt.add(max(rtt, 1), now)
}

// sampleRate takes the link's bytesOut, read at now: the rate since the
// last sample is a sample, unless the transport's unsent bound changed in
// that interval (the socket took up or held back the difference, which
// isn't the link's rate). An interval shorter than paceMinInterval is
// left to grow into the next.
func (p *pace) sampleRate(out uint64, now int64) {
	if p.at != 0 && now-p.at < int64(paceMinInterval) {
		return
	}
	if p.at != 0 && !p.skip && out >= p.bytes {
		p.rate.add(int64(float64(out-p.bytes)*float64(time.Second)/float64(now-p.at)), now)
	}
	p.bytes, p.at, p.skip = out, now, false
}

// bound takes the unsent bound the transport returned: a change skips the
// rate sample over the interval it falls in.
func (p *pace) bound(unsent int) {
	if unsent != p.unsent {
		p.unsent, p.skip = unsent, true
	}
}

// view is the link's view for its transport.
func (p *pace) view(minRTT int64) transport.PathView {
	return transport.PathView{SendRate: uint64(max(p.rate.value(), 0)), MinRTT: time.Duration(minRTT)}
}

// observe samples the link's rate and hands its transport the view, if
// the transport takes one (transport.PathObserver); the clock is read with
// the link's bytesOut. A refused bound is counted and logged. Only the
// watcher calls it.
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
	l.unsent.Store(int64(unsent))
	if err != nil {
		l.node.counters.unsentBoundRefused.Add(1)
		l.node.opts.Log.Warn("link's socket refused the unsent bound path's view asked for: the link keeps the bound it had", append(l.logAttrs(now), "unsent_bound", unsent, "err", err)...)
	}
}
