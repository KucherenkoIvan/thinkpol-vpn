package path

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Suspended links: doc.go has the rules.
const (
	// A link without traffic is kept this long.
	keptAwake = 3 * time.Minute
	// While the machine rests, this long: WireGuard's own timers fire up to 15.3 s after
	// the last packet, and would wake the link again.
	keptResting = 16 * time.Second
	// goodbyeFor is how long the far end has to close a link that is suspended.
	goodbyeFor = 2 * time.Second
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
	suspended atomic.Bool   // it waits for traffic, with no link open
	// kept is how long a link without traffic is kept while the machine rests.
	kept atomic.Int64
}

// begin counts a new link as wanted, so that connecting shows whether it can be had.
func (s *suspending) begin(to Link, before *dialLoop, now int64) {
	s.suspends, s.wake = to.Suspends, make(chan struct{}, 1)
	s.viaTunnel = slices.ContainsFunc(to.Endpoints, func(e Endpoint) bool { _, ok := e.Dialer.(transport.SlowDialer); return ok })
	s.kept.Store(int64(keptResting))
	if before != nil && before.suspends {
		s.traffic.Store(before.traffic.Load())
	} else if !s.viaTunnel || before != nil {
		s.traffic.Store(now)
	}
}

// quiet: there was no traffic for as long as a link is kept. Only new traffic ends that.
func (d *dialLoop) quiet() bool {
	kept := int64(keptAwake)
	if d.node.rests.Load() {
		kept = d.kept.Load()
	}
	at := d.traffic.Load()
	return d.suspends && (at == 0 || d.node.sinceStart()-at >= kept && d.traffic.CompareAndSwap(at, 0))
}

// wanted waits until the link is; false once the loop is stopped.
func (d *dialLoop) wanted() bool {
	if d.ctx.Err() != nil || !d.quiet() {
		return d.ctx.Err() == nil
	}
	since := d.node.sinceStart()
	for d.ctx.Err() == nil && d.quiet() {
		d.suspended.Store(true)
		d.node.checkRested()
		select {
		case <-d.ctx.Done():
		case <-d.wake:
		}
	}
	d.suspended.Store(false)
	// A machine that sends often isn't to dial each time.
	kept := int64(keptResting)
	if before := d.kept.Load(); d.node.sinceStart()-since < before {
		kept = min(2*before, int64(keptAwake))
	}
	d.kept.Store(kept)
	return d.ctx.Err() == nil
}

// untold is what a link that isn't up shows while no dial says how it is.
func (d *dialLoop) untold(suspended bool) (dialing, neverUsed bool) {
	fresh := !d.carried.Load() && d.failure.Load() == nil
	return d.dialing.Load() && (fresh || suspended), fresh && !suspended && d.suspended.Load()
}

func (d *dialLoop) dialFailed(err error) {
	why := FailureUnreachable
	switch {
	case errors.Is(err, transport.ErrRefused):
		why = FailureRefused
	case errors.Is(err, errNotAnswered) || errors.Is(err, context.DeadlineExceeded):
		why = FailureNoAnswer
	}
	d.failure.Store(&why)
	d.down.Store(true)
	if nb := d.node.lookupNeighbor(d.id); nb != nil {
		nb.dialFailed(why)
	}
	d.node.linksChanged()
}

// suspend says goodbye on l and returns once it is closed, or there is traffic for a new
// link; false, with l carrying on, if a packet was quicker. A packet's sender notes the
// traffic, then looks whether l is up: so either this sees the traffic, or the sender sees
// that l is leaving and the packet waits.
func (d *dialLoop) suspend(l *link) bool {
	if !l.leaving.CompareAndSwap(false, true) {
		return true // noticeSleep closes it
	}
	if !d.quiet() {
		l.leaving.Store(false)
		d.node.release(l)
		return false
	}
	now := l.node.now()
	l.lmu.Lock()
	l.lv.CloseWithin(goodbyeFor, now, "suspended: there was no traffic")
	l.armLocked(now)
	l.lmu.Unlock()
	// Behind the packets that are still queued.
	if !l.enqueue(l.queue, notice(flagClosing|flagSuspending), &l.queueFull, &l.node.counters.queueFull) {
		l.close(l.closeReason(), nil)
	}
	for d.ctx.Err() == nil && d.quiet() && !l.closed() {
		select {
		case <-d.ctx.Done():
		case <-l.done:
		case <-d.wake:
		}
	}
	return true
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
	ps.dropLocked(n, func(q queuedFrame) bool {
		return now-q.at > int64(n.opts.DialTimeout) || initiation(*b) && initiation(*q.b)
	})
	if len(ps.waiting) == maxWaiting {
		oldest := ps.waiting[0]
		ps.dropLocked(n, func(q queuedFrame) bool { return q == oldest })
	}
	ps.waiting = append(ps.waiting, queuedFrame{b: b, at: now})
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
	ps.dropLocked(n, func(q queuedFrame) bool { return now-q.at > int64(n.opts.DialTimeout) })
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
		l.leaving.Store(true)
		n.spawn(func() { l.close("the machine slept", nil) })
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
			d.kept.Store(int64(keptResting))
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
		if online && d.suspends && !d.suspended.Load() {
			return
		}
	}
	close(n.rested)
	n.rested = nil
}
