package path

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Liveness closes a silent link; loss (the package doc, "Loss") only replaces
// a working one.

const (
	DefaultLossThreshold      = 0.04
	DefaultLossRedialMinWait  = 2 * time.Minute
	DefaultLossRedialsPerHour = 4
)

// reality judges its own windows by the same numbers (reality.LossWindows).
const (
	defaultLossWindow    = 512 << 10
	defaultLossWindowAge = time.Minute
	defaultLossRun       = 2
)

// lossTrial must fit a candidate's first window, which is skipped, and two
// more: three windows of 512 KiB take 2 minutes at 105 kbit/s. A slower link
// ends the trial unjudged; the candidate keeps the traffic but the try counts
// no better, so slow uniform loss still stops the tries after three.
const lossTrial = 2 * time.Minute

// shadowAfter: a far end's try is over by then (trial, and the loser's
// keepFallback), with a minute to spare.
const shadowAfter = lossTrial + maxKeep + time.Minute

// LossRedial is config.json's transports.reality.redial and
// loss_threshold_percent. Zero values are the defaults.
type LossRedial struct {
	// Off still measures each link's resent share and shows it, but never
	// redials.
	Off bool
	// Threshold is the resent share that makes a window lossy (default
	// DefaultLossThreshold).
	Threshold float64
	// MinWait is the wait after a try (default DefaultLossRedialMinWait),
	// doubled for each try in a row whose fresh connection was no
	// better; an hour's wait follows three.
	MinWait time.Duration
	// MaxPerHour caps the tries started in any hour (default
	// DefaultLossRedialsPerHour).
	MaxPerHour int
}

// lossTuning is LossRedial's numbers and the internal ones, which tests
// shorten. The zero value means the defaults.
type lossTuning struct {
	off       bool
	threshold float64
	// window is the bytes a judged window must send. One older than windowAge
	// starts over, so a judgment rests on recent traffic.
	window    uint64
	windowAge time.Duration
	// windows is how many judged windows in a row must be lossy for a
	// try, and how many of a candidate's, after its first, judge it.
	windows int
	// sample is how often a link sending data is read.
	sample time.Duration
	trial  time.Duration
	// gap is the wait after a try, doubled for each try in a row whose candidate
	// was no better; after uniform such tries it is uniformWait.
	gap         time.Duration
	uniform     int
	uniformWait time.Duration
	perHour     int
	shadow      time.Duration
}

func (t lossTuning) withDefaults() lossTuning {
	d := lossTuning{
		off: t.off, threshold: DefaultLossThreshold, window: defaultLossWindow, windowAge: defaultLossWindowAge, windows: defaultLossRun,
		sample: 2 * time.Second, trial: lossTrial, gap: DefaultLossRedialMinWait, uniform: 3,
		uniformWait: time.Hour, perHour: DefaultLossRedialsPerHour, shadow: shadowAfter,
	}
	set := func(to *time.Duration, v time.Duration) {
		if v > 0 {
			*to = v
		}
	}
	if t.threshold > 0 {
		d.threshold = t.threshold
	}
	if t.window > 0 {
		d.window = t.window
	}
	if t.windows > 0 {
		d.windows = t.windows
	}
	if t.uniform > 0 {
		d.uniform = t.uniform
	}
	if t.perHour > 0 {
		d.perHour = t.perHour
	}
	set(&d.windowAge, t.windowAge)
	set(&d.sample, t.sample)
	set(&d.trial, t.trial)
	set(&d.gap, t.gap)
	set(&d.uniformWait, t.uniformWait)
	set(&d.shadow, t.shadow)
	return d
}

func (t lossTuning) withOperator(o LossRedial) lossTuning {
	t.off = t.off || o.Off
	if o.Threshold > 0 {
		t.threshold = o.Threshold
	}
	if o.MinWait > 0 {
		t.gap = o.MinWait
	}
	if o.MaxPerHour > 0 {
		t.perHour = o.MaxPerHour
	}
	return t
}

// A link has one lossMeter for its life, fed by every read of its counters, so
// its windows are the ones its transport cuts from the same reads
// (reality.LossWindows).
type lossMeter struct {
	base   transport.Resends
	baseAt int64 // node time of base; 0 before the first reading
}

// Counters that went back (another connection) start a new window.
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

type tryOutcome int

const (
	// notATry: the old link closed before the candidate was judged. Nothing was
	// learned about the connections, but the try counts toward the hour's cap
	// and sets the wait.
	notATry tryOutcome = iota
	better
	// noBetter: the candidate was judged no cleaner, never came up,
	// closed, or carried the traffic to the trial's end unjudged.
	noBetter
)

// redials lives as long as its dial loop: a restart or a table change that
// redials starts it over. Only its dial loop touches it, but the counters,
// which status reads.
type redials struct {
	t         lossTuning
	run       []float64 // the held link's latest judged shares in a row over the threshold, at most t.windows
	failed    int       // tries in a row whose candidate was no better
	notBefore int64     // node time before which no try starts
	tries     []int64   // node times of the tries in the last hour

	tried, moved, kept atomic.Uint64
}

func (r *redials) shouldTry(share float64, now int64) bool {
	if share < r.t.threshold {
		r.run = r.run[:0]
		return false
	}
	r.run = append(r.run, share)
	if len(r.run) > r.t.windows {
		r.run = r.run[1:]
	}
	if r.t.off || len(r.run) < r.t.windows || now < r.notBefore {
		return false
	}
	hourAgo := now - int64(time.Hour)
	for len(r.tries) > 0 && r.tries[0] <= hourAgo {
		r.tries = r.tries[1:]
	}
	return len(r.tries) < r.t.perHour
}

// baseline is a mean, not the last window alone, which a threshold crossing
// picks from the high draws.
func (r *redials) baseline() float64 { return mean(r.run) }

func (r *redials) reset() { r.run = r.run[:0] }

// carried says the candidate carries the traffic on (one ending unjudged may).
// A not-a-try too sets the wait: it dialed, and a link whose old one keeps
// closing mid-trial must not redial at will. It leaves the doubling as it was.
func (r *redials) done(started int64, o tryOutcome, carried bool) {
	r.tries = append(r.tries, started)
	r.run = r.run[:0]
	if o != notATry {
		r.tried.Add(1)
		if carried {
			r.moved.Add(1)
		} else {
			r.kept.Add(1)
		}
		if o == better {
			r.failed = 0
		} else {
			r.failed++
		}
	}
	r.notBefore = started + int64(jitter(r.wait()))
}

func (r *redials) wait() time.Duration {
	if r.failed >= r.t.uniform {
		return r.t.uniformWait
	}
	// Compared before the shift, which could wrap past the hour.
	f := min(r.failed, 16)
	if r.t.gap > r.t.uniformWait>>f {
		return r.t.uniformWait
	}
	return r.t.gap << f
}

// RedialCounts leaves out tries the node stopped, or whose old link closed
// first. Moved: the fresh connection carries on; Kept: the old one does.
type RedialCounts struct {
	Tried, Moved, Kept uint64
}

func (r *redials) counts() RedialCounts {
	return RedialCounts{Tried: r.tried.Load(), Moved: r.moved.Load(), Kept: r.kept.Load()}
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func (l *link) resends() (transport.Resends, bool) {
	rr, ok := l.tl.(transport.ResendReader)
	if !ok {
		return transport.Resends{}, false
	}
	return rr.Resends()
}

// lossWatch ticks for a link whose transport gives no counters all the same:
// hold pulls the held link's health on its ticks.
type lossWatch struct {
	tick *time.Ticker
	out  uint64 // the link's dataOut at the last sample
}

// watchLoss reads nothing: every read of a link's counters goes into its
// transport's windows too, so only a sample, which feeds the link's meter as
// well, may read them.
func (n *Node) watchLoss() *lossWatch {
	return &lossWatch{tick: time.NewTicker(n.opts.loss.sample)}
}

func (w *lossWatch) c() <-chan time.Time { return w.tick.C }

func (w *lossWatch) stop() { w.tick.Stop() }

// Only the dial loop that dialed l samples it, so l's meter has one writer.
func (w *lossWatch) sample(n *Node, l *link) (float64, bool) {
	out := l.dataOut.Load()
	if out == w.out {
		return 0, false
	}
	w.out = out
	s, ok := l.resends()
	if !ok {
		return 0, false
	}
	return l.meter.add(s, n.now(), n.opts.loss)
}

// judge skips the candidate's first window, its slow start. The candidate
// stays if the mean of the next lossTuning.windows is under the threshold and
// at most half the lossy link's baseline.
type judge struct {
	n       *Node
	c       *link
	base    float64
	watch   *lossWatch
	end     *time.Timer
	skipped bool
	shares  []float64
	verdict tryOutcome
	// lost: the candidate was judged better but closed before the
	// traffic settled on it; the verdict is then noBetter.
	lost bool
}

func (n *Node) newJudge(c *link, base float64) *judge {
	return &judge{n: n, c: c, base: base, watch: n.watchLoss(), end: time.NewTimer(n.opts.loss.trial)}
}

func (j *judge) stop() {
	j.watch.stop()
	j.end.Stop()
}

// A nil judge judges nothing.
func (j *judge) tick() <-chan time.Time {
	if j == nil {
		return nil
	}
	return j.watch.c()
}

func (j *judge) ended() <-chan time.Time {
	if j == nil {
		return nil
	}
	return j.end.C
}

func (j *judge) sample() (done, keepNew bool) {
	share, ok := j.watch.sample(j.n, j.c)
	if !ok {
		return false, false
	}
	return j.take(share)
}

func (j *judge) take(share float64) (done, keepNew bool) {
	if !j.skipped {
		j.skipped = true
		return false, false
	}
	j.shares = append(j.shares, share)
	if len(j.shares) < j.n.opts.loss.windows {
		return false, false
	}
	cs := mean(j.shares)
	if cs < j.n.opts.loss.threshold && 2*cs <= j.base {
		j.verdict = better
		return true, true
	}
	j.verdict = noBetter
	return true, false
}

// stopped means ctx ended: the candidate is closed, and l left to the caller.
func (n *Node) redialLossy(ctx context.Context, eps []Endpoint, l *link, i int, rd *redials) (carries *link, stopped bool) {
	started := n.now()
	base := rd.baseline()
	oldDied, cancel := context.WithCancel(ctx)
	defer cancel()
	n.spawn(func() {
		select {
		case <-l.done:
			cancel()
		case <-oldDied.Done():
		}
	})
	c := n.tryPreferred(ctx, oldDied, l.nb.id, eps[i], i)
	switch {
	case ctx.Err() != nil:
		if c != nil {
			c.close(notNeeded, nil)
		}
		return l, true
	case l.closed():
		// Not a try: the link it was to replace closed, and a candidate
		// already up takes its place, as a preferred one would.
		rd.done(started, notATry, c != nil)
		if c == nil {
			return l, false
		}
		l.nb.promote(c, l)
		return c, false
	case c == nil:
		rd.done(started, noBetter, false)
		n.opts.Log.Info("link kept: a fresh connection to its endpoint didn't come up",
			append(l.logAttrs(n.now()), "resent", base, "redials", rd.tried.Load())...)
		return l, false
	}
	j := n.newJudge(c, base)
	defer j.stop()
	switch n.handOver(ctx, l, c, j) {
	case handoverStopped:
		c.close(notNeeded, nil)
		return l, true
	case handedOver:
		carries = c
	case handedBack:
		carries = l
	}
	rd.done(started, j.verdict, carries == c)
	n.logTry(l, c, carries, j, rd)
	return carries, false
}

func (n *Node) logTry(l, c, carries *link, j *judge, rd *redials) {
	attrs := append(c.logAttrs(n.now()), "from_local_port", l.localPort, "resent", j.base, "redials", rd.tried.Load())
	judged := j.verdict != notATry && len(j.shares) == n.opts.loss.windows
	if judged {
		attrs = append(attrs, "candidate_resent", mean(j.shares))
	}
	switch {
	case j.verdict == notATry:
		n.opts.Log.Info("link moved to a fresh connection: the lossy one closed first", attrs...)
	case j.lost:
		n.opts.Log.Info("link kept: a fresh connection judged cleaner closed before the traffic settled on it", attrs...)
	case carries == l && judged:
		n.opts.Log.Info("link kept: a fresh connection to its endpoint resent as much", attrs...)
	case carries == l:
		n.opts.Log.Info("link kept: a fresh connection closed before it was judged", attrs...)
	case j.verdict == better:
		n.opts.Log.Info("link moved to a fresh connection: its outer connection kept losing packets", attrs...)
	case judged:
		n.opts.Log.Info("link moved to a fresh connection judged no cleaner: the lossy one closed before the traffic settled back on it", attrs...)
	default:
		n.opts.Log.Info("link moved to a fresh connection, not judged: too little traffic within the trial", attrs...)
	}
}

// A stream listener keeps a credential's two newest links so a far end can
// redial make before break (transport.ResendReader), and a try has retired its
// loser within after, so what is left is a link the credential's holder keeps
// beside the far end's own. A far end's try on an old link makes that no
// shadow while the candidate is young.
func (nb *neighbor) retireShadows(now int64, after time.Duration) {
	accepted := func(l *link) bool { return !l.dialed && !l.closed() }
	nb.mu.Lock()
	var shadows []*link
	for i, newest := range nb.links {
		if !accepted(newest) || !newest.up() || now-newest.upSince.Load() < int64(after) {
			continue
		}
		// A tie (one clock reading) goes to the later in nb.links.
		if slices.ContainsFunc(nb.links[i+1:], func(l *link) bool {
			return accepted(l) && l.transport == newest.transport && l.created >= newest.created
		}) || slices.ContainsFunc(nb.links[:i], func(l *link) bool {
			return accepted(l) && l.transport == newest.transport && l.created > newest.created
		}) {
			continue
		}
		// An active link that is closing (close closes done before
		// remove clears active) is no keeper: newest is then the one left.
		keep := newest
		if a := nb.active; a != nil && accepted(a) && a.up() && a.transport == newest.transport {
			keep = a
		}
		for _, l := range nb.links {
			if l != keep && accepted(l) && l.transport == newest.transport {
				shadows = append(shadows, l)
			}
		}
	}
	nb.mu.Unlock()
	for _, l := range shadows {
		l.retire("a newer link of its transport outlived a redial's try beside it")
	}
}
