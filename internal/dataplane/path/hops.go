package path

import (
	"crypto/rand"
	"encoding/binary"
	mrand "math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const defaultHoldDown = 20 * time.Second

// hopChoice picks among the hops toward one node: a peer's first hops, or a
// route's next hops (doc.go, "Paths").
type hopChoice struct {
	to   NodeID
	hops atomic.Pointer[[]NodeID] // in priority order

	mu      sync.Mutex
	current NodeID // zero at first
	since   int64
	trials  map[NodeID]*trial
	cands   []candidate // scratch for choose
}

// trial is what probes through a hop showed.
type trial struct {
	token  uint64 // of the probes sent through it; 0 before one, and once it failed
	failed int64  // when the destination was last found out of reach through it; 0: it isn't
	retry  int64  // when a failed hop may be probed again
}

type candidate struct {
	hop NodeID
	// up: a link to hop was answered and hasn't closed since. upFor is how long
	// it has been up without a gap.
	up     bool
	upFor  time.Duration
	linked bool  // a link exists, up or not yet proven
	failed int64 // trial.failed
}

func (c candidate) works() bool { return c.up && c.failed == 0 }

// selectHop follows the priority order with hysteresis: an earlier hop takes
// over only once its link has been up for hold, so a flapping one doesn't pull
// traffic back and forth. A follower takes the hop the leader's packets come
// through (followed) and never returns on its own; a leader takes the
// follower's only once its own went silent. With nothing working, the hop that
// failed longest ago is tried. The zero id: no hop is linked.
func selectHop(hold time.Duration, current, followed NodeID, follows bool, cands []candidate) NodeID {
	for _, c := range cands {
		if c.hop == followed && c.works() {
			return c.hop
		}
	}
	for i, c := range cands {
		if c.hop != current || !c.works() {
			continue
		}
		if !follows {
			for _, better := range cands[:i] {
				if better.works() && better.upFor >= hold {
					return better.hop
				}
			}
		}
		return current
	}
	var oldest, linked candidate
	for _, c := range cands {
		switch {
		case c.works():
			return c.hop
		case c.up && (!oldest.up || c.failed < oldest.failed):
			oldest = c
		case c.linked && !linked.linked:
			linked = c
		}
	}
	if oldest.up {
		return oldest.hop
	}
	return linked.hop
}

// choose picks a hop, never exclude, and probes the failed ones before it that
// are due, as if from src. Callers hold c.mu.
func (c *hopChoice) choose(n *Node, now int64, src, followed, exclude NodeID, follows bool) NodeID {
	cands := c.cands[:0]
	for _, h := range *c.hops.Load() {
		if h == exclude {
			continue
		}
		cand := n.candidate(h, now)
		if t := c.trials[h]; t != nil {
			cand.failed = t.failed
		}
		cands = append(cands, cand)
	}
	c.cands = cands
	hop := selectHop(n.opts.HoldDown, c.current, followed, follows, cands)
	for _, cand := range cands {
		if cand.hop == hop {
			break
		}
		if t := c.trials[cand.hop]; cand.up && cand.failed != 0 && now >= t.retry {
			t.retry = n.retryAt(now)
			c.probe(n, src, cand.hop)
		}
	}
	return hop
}

func (n *Node) retryAt(now int64) int64 {
	return now + int64(n.opts.HoldDown+mrand.N(n.opts.HoldDown)) //nolint:gosec // timing spread, not a secret
}

func (c *hopChoice) trial(hop NodeID) *trial {
	t := c.trials[hop]
	if t == nil {
		t = &trial{}
		if c.trials == nil {
			c.trials = make(map[NodeID]*trial)
		}
		c.trials[hop] = t
	}
	return t
}

func (c *hopChoice) fail(n *Node, hop NodeID, now int64) {
	*c.trial(hop) = trial{failed: now, retry: n.retryAt(now)}
}

// failEarlier: traffic moved to hop although those before it are up.
func (c *hopChoice) failEarlier(n *Node, hop NodeID, now int64) {
	for _, h := range *c.hops.Load() {
		if h == hop {
			return
		}
		if n.candidate(h, now).up && c.trial(h).failed == 0 {
			c.fail(n, h, now)
		}
	}
}

// byToken is the hop the probes with token went through, or zero.
func (c *hopChoice) byToken(token uint64) NodeID {
	for h, t := range c.trials {
		if t.token == token && token != 0 {
			return h
		}
	}
	return NodeID{}
}

func (c *hopChoice) has(hop NodeID) bool { return slices.Contains(*c.hops.Load(), hop) }

// setHops forgets what is known of the hops that are gone. Callers hold c.mu.
func (c *hopChoice) setHops(hops []NodeID) {
	c.hops.Store(&hops)
	for h := range c.trials {
		if !slices.Contains(hops, h) {
			delete(c.trials, h)
		}
	}
}

// works: the hop in use has a link that is up, and nothing showed that the
// destination is out of reach through it.
func (c *hopChoice) works(n *Node, now int64) bool {
	t := c.trials[c.current]
	return n.candidate(c.current, now).up && (t == nil || t.failed == 0)
}

func (c *hopChoice) probe(n *Node, src, hop NodeID) {
	l := n.upLink(hop)
	if l == nil {
		return
	}
	t := c.trial(hop)
	for t.token == 0 {
		var b [8]byte
		_, _ = rand.Read(b[:])
		t.token = binary.BigEndian.Uint64(b[:])
	}
	l.send(pathProbe(header{hopLimit: n.opts.HopLimit, dst: c.to, src: src}, t.token, NodeID{}))
}

// upLink is nil unless a link to hop is up.
func (n *Node) upLink(hop NodeID) *link {
	if nb := n.lookupNeighbor(hop); nb != nil {
		if l, up := nb.pick(); up {
			return l
		}
	}
	return nil
}

// LinkUp reports whether a link to hop is up.
func (n *Node) LinkUp(hop NodeID) bool { return n.upLink(hop) != nil }

func (n *Node) candidate(h NodeID, now int64) candidate {
	c := candidate{hop: h}
	if nb := n.lookupNeighbor(h); nb != nil {
		l, up := nb.pick()
		c.up, c.linked = up, l != nil
		if up {
			c.upFor = time.Duration(now - nb.upSince(l))
		}
	}
	return c
}

// handlePathMessage takes a probe through to a destination, or what came back.
// Their source is taken only from a hop on the way to it: they move traffic, so
// a neighbor must not send them in another node's name.
func (n *Node) handlePathMessage(l *link, h header, b *[]byte) {
	m := (*b)[HeaderSize:]
	token := binary.BigEndian.Uint64(m[4:])
	now := n.now()
	if h.dst == n.id {
		ps := (*n.peers.Load())[h.src]
		switch {
		case ps == nil || !ps.has(l.nb.id):
			n.counters.unknownPeer.Add(1)
		case m[0] == msgProbe:
			n.answer(l, b, msgAnswer, n.opts.HopLimit)
			return
		case measuredVia(m) != NodeID{}:
			if m[0] == msgAnswer && measuredVia(m) == l.nb.id {
				ps.measured(token, l.nb.id, now)
			}
		default:
			ps.probed(n, token, m[0] == msgAnswer, now)
		}
		putBuf(b)
		return
	}
	n.relayPathMessage(l, h, b, token, now)
}

func (n *Node) relayPathMessage(l *link, h header, b *[]byte, token uint64, now int64) {
	m := (*b)[HeaderSize:]
	via := measuredVia(m)
	routes := *n.routes.Load()
	back := routes[h.src]
	known := back != nil && back.has(l.nb.id)
	if !known && m[0] == msgProbe { // no way back means no way on, and this tells only the neighbor that asked
		n.answer(l, b, msgNoWay, n.opts.HopLimit)
		return
	}
	if !known {
		n.counters.spoofed.Add(1)
		putBuf(b)
		return
	}
	if h.hopLimit = min(h.hopLimit, n.opts.HopLimit); h.hopLimit <= 1 {
		n.counters.hopLimit.Add(1)
		putBuf(b)
		return
	}
	h.hopLimit--
	switch m[0] {
	case msgProbe:
		if via == (NodeID{}) {
			back.cameFrom(n, l.nb.id, now)
		}
	case msgAnswer:
		if back.answered(l.nb.id, token) {
			putBuf(b)
			return
		}
	case msgNoWay:
		own, next := back.refused(n, l.nb.id, token, now)
		if own {
			putBuf(b)
			return
		}
		if next != nil {
			n.answer(next, b, msgProbe, h.hopLimit)
			return
		}
	}
	var to *link
	if rs := routes[h.dst]; rs != nil && m[0] != msgProbe && rs.has(via) {
		to = n.upLink(via)
	} else if rs != nil {
		to = rs.pick(n, l.nb.id, h.src)
	}
	switch {
	case to != nil && to.up():
		(*b)[1] = h.hopLimit
		to.send(b)
	case m[0] == msgProbe:
		n.answer(l, b, msgNoWay, h.hopLimit)
	default:
		putBuf(b)
	}
}

// answer sends a path message back the other way as kind.
func (n *Node) answer(l *link, b *[]byte, kind, hopLimit byte) {
	f := *b
	f[1], f[HeaderSize] = hopLimit, kind
	var dst NodeID
	copy(dst[:], f[2:10])
	copy(f[2:10], f[10:18])
	copy(f[10:18], dst[:])
	l.send(b)
}

type routeState struct {
	hopChoice
	follows bool // under mu: Route.Follow
}

// pick never sends a packet back to the neighbor it came from. A relay's next
// hop carries every source's packets.
func (rs *routeState) pick(n *Node, from, src NodeID) *link {
	now := n.now()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	hop := rs.choose(n, now, src, NodeID{}, from, rs.follows)
	nb := n.lookupNeighbor(hop)
	if nb == nil {
		return nil
	}
	if hop != rs.current {
		rs.current, rs.since = hop, now
	}
	l, _ := nb.pick()
	return l
}

// cameFrom: the node this route leads to probes a path through hop, so what
// goes back to it goes the same way. It knows which of its links work; this
// relay sees only its own.
func (rs *routeState) cameFrom(n *Node, hop NodeID, now int64) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.current != hop {
		rs.current, rs.since = hop, now
	}
	rs.trial(hop).failed = 0
	rs.failEarlier(n, hop, now)
}

// answered reports whether the probe was this relay's own.
func (rs *routeState) answered(hop NodeID, token uint64) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.trial(hop).failed = 0
	return rs.byToken(token) != NodeID{}
}

// refused: hop has no way on to the destination. next is where to send the
// probe instead, unless it was this relay's own.
func (rs *routeState) refused(n *Node, hop NodeID, token uint64, now int64) (own bool, next *link) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	own = rs.byToken(token) != NodeID{}
	rs.fail(n, hop, now)
	if own {
		return true, nil
	}
	for _, h := range *rs.hops.Load() {
		if t := rs.trials[h]; t == nil || t.failed == 0 {
			if l := n.upLink(h); l != nil {
				return false, l
			}
		}
	}
	return false, nil
}
