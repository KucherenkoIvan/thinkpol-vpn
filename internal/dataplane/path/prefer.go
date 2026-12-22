package path

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// maxKeep caps how long a fallback stays open after traffic moved off it.
const maxKeep = 30 * time.Second

// youngFor is how many Options.PreferProof a link that took over from a
// fallback must live for the move to count as a success.
const youngFor = 10

// A return waits at most 2^(maxStrikes-1) times PreferRetry.Max after a
// strike.
const maxStrikes = 5

type holdOutcome int

const (
	holdNeverUp holdOutcome = iota // the link closed before it was answered
	holdDied                       // a link it held came up and died since
	holdDown                       // its transport reported the link it held down
	holdStopped                    // dialing stopped; hold closed what it held
)

// returns counts how many moved links in a row died young (youngFor). A censor
// that lets an endpoint's probes through but kills its bulk traffic makes each
// move die young: each strike after the first doubles the wait before the next
// attempt, so the link settles on the fallback.
type returns struct {
	strikes int
}

func (r *returns) firstWait(o Options) time.Duration {
	if r.strikes == 0 {
		return o.PreferRetry.Min
	}
	return o.PreferRetry.Max << (min(r.strikes, maxStrikes) - 1)
}

// age is how long, in node time, a link that took over from a fallback lived.
func (r *returns) moved(age int64, o Options) (young bool) {
	if age < youngFor*int64(o.PreferProof) {
		r.strikes++
		return true
	}
	r.strikes = 0
	return false
}

// jitter keeps a device's attempts at a blocked endpoint from a rhythm an
// observer could match.
func jitter(d time.Duration) time.Duration {
	if d < 4 {
		return d
	}
	return d - d/4 + rand.N(d/2) //nolint:gosec // timing spread, not a secret
}

// preferred leaves out endpoints of i's own transport: they may share the far
// end's listener and the link's credential, and a listener keeps at most two
// links per credential (a datagram listener one), the second taken by a
// loss-driven redial (redial.go), so they would fight over one far end.
func preferred(eps []Endpoint, i int) []int {
	var js []int
	for j, e := range eps[:i] {
		if e.Transport != eps[i].Transport {
			js = append(js, j)
		}
	}
	return js
}

// A zero promotion is none.
type promotion struct {
	link     *link
	endpoint int
}

const notNeeded = "no longer needed (dialing stopped)"

// hold keeps l, dialed to endpoint i of eps, until it dies, moving to an
// earlier endpoint (prefer) or a fresh connection (redialLossy) that proves
// better. If a fallback dies while a candidate is up but still on probation,
// the candidate takes over at once. hold returns the endpoint to dial next:
// the first, or, after a moved link died young, the one it replaced; with
// holdDown, the closed link's own.
func (n *Node) hold(ctx context.Context, eps []Endpoint, l *link, i int, r *returns, rd *redials) (holdOutcome, int) {
	select {
	case <-l.upCh:
	case <-l.done:
		return holdNeverUp, 0
	case <-ctx.Done():
		l.close("no longer dialed (the table changed, or the node stopped)", nil)
		return holdStopped, 0
	}
	// movedAt is when l took over from the fallback on endpoint from; 0
	// if it didn't.
	var movedAt int64
	from := 0
	rd.reset()
	watch := n.watchLoss()
	defer func() { watch.stop() }()
	down := false // l was closed for a down
	for {
		var run *preferRun
		if js := preferred(eps, i); len(js) > 0 {
			run = n.startPrefer(ctx, l.nb.id, eps, js, r.firstWait(n.opts))
		}
	held:
		for {
			select {
			case <-l.done:
				if p := run.orphaned(); p.link != nil {
					n.opts.Log.Info("link moved to a preferred endpoint early: the link it was to replace closed",
						append(p.link.logAttrs(n.now()), "from_transport", l.transport, "from_endpoint", l.endpoint)...)
					l.nb.promote(p.link, l)
					movedAt, from, l, i, down = n.now(), i, p.link, p.endpoint, false
					watch = n.rewatch(watch, rd)
					break held
				}
				if down {
					if movedAt != 0 {
						r.moved(n.now()-movedAt, n.opts)
					}
					return holdDown, i
				}
				if movedAt != 0 && r.moved(n.now()-movedAt, n.opts) {
					return holdDied, from
				}
				return holdDied, 0
			case <-ctx.Done():
				run.stop()
				l.close("no longer dialed (the table changed, or the node stopped)", nil)
				return holdStopped, 0
			case p := <-run.found():
				run.taken = true
				run.cancel()
				switch n.handOver(ctx, l, p.link, nil) {
				case handedOver:
					movedAt, from, l, i = n.now(), i, p.link, p.endpoint
					watch = n.rewatch(watch, rd)
				case handedBack:
					r.moved(0, n.opts)
				case handoverStopped:
					p.link.close("no longer dialed (the table changed, or the node stopped)", nil)
					l.close("no longer dialed (the table changed, or the node stopped)", nil)
					return holdStopped, 0
				}
				break held
			case <-watch.c():
				closed, try := n.checkHeld(watch, l, rd)
				down = down || closed
				if !try {
					continue
				}
				// One hand-over at a time: a return's candidate is closed
				// (no strike), and its prefer starts over once the try
				// ends.
				run.stop()
				c, stopped := n.redialLossy(ctx, eps, l, i, rd)
				if stopped {
					l.close("no longer dialed (the table changed, or the node stopped)", nil)
					return holdStopped, 0
				}
				l = c
				watch = n.rewatch(watch, rd)
				break held
			}
		}
	}
}

// checkHeld tries a redial only if both the meter's run and the transport call
// the link lossy. The transport's verdict rests on the same reads as the run,
// which sets the waits and the judge's baseline (docs/design/link-health.md).
func (n *Node) checkHeld(watch *lossWatch, l *link, rd *redials) (down, try bool) {
	share, ok := watch.sample(n, l)
	lossy := ok && rd.shouldTry(share, n.now())
	h := l.pullHealth()
	if h.Health == transport.Down {
		l.close("its transport reports it "+h.String(), nil)
		return true, false
	}
	return false, lossy && h.Health == transport.Degraded
}

// The meter's run starts over, the links' meters go on.
func (n *Node) rewatch(w *lossWatch, rd *redials) *lossWatch {
	w.stop()
	rd.reset()
	return n.watchLoss()
}

// A nil preferRun runs nothing.
type preferRun struct {
	cancel context.CancelFunc
	orphan context.CancelFunc // ends prefer's orphaned context
	result chan promotion     // prefer's one result
	taken  bool               // result was received
}

func (n *Node) startPrefer(ctx context.Context, id NodeID, eps []Endpoint, js []int, wait time.Duration) *preferRun {
	pctx, cancel := context.WithCancel(ctx)
	orphaned, orphan := context.WithCancel(pctx)
	run := &preferRun{cancel: cancel, orphan: orphan, result: make(chan promotion, 1)}
	if !n.spawn(func() { run.result <- n.prefer(pctx, orphaned, id, eps, js, wait) }) {
		cancel()
		return nil
	}
	return run
}

func (run *preferRun) found() <-chan promotion {
	if run == nil {
		return nil
	}
	return run.result
}

// orphaned tells prefer that the link it would replace closed: prefer hands
// over a candidate that is up without the rest of its proof, and gives up a
// dial still waiting, so the link is redialed no later than if prefer hadn't
// run.
func (run *preferRun) orphaned() promotion {
	if run == nil || run.taken {
		return promotion{}
	}
	run.orphan()
	run.taken = true
	p := <-run.result
	run.cancel()
	return p
}

func (run *preferRun) stop() {
	if run == nil || run.taken {
		return
	}
	run.cancel()
	run.taken = true
	if p := <-run.result; p.link != nil {
		p.link.close(notNeeded, nil)
	}
}

// prefer returns the first link to one of js that stays up for
// Options.PreferProof. Once orphaned (a child of ctx) ends, it returns a
// candidate that is up at once, and starts no other. It returns none once ctx
// ends.
func (n *Node) prefer(ctx, orphaned context.Context, id NodeID, eps []Endpoint, js []int, wait time.Duration) promotion {
	for {
		t := time.NewTimer(jitter(wait))
		select {
		case <-orphaned.Done():
			t.Stop()
			return promotion{}
		case <-t.C:
		}
		for _, j := range js {
			if l := n.tryPreferred(ctx, orphaned, id, eps[j], j); l != nil {
				return promotion{l, j}
			}
			if orphaned.Err() != nil {
				return promotion{}
			}
		}
		wait = min(2*wait, max(n.opts.PreferRetry.Max, wait))
	}
}

// tryPreferred returns ep's link once it has been up for Options.PreferProof,
// or once orphaned ends while it is up; otherwise it closes the link and
// returns nil.
func (n *Node) tryPreferred(ctx, orphaned context.Context, id NodeID, ep Endpoint, j int) *link {
	tl, err := n.dialEndpoint(orphaned, ep)
	if err != nil {
		n.opts.Log.Debug("preferred endpoint dial failed", "neighbor", id, "transport", ep.Transport, "endpoint", j, "err", redact(err))
		return nil
	}
	l := n.addLink(id, tl, true, ep.Transport, j, ep.Config.Shaping)
	answer := time.NewTimer(n.opts.DialTimeout)
	defer answer.Stop()
	select {
	case <-l.upCh:
	case <-answer.C:
		l.close(fmt.Sprintf("no answer within %v", n.opts.DialTimeout), nil)
		return nil
	case <-l.done:
		return nil
	case <-orphaned.Done():
		if ctx.Err() == nil && l.up() {
			return l
		}
		l.close(notNeeded, nil)
		return nil
	}
	proof := time.NewTimer(n.opts.PreferProof)
	defer proof.Stop()
	select {
	case <-proof.C:
	case <-orphaned.Done():
		if ctx.Err() != nil {
			l.close(notNeeded, nil)
			return nil
		}
	case <-l.done:
		return nil
	}
	if l.closed() {
		return nil
	}
	return l
}

type handover int

const (
	handedOver      handover = iota // the old link is retired or died: nl carries on
	handedBack                      // nl died young, or its judge kept the old link: that carries on
	handoverStopped                 // ctx ended first: nothing was closed
)

// keepFallback is while the move is young (youngFor), capped at maxKeep.
func (n *Node) keepFallback() time.Duration {
	return min(youngFor*n.opts.PreferProof, maxKeep)
}

// settleEvery is how often settle looks, settleQuiet the least it waits for
// the loser's packets to stop.
const (
	settleEvery = 20 * time.Millisecond
	settleQuiet = 50 * time.Millisecond
)

// handOver moves the traffic from old to nl, make before break. old stays
// open, idle but probed, so what the far end sent on it before it followed is
// still read, and a move that dies young costs a hand-back, not a dead link.
//
// With no judge (a return to a preferred endpoint), old closes keepFallback
// after the move. With one (a loss-driven redial), old stays open until j
// decides; if j's trial ends undecided, nl carries on. j's verdict is notATry
// if old closed first, and noBetter if nl closed before the traffic settled on
// it, judged better or not.
func (n *Node) handOver(ctx context.Context, old, nl *link, j *judge) handover {
	nb := nl.nb
	nb.promote(nl, old)
	// The status shows no verdict on a link the traffic left.
	old.health.Store(nil)
	movedAt := n.now()
	var keep <-chan time.Time
	if j == nil {
		n.opts.Log.Info("link moved to a preferred endpoint", append(nl.logAttrs(n.now()), "from_transport", old.transport, "from_endpoint", old.endpoint)...)
		t := time.NewTimer(n.keepFallback())
		defer t.Stop()
		keep = t.C
	} else {
		n.opts.Log.Debug("traffic on trial on a fresh connection", append(nl.logAttrs(n.now()), "from_local_port", old.localPort)...)
	}
	for {
		select {
		case <-keep:
			old.retire("traffic moved to a preferred endpoint")
			return handedOver
		case <-old.done:
			if j != nil {
				j.verdict = notATry
			}
			return handedOver
		case <-nl.done:
			nb.promote(old, nl)
			if j != nil {
				j.verdict = noBetter
				return handedBack
			}
			n.opts.Log.Info("link kept: its successor on a preferred endpoint closed young",
				append(old.logAttrs(n.now()), "to_transport", nl.transport, "to_endpoint", nl.endpoint)...)
			return handedBack
		case <-ctx.Done():
			return handoverStopped
		case <-j.ended():
			j.verdict = noBetter
			return n.settled(n.settle(ctx, nl, old, movedAt, "traffic moved to a fresh connection"), nl)
		case <-j.tick():
			done, keepNew := j.sample()
			switch {
			case !done:
				continue
			case keepNew:
				h := n.settled(n.settle(ctx, nl, old, movedAt, "traffic moved to a cleaner connection"), nl)
				if h == handedBack {
					// The cleaner connection closed in settle: the traffic
					// is back on the lossy one, which is no better.
					j.verdict, j.lost = noBetter, true
				}
				return h
			}
			nb.promote(old, nl)
			return n.settled(n.settle(ctx, old, nl, n.now(), "its outer connection was no cleaner"), nl)
		}
	}
}

// A nil carrier means ctx ended.
func (n *Node) settled(carrier, nl *link) handover {
	switch carrier {
	case nil:
		return handoverStopped
	case nl:
		return handedOver
	}
	return handedBack
}

// settle retires loser once the far end is seen sending on winner, none of its
// packets has come on loser for twice winner's round trip (what it sent there
// before or had queued), and loser has written what was queued on it (its
// close notice would go first); or keepFallback after since. It returns the
// link that carries on, nil if ctx ends.
func (n *Node) settle(ctx context.Context, winner, loser *link, since int64, why string) *link {
	nb := winner.nb
	deadline := since + int64(n.keepFallback())
	var seenAt int64
	tick := time.NewTicker(settleEvery)
	defer tick.Stop()
	for {
		now := n.now()
		// A winner that closed since the last look leaves loser the
		// traffic, even at the deadline: the select below may have
		// picked the tick over its close.
		if winner.closed() && !loser.closed() {
			nb.promote(loser, winner)
			return loser
		}
		if seenAt == 0 && nb.lastRecv.Load() == winner {
			seenAt = now
		}
		quiet := max(2*winner.rtt.Load(), int64(settleQuiet))
		if now >= deadline || seenAt != 0 && now-max(seenAt, loser.dataIn.Load()) >= quiet && loser.drained() {
			loser.retire(why)
			return winner
		}
		select {
		case <-tick.C:
		case <-loser.done:
			return winner
		case <-winner.done:
			if loser.closed() {
				return winner
			}
			nb.promote(loser, winner)
			return loser
		case <-ctx.Done():
			return nil
		}
	}
}
