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
	// quietAfter is how long after the last traffic a link on demand is closed.
	quietAfter = 3 * time.Minute
)

type LossRedial = decide.LossRedial

func jitter(d time.Duration) time.Duration { return decide.Rand(rand.Int64N).Jitter(d) }

// dialLoop keeps one link to a dialed neighbor carrying its traffic (doc.go,
// "Switching").
type dialLoop struct {
	node      *Node
	id        NodeID
	endpoints []Endpoint
	ctx       context.Context
	stop      context.CancelFunc
	started   int64         // n.now() when the loop started
	failed    atomic.Bool   // a dial attempt has failed since started
	redials   atomic.Uint64 // fresh connections dialed for a degraded one
	replaced  atomic.Bool   // by a loop that takes over the link
	left      chan *link    // to that loop: the link, if one carried; closed as this one ends

	onDemand bool
	traffic  atomic.Int64  // when the latest was (0: none yet)
	wake     chan struct{} // there was some

	choice *decide.Endpoints // only the loop touches it
}

// startDial's loop takes over the link of before, if any, which ends.
func (n *Node) startDial(to Link, before *dialLoop) *dialLoop {
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialLoop{
		node: n, id: to.Node, endpoints: to.Endpoints, ctx: ctx, stop: cancel, started: n.now(),
		onDemand: to.OnDemand, wake: make(chan struct{}, 1), left: make(chan *link, 1),
	}
	var transports []string
	for _, e := range to.Endpoints {
		transports = append(transports, e.Transport)
	}
	d.choice = decide.NewEndpoints(transports, decide.Redial{Min: n.opts.RedialMin, Max: n.opts.RedialMax}, rand.Int64N)
	if before != nil {
		d.failed.Store(before.failed.Load())
		before.replaced.Store(true)
		before.stop()
	}
	n.spawn(func() { d.run(before) })
	return d
}

// sawTraffic: WireGuard messages with a packet in them went to peer or came from it, or
// no way was left for one that asks for an answer.
func (n *Node) sawTraffic(peer NodeID, now int64) {
	d := (*n.onDemand.Load())[peer]
	if d == nil {
		return
	}
	d.traffic.Store(now)
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *dialLoop) quiet() bool {
	at := d.traffic.Load()
	return d.onDemand && (at == 0 || d.node.now()-at >= int64(quietAfter))
}

// wanted waits until the link is; false once the loop is stopped.
func (d *dialLoop) wanted() bool {
	for d.ctx.Err() == nil && d.quiet() {
		select {
		case <-d.ctx.Done():
		case <-d.wake:
		}
	}
	return d.ctx.Err() == nil
}

// takeOver returns the link before carried the traffic on, nil without one.
func (d *dialLoop) takeOver(before *dialLoop) *link {
	if before == nil {
		return nil
	}
	l := <-before.left
	if l == nil {
		return nil
	}
	used := before.endpoints[l.endpoint.Load()]
	i := slices.IndexFunc(d.endpoints, func(e Endpoint) bool { return sameEndpoint(e, used) })
	if i < 0 {
		l.close(noLongerDialed, nil)
		return nil
	}
	l.endpoint.Store(int32(i)) //nolint:gosec // a map's list is short
	d.node.linksChanged()
	return l
}

func (d *dialLoop) run(before *dialLoop) {
	defer close(d.left)
	at := 0
	// A link taken over is checked at once: a preferred endpoint may be tried.
	l, check := d.takeOver(before), time.Duration(0)
	for l != nil || d.wanted() {
		var err error
		if l == nil {
			l, err = d.open(d.ctx, at)
			check = jitter(checkEvery)
		}
		var next int
		var wait time.Duration
		if err == nil {
			ended := d.carry(l, check)
			next, wait = d.choice.LinkEnded(ended, d.node.now())
			l = nil
		} else if next, wait = d.choice.DialFailed(at, d.node.now()); d.ctx.Err() == nil {
			d.failed.Store(true)
			level := slog.LevelDebug
			if d.choice.Failures == 1 {
				level = slog.LevelInfo
			}
			d.node.opts.Log.Log(d.ctx, level, "dial failed", "neighbor", d.id, "transport", d.endpoints[at].Transport, "endpoint", at,
				"failures", d.choice.Failures, "retry_in", wait, "err", redact.Error(err))
		}
		at = next
		select {
		case <-d.ctx.Done():
		case <-time.After(wait):
		}
		// The dial itself may have made traffic, by asking the far end through the
		// tunnel. What is still going on says so at once.
		d.traffic.Store(0)
	}
}

// open returns a link to endpoint i that was answered. If ctx ends just as it is,
// the link is the caller's all the same. The previous credential gets a dial of its
// own at once where the far end refused the current one. Silence is more often a
// blocked path, so the other endpoints go first.
func (d *dialLoop) open(ctx context.Context, i int) (*link, error) {
	ep, start := d.endpoints[i], d.node.now()
	d.choice.Dialed(i, start, d.node.linkSettings.Load().redialInterval)
	l, err := d.dial(ctx, i, ep.Config)
	if err == nil {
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
	return l, nil
}

func (d *dialLoop) dial(ctx context.Context, i int, cfg transport.DialConfig) (*link, error) {
	n, ep := d.node, d.endpoints[i]
	limit := n.dialTimeout(ep.Transport)
	if s, ok := ep.Dialer.(transport.SlowDialer); ok {
		limit = max(limit, s.DialTimeout())
	}
	dctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tl, err := ep.Dialer.Dial(dctx, ep.Address, cfg)
	if err != nil {
		return nil, err
	}
	l := n.addLink(transport.Identity{Node: d.id}, tl, true, ep.Transport, i, cfg.Shaping)
	select {
	case <-l.upCh:
	case <-l.done: // at the latest dialTimeout from now
	case <-ctx.Done():
	}
	if !l.up() {
		l.close(noLongerDialed, nil)
		return nil, errors.New("the link closed before it was answered")
	}
	return l, nil
}

const noLongerDialed = "no longer needed (the table changed, the node stopped, or the link it was to replace closed)"

// carry keeps the traffic on l, or on what replaces it, until that link closes or
// goes to the loop that replaces this one, and returns the endpoint it was on. No
// link of the loop's is open then. first is the wait before the first check.
func (d *dialLoop) carry(l *link, first time.Duration) int {
	check := time.NewTimer(first)
	defer check.Stop()
	for {
		select {
		case <-l.done:
			i := int(l.endpoint.Load())
			d.choice.Cool(i, d.node.now())
			return i
		case <-d.ctx.Done():
			i := int(l.endpoint.Load())
			if d.replaced.Load() {
				d.left <- l
			} else {
				l.close(noLongerDialed, nil)
			}
			return i
		case <-check.C:
		}
		if d.quiet() {
			l.retire("there was no traffic")
			<-l.done
			return len(d.endpoints) - 1 // the next link starts from the first
		}
		at := int(l.endpoint.Load())
		d.choice.Carried(at, time.Duration(d.node.now()-l.upSince.Load()))
		h := l.pullHealth()
		if h.Health == transport.Down {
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
