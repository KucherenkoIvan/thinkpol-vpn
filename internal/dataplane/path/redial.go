package path

import (
	"context"
	"math"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// A dialed link whose outer connection keeps losing packets moves to a
// fresh connection to the same endpoint (the package doc, "Loss"): hold
// reads the held link's resend counters while it carries traffic, and
// once its resent share stays over the threshold, redialLossy dials a
// candidate, moves the traffic to it make before break, and keeps it only
// if it resends measurably less; otherwise the old link takes the traffic
// back. Liveness closes a silent link; loss only replaces a working one.

// DefaultLossRedialGap is the wait after a loss-driven redial
// (Options.LossRedialGap).
const DefaultLossRedialGap = 2 * time.Minute

// lossTuning is the loss rule's numbers (docs/design/path-liveness.md,
// "Loss"); the zero value means the defaults, and tests shorten them.
type lossTuning struct {
	// threshold is the resent share that makes a window lossy.
	threshold float64
	// window is the bytes a judged window must send, and windowAge how
	// long it may take: an older window starts over, so a judgment rests
	// on recent traffic.
	window    uint64
	windowAge time.Duration
	// windows is how many judged windows in a row must be lossy.
	windows int
	// sample is how often a link carrying traffic is read.
	sample time.Duration
	// trial is the longest a candidate carries the traffic before it is
	// judged; one that sent less than a window by then is kept.
	trial time.Duration
	// gap is the wait after a try, doubled for each try in a row whose
	// candidate was no better; after uniform such tries the wait is
	// uniformWait. Every wait is spread by jitter.
	gap         time.Duration
	uniform     int
	uniformWait time.Duration
	// perHour caps the tries in any hour.
	perHour int
}

func (t lossTuning) withDefaults() lossTuning {
	d := lossTuning{
		threshold: 0.02, window: 512 << 10, windowAge: time.Minute, windows: 2, sample: 2 * time.Second,
		trial: maxKeep, gap: DefaultLossRedialGap, uniform: 3, uniformWait: time.Hour, perHour: 4,
	}
	if t.threshold > 0 {
		d.threshold = t.threshold
	}
	if t.window > 0 {
		d.window = t.window
	}
	if t.windowAge > 0 {
		d.windowAge = t.windowAge
	}
	if t.windows > 0 {
		d.windows = t.windows
	}
	if t.sample > 0 {
		d.sample = t.sample
	}
	if t.trial > 0 {
		d.trial = t.trial
	}
	if t.gap > 0 {
		d.gap = t.gap
	}
	if t.uniform > 0 {
		d.uniform = t.uniform
	}
	if t.uniformWait > 0 {
		d.uniformWait = t.uniformWait
	}
	if t.perHour > 0 {
		d.perHour = t.perHour
	}
	return d
}

// lossMeter cuts one link's resend counters into windows of at least
// lossTuning.window bytes sent and gives each one's resent share.
type lossMeter struct {
	base   transport.Resends
	baseAt int64 // node time of base; 0 before the first reading
}

// add takes a reading at now and returns the resent share of the window
// it completed, if it did. Counters that went back (another connection)
// or a window older than windowAge start a new window.
func (m *lossMeter) add(s transport.Resends, now int64, t lossTuning) (float64, bool) {
	if m.baseAt == 0 || s.Sent < m.base.Sent || s.Resent < m.base.Resent || now-m.baseAt > int64(t.windowAge) {
		m.base, m.baseAt = s, now
		return 0, false
	}
	sent := s.Sent - m.base.Sent
	if sent < t.window {
		return 0, false
	}
	share := float64(s.Resent-m.base.Resent) / float64(sent)
	m.base, m.baseAt = s, now
	return share, true
}

// redials is a dial loop's loss rule: when a held link turns lossy, and
// when a try may follow the last one. Only its dial loop touches it, but
// the counters, which status reads.
type redials struct {
	t         lossTuning
	over      int     // judged windows in a row over the threshold, of the held link
	last      float64 // the held link's latest judged share
	failed    int     // tries in a row whose candidate was no better
	notBefore int64   // node time before which no try starts
	tries     []int64 // node times of the tries in the last hour

	tried, moved, kept atomic.Uint64
}

// judged takes the held link's resent share over a window judged at now
// and reports whether to try a redial: the link was lossy for
// lossTuning.windows windows in a row, the wait after the last try is
// over, and the hour's tries are under the cap.
func (r *redials) judged(share float64, now int64) bool {
	r.last = share
	if share < r.t.threshold {
		r.over = 0
		return false
	}
	r.over++
	if r.over < r.t.windows || now < r.notBefore {
		return false
	}
	hourAgo := now - int64(time.Hour)
	for len(r.tries) > 0 && r.tries[0] <= hourAgo {
		r.tries = r.tries[1:]
	}
	return len(r.tries) < r.t.perHour
}

// held starts judging a new held link afresh.
func (r *redials) held() { r.over, r.last = 0, 0 }

// done records a try that started at now: whether its candidate took
// over, and sets the wait before the next.
func (r *redials) done(now int64, moved bool) {
	r.tries = append(r.tries, now)
	r.tried.Add(1)
	r.over = 0
	if moved {
		r.moved.Add(1)
		r.failed = 0
	} else {
		r.kept.Add(1)
		r.failed++
	}
	wait := r.t.gap << min(r.failed, 16)
	if r.failed >= r.t.uniform {
		wait = r.t.uniformWait
	}
	r.notBefore = now + int64(jitter(wait))
}

// RedialCounts are a dial loop's loss-driven redials: tries, and how they
// ended (moved: the fresh connection took over; kept: it was no better,
// or never came up, and the old one carried on). A try the node stopped
// counts in neither.
type RedialCounts struct {
	Tried, Moved, Kept uint64
}

func (r *redials) counts() RedialCounts {
	return RedialCounts{Tried: r.tried.Load(), Moved: r.moved.Load(), Kept: r.kept.Load()}
}

// unmeasured is a link's resentPPM before its first judged window.
const unmeasured = -1

// resends reads l's outer connection's counters, if its transport gives
// them.
func (l *link) resends() (transport.Resends, bool) {
	rr, ok := l.tl.(transport.ResendReader)
	if !ok {
		return transport.Resends{}, false
	}
	return rr.Resends()
}

// lossWatch samples a held link's counters every lossTuning.sample while
// it sends; a nil one (a transport without counters) never fires.
type lossWatch struct {
	tick  *time.Ticker
	meter lossMeter
	out   uint64 // the link's packetsOut at the last sample
}

func (n *Node) watchLoss(l *link) *lossWatch {
	if _, ok := l.resends(); !ok {
		return nil
	}
	return &lossWatch{tick: time.NewTicker(n.opts.loss.sample)}
}

func (w *lossWatch) c() <-chan time.Time {
	if w == nil {
		return nil
	}
	return w.tick.C
}

func (w *lossWatch) stop() {
	if w != nil {
		w.tick.Stop()
	}
}

// sample reads l if it sent since the last sample, and returns the share
// of a window that completed. An idle link is never read, so never
// judged.
func (w *lossWatch) sample(n *Node, l *link) (float64, bool) {
	out := l.packetsOut.Load()
	if out == w.out {
		return 0, false
	}
	w.out = out
	s, ok := l.resends()
	if !ok {
		return 0, false
	}
	share, ok := w.meter.add(s, n.now(), n.opts.loss)
	if ok {
		l.resentPPM.Store(int64(math.Round(share * 1e6)))
	}
	return share, ok
}

// redialLossy tries to replace l, held on endpoint i of eps and lossy at
// share, with a fresh connection to the same endpoint: it dials one,
// waits for it to stay up for Options.PreferProof, moves the traffic to it
// make before break (l stays open, idle), and judges it under that
// traffic for up to lossTuning.trial. It returns the link that carries on:
// the candidate if it resent at most half of share and under the
// threshold, or sent too little to judge, or if l closed meanwhile; else
// l, and the candidate closes. stopped means ctx ended: the candidate is
// closed, and l left to the caller.
func (n *Node) redialLossy(ctx context.Context, eps []Endpoint, l *link, i int, rd *redials, share float64) (carries *link, stopped bool) {
	started := n.now()
	ep := eps[i]
	oldDied, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-l.done:
			cancel()
		case <-oldDied.Done():
		}
	}()
	c := n.tryPreferred(ctx, oldDied, l.nb.id, ep, i)
	switch {
	case ctx.Err() != nil:
		if c != nil {
			c.close(notNeeded, nil)
		}
		return l, true
	case c == nil:
		rd.done(started, false)
		n.opts.Log.Info("link kept: a fresh connection to its endpoint didn't come up",
			append(l.logAttrs(n.now()), "resent", share, "redials", rd.tried.Load())...)
		return l, false
	}
	l.nb.promote(c, l)
	n.opts.Log.Debug("traffic on trial on a fresh connection", append(c.logAttrs(n.now()), "from_local_port", l.localPort, "resent", share)...)
	moved, cshare, judged := n.trial(ctx, c, l, share)
	if ctx.Err() != nil {
		c.close(notNeeded, nil)
		return l, true
	}
	if !moved {
		l.nb.promote(l, c)
		c.retire("its outer connection was no cleaner")
	} else {
		l.retire("traffic moved to a cleaner connection")
	}
	rd.done(started, moved)
	attrs := append(c.logAttrs(n.now()), "from_local_port", l.localPort, "resent", share, "redials", rd.tried.Load())
	if judged {
		attrs = append(attrs, "candidate_resent", cshare)
	}
	if !moved {
		n.opts.Log.Info("link kept: a fresh connection to its endpoint resent as much", attrs...)
		return l, false
	}
	n.opts.Log.Info("link moved to a fresh connection: its outer connection kept losing packets", attrs...)
	return c, false
}

// trial judges c, carrying the traffic since it took over from old,
// lossy at share: moved if c's first window resent at most half of share
// and under the threshold, if c sent too little to judge within
// lossTuning.trial, or if old closed; not if c closed or ctx ended.
func (n *Node) trial(ctx context.Context, c, old *link, share float64) (moved bool, cshare float64, judged bool) {
	t := n.opts.loss
	var m lossMeter
	if s, ok := c.resends(); ok {
		m.add(s, n.now(), t)
	}
	tick := time.NewTicker(t.sample)
	defer tick.Stop()
	end := time.NewTimer(t.trial)
	defer end.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, 0, false
		case <-c.done:
			return false, 0, false
		case <-old.done:
			return true, 0, false
		case <-end.C:
			return true, 0, false
		case <-tick.C:
			s, ok := c.resends()
			if !ok {
				continue
			}
			if cs, ok := m.add(s, n.now(), t); ok {
				c.resentPPM.Store(int64(math.Round(cs * 1e6)))
				return cs < t.threshold && 2*cs <= share, cs, true
			}
		}
	}
}
