package path

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// A dialed link whose outer connection keeps losing packets moves to a
// fresh connection to the same endpoint (the package doc, "Loss"): hold
// reads the held link's resend counters while it sends data, and once
// its resent share stays over the threshold and its transport reports it
// degraded, redialLossy dials a candidate and hands the traffic over to
// it (handOver) with a judge, which keeps it only if it resends clearly
// less; otherwise the old link takes the traffic back. Liveness closes a
// silent link; loss only replaces a working one.

// The loss rule's operator settings' defaults (LossRedial).
const (
	DefaultLossThreshold      = 0.04
	DefaultLossRedialMinWait  = 2 * time.Minute
	DefaultLossRedialsPerHour = 4
)

// The loss rule's internal numbers (lossTuning): reality judges its own
// windows by the same (reality.LossWindows), until TP-323 drops the meter.
const (
	defaultLossWindow    = 512 << 10
	defaultLossWindowAge = time.Minute
	defaultLossRun       = 2
)

// lossTrial caps how long a candidate carries the traffic before it is
// judged: its first window is skipped and two more must complete, and
// three windows of 512 KiB take 2 minutes at 105 kbit/s. A slower link
// (a judged one sends at least 70 kbit/s: 512 KiB a minute) ends the
// trial unjudged; the candidate keeps the traffic but the try counts no
// better, so slow uniform loss still stops the tries after three.
const lossTrial = 2 * time.Minute

// shadowAfter is how long the newest of a neighbor's accepted links of a
// transport must have been up before the others of that transport but
// its active link are retired (retireShadows): a far end's try is over by
// then (trial, and the loser's keepFallback), with a minute to spare.
const shadowAfter = lossTrial + maxKeep + time.Minute

// LossRedial is the loss rule's operator settings (the package doc,
// "Loss"; config.json's transports.reality.redial and
// loss_threshold_percent). Zero values are the defaults.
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

// lossTuning is the loss rule's numbers (docs/design/path-liveness.md,
// "Loss"): the operator's (LossRedial) and the internal ones, which tests
// shorten. The zero value means the defaults.
type lossTuning struct {
	// off measures and shows, but never tries.
	off bool
	// threshold is the resent share that makes a window lossy.
	threshold float64
	// window is the bytes a judged window must send, and windowAge how
	// long it may take: an older window starts over, so a judgment rests
	// on recent traffic.
	window    uint64
	windowAge time.Duration
	// windows is how many judged windows in a row must be lossy for a
	// try, and how many of a candidate's, after its first, judge it.
	windows int
	// sample is how often a link sending data is read.
	sample time.Duration
	// trial caps how long a candidate carries the traffic unjudged.
	trial time.Duration
	// gap is the wait after a try, doubled for each try in a row whose
	// candidate was no better; after uniform such tries the wait is
	// uniformWait. Every wait is spread by jitter.
	gap         time.Duration
	uniform     int
	uniformWait time.Duration
	// perHour caps the tries in any hour.
	perHour int
	// shadow is how long the newest of a neighbor's accepted links of a
	// transport must have been up before the others are retired
	// (retireShadows).
	shadow time.Duration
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

// withOperator takes the operator's settings over t's.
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

// lossMeter cuts one link's resend counters into windows of at least
// lossTuning.window bytes sent and gives each one's resent share. Each
// link has one (link.meter) for its life, fed by every read of its
// counters (lossWatch.sample), so its windows are the ones its transport
// cuts from the same reads (reality.LossWindows).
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

// tryOutcome is how a try ended, for the waits.
type tryOutcome int

const (
	// notATry: the old link closed before the candidate was judged;
	// nothing was learned about the connections, but the try counts
	// toward the hour's cap and sets the wait (redials.done).
	notATry tryOutcome = iota
	// better: the candidate was judged clearly cleaner and carries on.
	better
	// noBetter: the candidate was judged no cleaner, never came up,
	// closed, or carried the traffic to the trial's end unjudged.
	noBetter
)

// redials is a dial loop's loss rule: when a held link turns lossy, and
// when a try may follow the last one. It lives as long as its dial loop:
// a restart or a table change that redials starts it over. Only its
// dial loop touches it, but the counters, which status reads.
type redials struct {
	t         lossTuning
	run       []float64 // the held link's latest judged shares in a row over the threshold, at most t.windows
	failed    int       // tries in a row whose candidate was no better
	notBefore int64     // node time before which no try starts
	tries     []int64   // node times of the tries in the last hour

	tried, moved, kept atomic.Uint64
}

// shouldTry takes the held link's resent share over a window judged at
// now and reports whether to try a redial: the link was lossy for
// lossTuning.windows windows in a row, redials aren't off, the wait
// after the last try is over, and the hour's tries are under the cap.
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

// baseline is the mean share of the lossy windows that started a try: a
// candidate is judged against it, not against the last window alone,
// which a threshold crossing picks from the high draws.
func (r *redials) baseline() float64 { return mean(r.run) }

// reset starts judging a new held link afresh.
func (r *redials) reset() { r.run = r.run[:0] }

// done records a try that started at started and ended with o; carried
// says the candidate carries the traffic on (one ending unjudged may).
// Every try counts toward the hour's cap and sets the wait, a not-a-try
// too: it dialed, and a link whose old one keeps closing mid-trial must
// not redial at will. Only a judged better candidate starts the doubling
// over; a not-a-try leaves the doubling as it was.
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

// wait is the wait after a try: the gap doubled per no-better try in a
// row, never past uniformWait, which follows uniform of them.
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

// RedialCounts are a dial loop's loss-driven redials: tries, and where
// the traffic went (moved: the fresh connection carries on; kept: the
// old one does, the fresh one no better or never up). A try the node
// stopped, or whose old link closed first, counts in none of them; the
// latter still counts toward the hour's cap and sets the wait.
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

// resends reads l's outer connection's counters, if its transport gives
// them.
func (l *link) resends() (transport.Resends, bool) {
	rr, ok := l.tl.(transport.ResendReader)
	if !ok {
		return transport.Resends{}, false
	}
	return rr.Resends()
}

// lossWatch samples a link's counters every lossTuning.sample while it
// sends data. A link whose transport gives no counters is never read,
// but the watch ticks all the same: hold pulls the held link's health on
// its ticks.
type lossWatch struct {
	tick *time.Ticker
	out  uint64 // the link's dataOut at the last sample
}

// watchLoss starts a watch. It reads nothing: every read of a link's
// counters goes into its transport's windows too, so only a sample, which
// feeds the link's meter as well, may read them.
func (n *Node) watchLoss() *lossWatch {
	return &lossWatch{tick: time.NewTicker(n.opts.loss.sample)}
}

func (w *lossWatch) c() <-chan time.Time { return w.tick.C }

func (w *lossWatch) stop() { w.tick.Stop() }

// sample reads l's counters if it sent data since the last sample
// (probes don't count), and returns the share of a window that
// completed. A link that sends no data is never read. The read is also
// the one l's transport judges its own windows by (reality.LossWindows).
// Only the dial loop that dialed l samples it, so l's meter has one
// writer.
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

// judge judges a candidate carrying the traffic of a lossy link in a
// hand-over (handOver): it skips the candidate's first window, its slow
// start, and decides on the mean of the next lossTuning.windows, which
// keeps the candidate if it is under the threshold and at most half the
// lossy link's baseline. If none is decided within lossTuning.trial, the
// candidate carries on, the try no better.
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

// tick and ended are nil for a nil judge: a hand-over that judges
// nothing.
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

// sample reads the candidate, and reports whether it is decided and, if
// so, whether it carries on.
func (j *judge) sample() (done, keepNew bool) {
	share, ok := j.watch.sample(j.n, j.c)
	if !ok {
		return false, false
	}
	return j.take(share)
}

// take judges the candidate's next window, of share.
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

// redialLossy tries to replace l, held on endpoint i of eps and lossy
// over rd's run, with a fresh connection to the same endpoint: it dials
// one, waits for it to stay up for Options.PreferProof, and hands the
// traffic over to it with a judge (handOver). It returns the link that
// carries on. stopped means ctx ended: the candidate is closed, and l
// left to the caller.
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

// logTry logs how a try of l's candidate c, judged by j, ended: carries
// carries on.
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

// retireShadows retires the neighbor's accepted links of a transport but
// one once the newest of them has been up for after: the one it sends on,
// if that is one of them and open, else the newest. A stream listener
// keeps a credential's two newest links so a far end can redial make
// before break (transport.ResendReader), and a try has retired its loser
// by then, so what is left is a link the credential's holder keeps beside
// the far end's own. Only the newest's age counts: a far end's try on a
// link older than after makes the old link no shadow while the try's
// candidate is young.
func (nb *neighbor) retireShadows(now int64, after time.Duration) {
	accepted := func(l *link) bool { return !l.dialed && !l.closed() }
	nb.mu.Lock()
	var shadows []*link
	for i, newest := range nb.links {
		if !accepted(newest) || !newest.up() || now-newest.upSince.Load() < int64(after) {
			continue
		}
		// Only the newest's age counts; a tie (one clock reading) goes to
		// the later in nb.links.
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
