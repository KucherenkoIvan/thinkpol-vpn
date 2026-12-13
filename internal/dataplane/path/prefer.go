package path

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// A dialed link on a fallback endpoint returns to an earlier one (the
// package doc, "Liveness"): hold keeps the link and runs prefer beside it,
// which dials the earlier endpoints in the background; a link of theirs
// that proves itself takes the traffic, and the fallback stays open, idle,
// until the move is no longer young (handOver).

// maxKeep caps how long a fallback stays open after traffic moved off it
// (keepFallback).
const maxKeep = 30 * time.Second

// youngFor is how long, in units of Options.PreferProof, a link that took
// over from a fallback must live for the move to count as a success; one
// that dies younger was a strike against its endpoint (returns).
const youngFor = 10

// maxStrikes caps the penalty: a return waits at most 2^(maxStrikes-1)
// times PreferRetry.Max after a strike.
const maxStrikes = 5

// holdOutcome is how hold let go of a link.
type holdOutcome int

const (
	holdNeverUp holdOutcome = iota // the link closed before it was answered
	holdDied                       // a link it held came up and died since
	holdDown                       // its transport reported the link it held down
	holdStopped                    // dialing stopped; hold closed what it held
)

// returns is what a dial loop remembers of its links' returns to an
// earlier endpoint: how many moved links in a row died young (youngFor).
// A censor that lets an endpoint's probes through but kills its bulk
// traffic makes each move die young: the fallback, still open, takes the
// traffic back (handOver), and each strike after the first doubles the
// wait before the next attempt, from PreferRetry.Max; a link that died
// young with the fallback gone is replaced through the fallback's
// endpoint. So the link settles on the fallback.
type returns struct {
	strikes int
}

// firstWait is how long prefer waits before its first round.
func (r *returns) firstWait(o Options) time.Duration {
	if r.strikes == 0 {
		return o.PreferRetry.Min
	}
	return o.PreferRetry.Max << (min(r.strikes, maxStrikes) - 1)
}

// moved records how a link that took over from a fallback ended: alive for
// age, in node time.
func (r *returns) moved(age int64, o Options) (young bool) {
	if age < youngFor*int64(o.PreferProof) {
		r.strikes++
		return true
	}
	r.strikes = 0
	return false
}

// jitter spreads a wait over ±25 %, so a device's attempts at a blocked
// endpoint keep no rhythm an observer could match.
func jitter(d time.Duration) time.Duration {
	if d < 4 {
		return d
	}
	return d - d/4 + rand.N(d/2) //nolint:gosec // timing spread, not a secret
}

// preferred are the endpoints of eps before i that a link on endpoint i
// may return to, in priority order. Endpoints of its own transport don't
// count: they may share the far end's listener and the link's credential,
// and a listener keeps at most two links per credential (a third
// supersedes the oldest; a datagram listener keeps one, which follows the
// new sender), the second taken by a loss-driven redial (redial.go), so
// they would fight over one far end.
func preferred(eps []Endpoint, i int) []int {
	var js []int
	for j, e := range eps[:i] {
		if e.Transport != eps[i].Transport {
			js = append(js, j)
		}
	}
	return js
}

// promotion is a link to an earlier endpoint that proved itself; a zero
// one is none.
type promotion struct {
	link     *link
	endpoint int
}

// notNeeded is why prefer closes a link it dialed.
const notNeeded = "no longer needed (dialing stopped)"

// hold keeps l, dialed to endpoint i of eps, until it dies. While the link
// it holds is up on a fallback endpoint, the earlier ones are dialed in
// the background (prefer); once one's link proves itself, traffic moves to
// it make before break (handOver) and hold keeps that link instead. If
// the fallback dies while a candidate is up but still on probation, the
// candidate takes over at once. hold pulls the held link's health from
// its transport every lossTuning.sample, and closes it if the transport
// reports it down (a handOver or a try blocks those pulls while it runs).
// While the link sends data, its outer connection's loss is judged
// (lossWatch), and a lossy one its transport reports degraded is replaced
// by a fresh connection to the same endpoint if that resends clearly less
// (redialLossy), within rd's waits and cap. A try stops prefer first,
// closing a candidate it may have up without a strike, and prefer starts
// over once the try ends. When a held link dies, hold returns the
// endpoint to dial next: the first, or, after a moved link died young,
// the one it replaced; when it closed a link reported down, holdDown and
// that link's endpoint, which the dial loop counts as a failed dial.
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

// checkHeld samples l, the link hold holds, on watch's tick and pulls its
// health: it closes l if its transport reports it down, and reports
// whether to try a redial for loss: the meter's run calls for one and the
// transport reports l degraded. The verdict rests on the same reads as
// the meter's run, which still sets the waits and the judge's baseline
// until TP-323 drops the meter (docs/design/link-health.md).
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

// rewatch stops w and starts a watch for the link hold took on: the
// meter's run starts over, the links' meters go on.
func (n *Node) rewatch(w *lossWatch, rd *redials) *lossWatch {
	w.stop()
	rd.reset()
	return n.watchLoss()
}

// preferRun is one prefer running beside a held link. A nil one runs
// nothing.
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

// found delivers prefer's link once it proved itself; never for a nil run.
func (run *preferRun) found() <-chan promotion {
	if run == nil {
		return nil
	}
	return run.result
}

// orphaned tells prefer that the link it would replace closed, and
// returns its candidate if one was up: prefer hands that over without the
// rest of its proof, and gives up a dial still waiting for an answer, so
// the link is redialed no later than if prefer hadn't run.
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

// stop ends prefer and closes its candidate.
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

// prefer dials the endpoints js of eps in priority order, a round after
// each wait (the first given, then doubling within Options.PreferRetry,
// each spread by jitter), until one's link stays up for
// Options.PreferProof, and returns it. Once orphaned (a child of ctx)
// ends, it returns a candidate that is up at once, gives up a dial that
// isn't, and starts no other. It returns none once ctx ends.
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

// tryPreferred dials ep, endpoint j of id's link, and returns its link once
// it has been up for Options.PreferProof, or once orphaned ends while it
// is up; nil if it didn't come up within DialTimeout or before orphaned
// ended, closed, or ctx ended (it is closed then).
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

// handover is how handOver ended.
type handover int

const (
	handedOver      handover = iota // the old link is retired or died: nl carries on
	handedBack                      // nl died young, or its judge kept the old link: that carries on
	handoverStopped                 // ctx ended first: nothing was closed
)

// keepFallback is how long a link that traffic moved off stays open: while
// the move is young (youngFor), capped at maxKeep.
func (n *Node) keepFallback() time.Duration {
	return min(youngFor*n.opts.PreferProof, maxKeep)
}

// settleEvery is how often a hand-over looks for the far end's packets on
// the link that won (settle), and settleQuiet the least it waits for the
// loser's to stop.
const (
	settleEvery = 20 * time.Millisecond
	settleQuiet = 50 * time.Millisecond
)

// handOver moves the neighbor's traffic from old to its successor nl,
// make before break: both ends send on nl at once (neighbor.promote).
// old stays open, idle but probed, so what the far end sent on it before
// it followed is still read; its health, no longer pulled, is cleared. If nl closes first, old takes the traffic
// back: a move that dies young costs a hand-back, not a dead link.
//
// With no judge (a return to a preferred endpoint), old closes
// keepFallback after the move, with a close notice. With one (a
// loss-driven redial), old stays open until j decides: if nl carries on,
// or j's trial ends undecided, old is retired once settled (settle);
// if not, old takes the traffic back and nl is retired once settled.
// j's verdict is notATry if old closed first, and noBetter if nl closed
// before the traffic settled on it, judged better or not.
func (n *Node) handOver(ctx context.Context, old, nl *link, j *judge) handover {
	nb := nl.nb
	nb.promote(nl, old)
	// Its verdict was pulled while it carried; the status shows none on a
	// link the traffic left.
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

// settled is how a hand-over to nl ended once settle left carrier
// carrying the traffic (nil: ctx ended).
func (n *Node) settled(carrier, nl *link) handover {
	switch carrier {
	case nil:
		return handoverStopped
	case nl:
		return handedOver
	}
	return handedBack
}

// settle keeps loser open, idle, after the traffic moved to winner at
// since, until the far end is seen sending on winner (its packets' last
// link), no packet of the far end's has come on loser for twice winner's
// round trip (settleQuiet at least), for what it sent there before or
// had queued, and loser has written what was queued on it (its close
// notice would go first); or until keepFallback after since. Then it
// retires loser for why. It returns the link that carries on: winner, or, if
// winner closes first, loser, which takes the traffic back; winner if
// loser closes first; nil if ctx ends.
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
