package path

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// checkEvery is how often a carrying link's health is asked and a better
	// connection looked for.
	checkEvery = 2 * time.Second
	// overlap is how long the old connection stays open after the traffic moved:
	// longer than a busy link needs to notice that it is dead.
	overlap = 10 * time.Second
	// An endpoint that failed waits coolMin, doubled for each failure in a row up to
	// coolMax. Carrying for coolMax ends the row.
	coolMin = 2 * time.Second
	coolMax = 5 * time.Minute
	// lastResortRetry is the longest wait after a dial that failed while a last
	// resort carries traffic: with its spread, the dial and the check at most a
	// minute from one try to the next.
	lastResortRetry = 40 * time.Second
	// previousEndsEarly is how long before its end a previous credential is no
	// longer used: its link moves while the far end still has it.
	previousEndsEarly = time.Minute
)

const (
	defaultLossRedialMinWait  = 2 * time.Minute
	defaultLossRedialsPerHour = 4
)

// LossRedial limits how often a degraded link is replaced by a fresh one to the
// same endpoint. Zero values are the defaults.
type LossRedial struct {
	Off        bool
	MinWait    time.Duration // between two (default 2 minutes)
	MaxPerHour int           // default 4
}

func (r LossRedial) withDefaults() LossRedial {
	if r.MinWait <= 0 {
		r.MinWait = defaultLossRedialMinWait
	}
	if r.MaxPerHour <= 0 {
		r.MaxPerHour = defaultLossRedialsPerHour
	}
	return r
}

// jitter keeps a device's dials from a rhythm an observer could match.
func jitter(d time.Duration) time.Duration {
	if d < 4 {
		return d
	}
	return d - d/4 + rand.N(d/2) //nolint:gosec // timing spread, not a secret
}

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

	// Only the loop touches these.
	cooldowns []cooldown // per endpoint
	failures  int        // dials in a row that failed with nothing carrying
	redialed  []int64    // when, the last hour's, each up to a quarter of MinWait late
}

type cooldown struct {
	failures int // in a row
	until    int64
	soon     int64 // until, while a last resort carries traffic
}

func (n *Node) startDial(id NodeID, eps []Endpoint) *dialLoop {
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialLoop{
		node: n, id: id, endpoints: eps, ctx: ctx, stop: cancel, started: n.now(),
		cooldowns: make([]cooldown, len(eps)),
	}
	n.spawn(d.run)
	return d
}

func (d *dialLoop) run() {
	o := &d.node.opts
	backoff, at := o.RedialMin, 0
	for d.ctx.Err() == nil {
		l, err := d.open(d.ctx, at)
		if err == nil {
			at = d.after(d.carry(l))
			backoff, d.failures = o.RedialMin, 0
		}
		wait := jitter(backoff)
		if err != nil && d.ctx.Err() == nil {
			d.failed.Store(true)
			level := slog.LevelDebug
			if d.failures++; d.failures == 1 {
				level = slog.LevelInfo
			}
			o.Log.Log(d.ctx, level, "dial failed", "neighbor", d.id, "transport", d.endpoints[at].Transport, "endpoint", at,
				"failures", d.failures, "retry_in", wait, "err", redact(err))
			backoff = min(2*backoff, o.RedialMax)
			// Every endpoint in turn, cooling down or not: nothing carries.
			at = (at + 1) % len(d.endpoints)
		}
		select {
		case <-d.ctx.Done():
		case <-time.After(wait):
		}
	}
}

// open returns a link to endpoint i that was answered. If ctx ends just as it is,
// the link is the caller's all the same. The previous credential gets a dial of its
// own at once where the far end refused the current one. Silence is more often a
// blocked path, so the other endpoints go first.
func (d *dialLoop) open(ctx context.Context, i int) (*link, error) {
	ep, start := d.endpoints[i], d.node.now()
	l, err := d.dial(ctx, i, ep.Config)
	if err == nil {
		return l, nil
	}
	silent := d.node.now()-start >= int64(d.timeout(ep))
	if ctx.Err() != nil || silent && d.failures < len(d.endpoints)-1 || time.Until(ep.PreviousUntil) <= previousEndsEarly {
		return nil, err
	}
	l, perr := d.dial(ctx, i, ep.Previous)
	if perr != nil {
		return nil, errors.Join(err, perr)
	}
	l.until = ep.PreviousUntil
	return l, nil
}

func (d *dialLoop) timeout(ep Endpoint) time.Duration {
	return d.node.opts.DialTimeout + d.node.delay(ep.Transport, ep.Config.Shaping)
}

func (d *dialLoop) lastResort(i int) bool {
	return d.node.opts.Traits(d.endpoints[i].Transport).LastResort
}

func (d *dialLoop) dial(ctx context.Context, i int, cfg transport.DialConfig) (*link, error) {
	n, ep := d.node, d.endpoints[i]
	dctx, cancel := context.WithTimeout(ctx, d.timeout(ep))
	defer cancel()
	tl, err := ep.Dialer.Dial(dctx, ep.Address, cfg)
	if err != nil {
		return nil, err
	}
	l := n.addLink(transport.Identity{Node: d.id}, tl, true, ep.Transport, i, cfg.Shaping)
	select {
	case <-l.upCh:
	case <-l.done: // at the latest timeout from now
	case <-ctx.Done():
	}
	if !l.up() {
		l.close(noLongerDialed, nil)
		return nil, errors.New("the link closed before it was answered")
	}
	return l, nil
}

const noLongerDialed = "no longer needed (the table changed, the node stopped, or the link it was to replace closed)"

// after is the endpoint to dial once the link on i died: the next in the map's
// order that isn't cooling down, a last resort only after all others, or else the
// first to be done, i included.
func (d *dialLoop) after(i int) int {
	now, count := d.node.now(), len(d.endpoints)
	first := i
	for _, last := range []bool{false, true} {
		for k := 1; k < count; k++ {
			j := (i + k) % count
			if d.lastResort(j) != last {
				continue
			}
			if now >= d.cooldowns[j].until {
				return j
			}
			if d.cooldowns[j].until < d.cooldowns[first].until {
				first = j
			}
		}
	}
	return first
}

// cool: endpoint i failed.
func (d *dialLoop) cool(i int) {
	c := &d.cooldowns[i]
	wait := min(coolMin<<min(c.failures, 10), coolMax)
	c.failures++
	c.until = d.node.now() + int64(jitter(wait))
	c.soon = c.until
}

// carry keeps the traffic on l, or on what replaces it, until that link closes,
// and returns the endpoint it was on. No link of the loop's is open then.
func (d *dialLoop) carry(l *link) int {
	check := time.NewTimer(jitter(checkEvery))
	defer check.Stop()
	for {
		select {
		case <-l.done:
			d.cool(l.endpoint)
			return l.endpoint
		case <-d.ctx.Done():
			l.close(noLongerDialed, nil)
			return l.endpoint
		case <-check.C:
		}
		if d.node.now()-l.upSince.Load() >= int64(coolMax) {
			d.cooldowns[l.endpoint].failures = 0
		}
		h := l.pullHealth()
		if h.Health == transport.Down {
			l.close("its transport reports it "+h.String(), nil)
			continue
		}
		if !l.until.IsZero() && time.Until(l.until) <= previousEndsEarly {
			old := l
			if l = d.move(old, old.endpoint, "its previous credential ends"); l == old {
				l.close("its previous credential ended", nil)
			}
		} else if i, why := d.better(l, h); why != "" {
			l = d.move(l, i, why)
		}
		check.Reset(jitter(checkEvery))
	}
}

// better picks the endpoint to replace l from, and says why; "" keeps l. An
// earlier endpoint of l's own transport is left out: both links may share the far
// end's listener and the credential, and a datagram listener keeps one link per
// credential.
func (d *dialLoop) better(l *link, h transport.Report) (int, string) {
	now := d.node.now()
	// Only while it carries packets: nobody gains by dials on an idle phone.
	hurry := l.carried.Swap(false) && d.lastResort(l.endpoint)
	for i, e := range d.endpoints[:l.endpoint] {
		c := d.cooldowns[i]
		if e.Transport != l.transport && (now >= c.until || hurry && now >= c.soon) {
			return i, "back to a preferred endpoint"
		}
	}
	o := d.node.opts.LossRedial[l.transport].withDefaults()
	if h.Health != transport.Degraded || o.Off {
		return 0, ""
	}
	d.redialed = slices.DeleteFunc(d.redialed, func(at int64) bool { return now-at >= int64(time.Hour) })
	if k := len(d.redialed); k >= o.MaxPerHour || k > 0 && now-d.redialed[k-1] < int64(o.MinWait) {
		return 0, ""
	}
	d.redialed = append(d.redialed, now+rand.N(int64(o.MinWait)/4+1)) //nolint:gosec // timing spread, not a secret
	d.redials.Add(1)
	return l.endpoint, "the old connection was " + h.String()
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
		d.cool(i)
		// Not after a connection that came up and died: it would swing.
		d.cooldowns[i].soon = min(d.cooldowns[i].until, n.now()+int64(jitter(lastResortRetry)))
		n.opts.Log.Debug("link kept: no new connection", append(old.logAttrs(n.now()), "to_endpoint", i, "why", why, "err", redact(err))...)
		return old
	}
	old.nb.moveTo(l, old)
	n.opts.Log.Info("link moved", append(l.logAttrs(n.now()), "from_transport", old.transport, "from_endpoint", old.endpoint, "from_local_port", old.localPort, "why", why)...)
	// What is still on its way over a slow link arrives.
	t := time.NewTimer(overlap + time.Duration(max(old.delay, l.delay)))
	defer t.Stop()
	select {
	case <-t.C:
	case <-l.done:
	case <-old.done:
	case <-d.ctx.Done():
		old.close(noLongerDialed, nil)
	}
	if l.closed() && old.up() {
		d.cool(i)
		old.nb.moveTo(old, l)
		n.opts.Log.Info("link moved back: the new connection closed", append(old.logAttrs(n.now()), "to_endpoint", i)...)
		return old
	}
	old.retire("the traffic moved to another connection")
	return l
}
