package path

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path/decide"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// checkEvery is how often a carrying link's health is asked and a better
	// connection looked for.
	checkEvery = 2 * time.Second
	// overlap is how long the old connection stays open after the traffic moved:
	// longer than a busy link needs to notice that it is dead, but for its
	// transport's wakeup limit, which is added.
	overlap = 10 * time.Second
	// previousEndsEarly is how long before its end a previous credential is no
	// longer used: its link moves while the far end still has it.
	previousEndsEarly = time.Minute
)

type LossRedial = decide.LossRedial

func jitter(d time.Duration) time.Duration { return decide.Rand(rand.Int64N).Jitter(d) }

// dialLoop keeps one link to a dialed neighbor carrying its traffic (doc.go,
// "Switching").
type dialLoop struct {
	node      *Node
	id        NodeID
	nb        *neighbor
	endpoints []Endpoint
	ctx       context.Context
	stop      context.CancelFunc
	redials   atomic.Uint64 // fresh connections dialed for a degraded one
	replaced  atomic.Bool   // by a loop that takes over the link
	left      chan *link    // to that loop: the link, if one carried; closed as this one ends

	suspending
	hurrying

	// Only the loop touches these.
	choice *decide.Endpoints
	last   State // of the link between two dials
}

// startDial's loop takes over the link of before, if any, which ends.
func (n *Node) startDial(to Link, before *dialLoop) *dialLoop {
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialLoop{
		node: n, id: to.Node, endpoints: to.Endpoints, ctx: ctx, stop: cancel, last: NeverUsed,
		left: make(chan *link, 1), hurrying: hurrying{hurry: make(chan struct{}, 1)},
	}
	d.begin(to, before, n.sinceStart())
	var transports []string
	for _, e := range to.Endpoints {
		transports = append(transports, e.Transport)
	}
	d.choice = decide.NewEndpoints(transports, decide.Redial{Min: n.opts.RedialMin, Max: n.opts.RedialMax}, rand.Int64N)
	n.nmu.Lock()
	d.nb = n.neighborLocked(transport.Identity{Node: d.id})
	n.nmu.Unlock()
	d.nb.dialedBy(d, Connecting) // unless the loop says at once that it waits
	if before != nil {
		before.replaced.Store(true)
		before.stop()
	}
	n.spawn(func() { d.run(before) })
	return d
}

// takeOver returns the link before carried the traffic on, nil without one.
func (d *dialLoop) takeOver(before *dialLoop) *link {
	if before == nil {
		return nil
	}
	l := <-before.left
	d.last = before.last
	if l == nil {
		return nil
	}
	used := before.endpoints[l.endpoint.Load()]
	i := slices.IndexFunc(d.endpoints, func(e Endpoint) bool { return sameEndpoint(e, used) })
	if i < 0 {
		d.last = NeverUsed
		l.close(noLongerDialed, nil)
		return nil
	}
	l.endpoint.Store(int32(i)) //nolint:gosec // a map's list is short
	d.node.linksChanged()
	return l
}

func (d *dialLoop) run(before *dialLoop) {
	defer close(d.left)
	defer d.dialEnded()
	at := 0
	hurried := false // the latest wait was cut short by a refresh
	// A link taken over is checked at once: a preferred endpoint may be tried.
	l, check := d.takeOver(before), time.Duration(0)
	on := d.node.network.Load()
	for l != nil || d.wanted() && d.online() {
		if now := d.node.network.Load(); now != on {
			on = now
			d.choice.Moved()
			hurried = false
		}
		var err error
		if l == nil {
			// A packet that wakes the loop doesn't end an endpoint's interval; a refresh does.
			if due, wait := d.choice.Due(at, d.node.now(), 0); !hurried {
				select {
				case <-d.ctx.Done():
				case <-d.hurry:
					due, hurried = at, true
				case <-time.After(wait):
				}
				at = due
			}
			if l, err = d.open(d.ctx, at); err != nil && on.Err() == nil && d.ctx.Err() == nil {
				d.dialFailed(err)
			} else if err != nil {
				d.notDialed()
			}
			d.dialEnded()
			check = jitter(checkEvery)
		}
		var next int
		var wait time.Duration
		if err == nil {
			hurried = false
			ended, suspended := d.carry(l, check)
			l = nil
			next, wait = d.choice.LinkEnded(ended, d.node.now())
			if suspended {
				d.last = Suspended
				at = ended
				d.node.endSessions(d)
				continue
			}
			if on.Err() != nil {
				at = ended
				continue
			}
		} else if on.Err() != nil {
			continue
		} else if next, wait = d.choice.DialFailed(at, d.node.now()); d.ctx.Err() == nil {
			level := slog.LevelDebug
			if d.choice.Failures == 1 {
				level = slog.LevelInfo
			}
			d.node.opts.Log.Log(d.ctx, level, "dial failed", "neighbor", d.id, "transport", d.endpoints[at].Transport, "endpoint", at,
				"failures", d.choice.Failures, "retry_in", wait, "err", redact.Error(err))
		}
		first := 0
		if hurried { // so to refresh over and over goes around all the endpoints
			first = (at + 1) % len(d.endpoints)
		}
		at, hurried = next, false
		select {
		case <-d.ctx.Done():
		case <-on.Done():
		case <-d.hurry:
			at, hurried = first, true
		case <-time.After(wait):
		}
		if d.viaTunnel && !hurried {
			// The dial itself may have made traffic. What is still going on says so at once.
			d.traffic.Store(0)
		}
	}
}

// open returns a link to endpoint i that was answered. If ctx ends just as it is,
// the link is the caller's all the same. The previous credential gets a dial of its
// own at once where the far end refused the current one. Silence is more often a
// blocked path, so the other endpoints go first.
func (d *dialLoop) open(ctx context.Context, i int) (*link, error) {
	ep, start := d.endpoints[i], d.node.now()
	d.choice.Dialed(i, start, d.node.linkSettings.Load().redialInterval)
	if d.last != Down {
		d.tell(Connecting)
	}
	l, err := d.dial(ctx, i, ep.Config)
	if err == nil {
		d.down.Store(false)
		return l, nil
	}
	silent := d.node.now()-start >= int64(d.node.dialTimeout(ep.Transport))
	if ctx.Err() != nil || silent && !d.choice.OthersFailed() || time.Until(ep.PreviousUntil) <= previousEndsEarly {
		return nil, err
	}
	l, perr := d.dial(ctx, i, ep.Previous)
	if perr != nil {
		return nil, errors.Join(err, perr)
	}
	l.until = ep.PreviousUntil
	d.down.Store(false)
	return l, nil
}

func (d *dialLoop) dial(ctx context.Context, i int, cfg transport.DialConfig) (*link, error) {
	n, ep := d.node, d.endpoints[i]
	answer := n.dialTimeout(ep.Transport)
	limit := answer
	if s, ok := ep.Dialer.(transport.SlowDialer); ok {
		limit = max(limit, s.DialTimeout())
	}
	d.dialTakes.Store(int64(limit + answer))
	dctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	on := n.network.Load()
	defer context.AfterFunc(on, cancel)()
	tl, err := ep.Dialer.Dial(dctx, ep.Address, cfg)
	if err != nil {
		return nil, err
	}
	l := n.addLink(transport.Identity{Node: d.id}, tl, true, ep.Transport, i, cfg.Shaping)
	if n.network.Load() != on { // Moved may not have seen it
		l.close(networkChanged, nil)
	}
	select {
	case <-l.upCh:
	case <-l.done: // at the latest dialTimeout from now
	case <-ctx.Done():
	}
	if !l.up() {
		l.close(noLongerDialed, nil)
		return nil, errNotAnswered
	}
	return l, nil
}

var errNotAnswered = errors.New("the link closed before it was answered")

const noLongerDialed = "no longer needed (the table changed, the node stopped, or the link it was to replace closed)"

// carry keeps the traffic on l, or on what replaces it, until that link closes or
// goes to the loop that replaces this one, and returns the endpoint it was on and
// whether it was suspended. No link of the loop's is open then, but one saying goodbye.
// first is the wait before the first check.
func (d *dialLoop) carry(l *link, first time.Duration) (endpoint int, suspended bool) {
	d.last = Down
	check := time.NewTimer(first)
	defer check.Stop()
	for {
		select {
		case <-l.done:
			i := int(l.endpoint.Load())
			if l.leaving.Load() {
				return i, true
			}
			if s, ok := l.tl.(transport.Suspender); ok && !s.MaySuspend() {
				d.traffic.CompareAndSwap(0, d.node.sinceStart()) // it was to stay: dial again
			}
			d.choice.Cool(i, d.node.now())
			return i, false
		case <-d.ctx.Done():
			i := int(l.endpoint.Load())
			if d.replaced.Load() {
				d.left <- l
			} else {
				l.close(noLongerDialed, nil)
			}
			return i, false
		case <-check.C:
		}
		if d.quiet() && d.suspend(l, check) {
			return int(l.endpoint.Load()), true
		}
		at := int(l.endpoint.Load())
		d.choice.Carried(at, time.Duration(d.node.now()-l.upSince.Load()))
		h := l.pullHealth()
		if h.Health == transport.Down {
			l.nb.fails(l, FailureGivenUp)
			l.close("its transport reports it "+h.String(), nil)
			continue
		}
		now := d.node.now()
		if !l.until.IsZero() && time.Until(l.until) <= previousEndsEarly {
			old := l
			if l = d.move(old, at, "its previous credential ends"); l == old && d.ctx.Err() == nil {
				l.close("its previous credential ended", nil)
			}
		} else if i, ok := d.choice.Preferred(at, now); ok {
			l = d.move(l, i, "back to a preferred endpoint")
		} else if h.Health == transport.Degraded && d.choice.Replace(d.node.linkSettings.Load().links[l.transport].LossRedial, now) {
			d.redials.Add(1)
			l = d.move(l, at, "the old connection was "+h.String())
		}
		check.Reset(jitter(checkEvery))
	}
}

// move opens a link to endpoint i, moves the traffic to it and closes old after
// the overlap. It returns the link that carries on: old if the new one didn't
// come up or closed within the overlap.
func (d *dialLoop) move(old *link, i int, why string) *link {
	n := d.node
	ctx, cancel := context.WithCancel(d.ctx)
	defer cancel()
	// With nothing carrying, a dial that may hang must not hold up the next one.
	n.spawn(func() {
		select {
		case <-old.done:
			cancel()
		case <-ctx.Done():
		}
	})
	l, err := d.open(ctx, i)
	if err != nil {
		// Also when old's death ended the dial: one still under way then mostly
		// hangs, and with no wait it could be the next dial.
		d.choice.Cool(i, d.node.now())
		n.opts.Log.Debug("link kept: no new connection", append(old.logAttrs(n.now()), "to_endpoint", i, "why", why, "err", redact.Error(err))...)
		return old
	}
	d.dialEnded()
	old.nb.moveTo(l, old)
	n.opts.Log.Info("link moved", append(l.logAttrs(n.now()), "from_transport", old.transport, "from_endpoint", old.endpoint.Load(), "from_local_port", old.localPort, "why", why)...)
	t := time.NewTimer(overlap + n.wakeupLimit(l.transport))
	defer t.Stop()
	select {
	case <-t.C:
	case <-l.done:
	case <-old.done:
	case <-d.ctx.Done():
		old.close(noLongerDialed, nil)
	}
	if l.closed() && old.up() {
		d.choice.Cool(i, d.node.now())
		old.nb.moveTo(old, l)
		n.opts.Log.Info("link moved back: the new connection closed", append(old.logAttrs(n.now()), "to_endpoint", i)...)
		return old
	}
	old.retire("the traffic moved to another connection")
	return l
}
