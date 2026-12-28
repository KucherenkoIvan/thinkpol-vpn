package path

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path/decide"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Suspended links: doc.go has the rules.
const (
	// goodbyeFor is how long the far end has to answer a goodbye, and goodbyeAgain how
	// long before it is taken for lost, if the link's own answers don't take longer.
	goodbyeFor   = 2 * time.Second
	goodbyeAgain = 600 * time.Millisecond
	// sleptFor is how far the wall clock runs ahead of the monotonic one, which stands
	// still while the machine sleeps, before it counts as having slept.
	sleptFor = 10 * time.Second
	// maxWaiting is per peer, in messages.
	maxWaiting = 128
)

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// suspending is a dial loop's.
type suspending struct {
	suspends bool
	// viaTunnel: its dials ask the far end through the tunnel (transport.SlowDialer).
	viaTunnel bool
	traffic   atomic.Int64  // when the latest was, by Node.sinceStart (0: none since it was quiet)
	wake      chan struct{} // there was some
	down      atomic.Bool   // the latest dial failed
	waits     atomic.Bool   // for traffic, with no link open, whatever became of the last
	// kept is how long a link without traffic is kept while the machine rests.
	kept atomic.Int64
	// dialTakes is how long the latest dial may take until its link is answered.
	dialTakes atomic.Int64
}

// begin counts a new link as wanted, so that connecting shows whether it can be had.
func (s *suspending) begin(to Link, before *dialLoop, now int64) {
	s.suspends, s.wake = to.Suspends, make(chan struct{}, 1)
	s.viaTunnel = slices.ContainsFunc(to.Endpoints, func(e Endpoint) bool { _, ok := e.Dialer.(transport.SlowDialer); return ok })
	s.kept.Store(int64(decide.KeptResting))
	if before != nil && before.suspends {
		s.traffic.Store(before.traffic.Load())
	} else if !s.viaTunnel || before != nil {
		s.traffic.Store(now)
	}
}

// quiet: there was no traffic for as long as a link is kept. Only new traffic ends that.
func (d *dialLoop) quiet() bool {
	at := d.traffic.Load()
	return d.suspends && decide.Quiet(d.node.sinceStart(), at, d.node.rests.Load(), time.Duration(d.kept.Load())) &&
		d.traffic.CompareAndSwap(at, 0)
}

// wanted waits until the link is; false once the loop is stopped.
func (d *dialLoop) wanted() bool {
	if d.ctx.Err() != nil || !d.quiet() {
		return d.ctx.Err() == nil
	}
	since := d.node.sinceStart()
	d.tell(d.last)
	for d.ctx.Err() == nil && d.quiet() {
		d.waits.Store(true)
		d.node.checkRested()
		select {
		case <-d.ctx.Done():
		case <-d.wake:
		}
	}
	d.waits.Store(false)
	d.kept.Store(int64(decide.KeptNext(time.Duration(d.kept.Load()), time.Duration(d.node.sinceStart()-since))))
	return d.ctx.Err() == nil
}

// notDialed: the dial was given up, or waits for a network.
func (d *dialLoop) notDialed() {
	if d.last == Suspended {
		d.tell(Suspended)
	} else {
		d.tell(Down)
	}
}

func (d *dialLoop) dialFailed(err error) {
	why := FailureUnreachable
	switch {
	case errors.Is(err, transport.ErrRefused):
		why = FailureRefused
	case errors.Is(err, errNotAnswered) || errors.Is(err, context.DeadlineExceeded):
		why = FailureNoAnswer
	}
	d.down.Store(true)
	d.last = Down
	d.nb.dialFailed(d, why)
	d.node.linksChanged()
}

// suspend says goodbye on l and returns once it is closed, or there is traffic for a new
// link; false, with l carrying on, if its transport refuses or a packet was quicker. A
// packet's sender notes the traffic, then looks whether l is up: so either this sees the
// traffic, or the sender sees that l is leaving and the packet waits. again is a timer
// that nobody waits for.
func (d *dialLoop) suspend(l *link, again *time.Timer) bool {
	if s, ok := l.tl.(transport.Suspender); ok && !s.MaySuspend() {
		return false
	}
	if !l.leave() {
		return true // noticeSleep closes it
	}
	if !d.quiet() {
		l.leaving.Store(false)
		l.nb.settle()
		d.node.release(l)
		return false
	}
	l.lmu.Lock()
	lost := max(goodbyeAgain, time.Duration(l.lv.R()))
	l.lmu.Unlock()
	l.closeWithin(goodbyeFor, "suspended: there was no traffic")
	// Behind the packets that are still queued.
	bye := func() bool {
		again.Reset(lost)
		return l.enqueue(l.queue, notice(flagClosing|flagSuspending), &l.queueFull, &l.node.counters.queueFull)
	}
	if !bye() {
		l.close(l.closeReason(), nil)
	}
	for d.ctx.Err() == nil && d.quiet() && !l.closed() {
		select {
		case <-d.ctx.Done():
		case <-l.done:
		case <-d.wake:
		case <-again.C:
			bye()
		}
	}
	return true
}

// farEndSuspends answers a goodbye, or the far end of a datagram link wouldn't know that
// it came.
func (l *link) farEndSuspends() {
	l.leave()
	l.closeWithin(decide.CloseGrace, "the far end suspended it")
	if !l.enqueue(l.control, notice(flagClosing|flagSuspending), &l.queueFull, &l.node.counters.queueFull) {
		l.close(l.closeReason(), nil)
	}
}

// suspends reports whether a link that one of ps's packets may take does.
func (n *Node) suspends(ps *peerState) bool {
	loops := *n.loops.Load()
	return slices.ContainsFunc(*ps.hops.Load(), func(h NodeID) bool { return loops[h] != nil && loops[h].suspends })
}

// sawTraffic keeps the links by all of the peer's first hops, and wakes them. packet:
// there was a WireGuard message with a packet in it, either way; else a handshake.
func (n *Node) sawTraffic(ps *peerState, packet bool) {
	loops, hops, now := *n.loops.Load(), *ps.hops.Load(), n.sinceStart()
	for _, h := range hops {
		d := loops[h]
		if d == nil || !d.suspends || d.viaTunnel && !n.LinkUp(h) && !n.mayAsk(h, hops, loops, packet) {
			continue
		}
		d.traffic.Store(now)
		signal(d.wake)
	}
}

// mayAsk: a dial to h that asks the far end goes by the other hops, so it waits for one
// of them, and then for a packet; with none to come it tries without.
func (n *Node) mayAsk(h NodeID, hops []NodeID, loops map[NodeID]*dialLoop, packet bool) bool {
	coming := false
	for _, o := range hops {
		if o == h {
			continue
		}
		if n.LinkUp(o) {
			return packet
		}
		coming = coming || loops[o] != nil && !loops[o].down.Load()
	}
	return !coming
}

// heldPackets are a peer's while no first hop has a link. Under peerState.mu.
type heldPackets struct {
	waiting []queuedFrame
	over    bool // the session was ended, and no link has been up since
}

func (ps *peerState) hold(n *Node, b *[]byte) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	now := n.now()
	limit := n.waitLimit(ps)
	ps.dropLocked(n, func(q queuedFrame) bool { return now-q.at > limit || initiation(*b) && initiation(*q.b) })
	if len(ps.waiting) == maxWaiting {
		oldest := ps.waiting[0]
		ps.dropLocked(n, func(q queuedFrame) bool { return q == oldest })
	}
	ps.waiting = append(ps.waiting, queuedFrame{b: b, at: now})
}

// waitLimit is how long ps's packets wait: as long as the dial they wait for may take.
func (n *Node) waitLimit(ps *peerState) int64 {
	loops, limit := *n.loops.Load(), int64(n.opts.DialTimeout)
	for _, h := range *ps.hops.Load() {
		if d := loops[h]; d != nil {
			limit = max(limit, d.dialTakes.Load())
		}
	}
	return limit
}

func (ps *peerState) dropLocked(n *Node, which func(queuedFrame) bool) {
	ps.waiting = slices.DeleteFunc(ps.waiting, func(q queuedFrame) bool {
		if !which(q) {
			return false
		}
		n.counters.noPath.Add(1)
		putBuf(q.b)
		return true
	})
}

func initiation(f []byte) bool { return wgType(f[HeaderSize:]) == wgInitiation }

// release sends what waits for l, which came up.
func (n *Node) release(l *link) {
	for _, ps := range *n.peers.Load() {
		if ps.has(l.nb.id) {
			ps.release(n, l)
		}
	}
}

// releaseIfUp: a link may have come up while the packets were on their way to wait.
func (n *Node) releaseIfUp(ps *peerState) {
	for _, h := range *ps.hops.Load() {
		if l := n.upLink(h); l != nil {
			ps.release(n, l)
			return
		}
	}
}

// release sends a handshake by every link that comes up until the peer is heard: the
// first may lead to a server with no way to it, and WireGuard's own next try is 5 s away.
// A probe goes along, to find that out and to show the relays the way back.
func (ps *peerState) release(n *Node, l *link) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if len(ps.waiting) == 0 {
		return
	}
	now := n.now()
	var heard int64
	for _, h := range *ps.hops.Load() {
		heard = max(heard, ps.heard(h))
	}
	limit := n.waitLimit(ps)
	ps.dropLocked(n, func(q queuedFrame) bool { return now-q.at > limit })
	ps.waiting = slices.DeleteFunc(ps.waiting, func(q queuedFrame) bool {
		b := q.b
		again := initiation(*b) && heard < q.at
		if again {
			b = getBuf()
			*b = append((*b)[:0], *q.b...)
		}
		if l.send(b) {
			n.counters.sent.Add(1)
		}
		return !again
	})
	ps.over = false
	if hop := ps.chooseHop(n, now, NodeID{}); hop == l.nb.id && (len(*ps.hops.Load()) > 1 || hop != ps.to) {
		if hop != ps.current {
			ps.current, ps.since = hop, now
		}
		ps.asked, ps.probes = now, 0
		ps.probeCurrent(n, now)
	}
}

// OnSessionEnd sets what ends the WireGuard session with a peer whose links are all
// suspended. renew: there is something to say to it. end may take locks that Send is
// called under.
func (b *Bind) OnSessionEnd(end func(peer NodeID, renew bool)) { b.endSession.Store(&end) }

// endSessions is for the peers that have no link once d's was suspended.
func (n *Node) endSessions(d *dialLoop) {
	for id, ps := range *n.peers.Load() {
		if !ps.has(d.id) || slices.ContainsFunc(*ps.hops.Load(), n.LinkUp) {
			continue
		}
		ps.mu.Lock()
		over := ps.over
		ps.over = true
		ps.mu.Unlock()
		if end := ps.bind.Load().endSession.Load(); end != nil && !over {
			(*end)(id, !d.quiet())
		}
	}
}

const machineSlept = "the machine slept"

// noticeSleep drops the links that may suspend once the machine has slept: the far end
// has closed them, or a router on the way has forgotten them. The next packet dials.
// What was queued on them is lost, as when a link breaks. A clock set forward does the
// same; one set back is no sleep.
func (n *Node) noticeSleep() {
	before := n.behind.Load()
	slept := n.opts.WallClock().UnixNano() - n.wall(n.now()).UnixNano() - before
	// Less than a second is the time between the two readings, or drift.
	if slept >= 0 && slept < int64(time.Second) || !n.behind.CompareAndSwap(before, before+slept) || slept < 0 {
		return
	}
	if n.asleep.Add(slept); slept < int64(sleptFor) {
		return
	}
	loops := *n.loops.Load()
	for _, l := range n.allLinks() {
		if d := loops[l.nb.id]; d == nil || !d.suspends || !l.up() {
			continue
		}
		l.leave()
		n.spawn(func() { l.close(machineSlept, nil) })
	}
}

// sinceStart is now with the time the machine slept in it.
func (n *Node) sinceStart() int64 { return n.now() + n.asleep.Load() }

// resting is a node's.
type resting struct {
	rests  atomic.Bool
	restMu sync.Mutex
	rested chan struct{} // nil: nobody waits
}

// Rest(true) has links without traffic suspended much sooner, until Rest(false). The
// channel is closed once every link that suspends is, the machine rests no more, or the
// node closes.
func (n *Node) Rest(rests bool) <-chan struct{} {
	n.restMu.Lock()
	rested := n.rested
	if rested == nil {
		rested = make(chan struct{})
	}
	n.rested = rested
	if n.rests.Swap(rests) != rests && rests {
		for _, d := range *n.loops.Load() {
			d.kept.Store(int64(decide.KeptResting))
		}
	}
	if !rests || n.ctx.Err() != nil {
		close(rested)
		n.rested = nil
	}
	n.restMu.Unlock()
	n.checkRested()
	return rested
}

func (n *Node) checkRested() {
	n.restMu.Lock()
	defer n.restMu.Unlock()
	if n.rested == nil {
		return
	}
	online := n.network.Load().online // without a network there is nothing to wait for
	for _, d := range *n.loops.Load() {
		if online && d.suspends && !d.waits.Load() {
			return
		}
	}
	close(n.rested)
	n.rested = nil
}
