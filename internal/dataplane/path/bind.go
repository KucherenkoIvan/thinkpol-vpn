package path

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/conn"
)

type Peer struct {
	ID NodeID
	// FirstHops are in priority order: adjacent nodes that route the rest of the
	// way, or the peer itself when it is adjacent.
	FirstHops []NodeID
	// Fastest: this end picks the hop and the peer follows; the one with the
	// shortest round trip to the peer goes first (doc.go, "The fastest entry node").
	Fastest bool
	// Follow: the peer picks.
	Follow bool
}

var (
	ErrUnknownPeer = errors.New("path: not a peer of this bind")
	ErrNoPath      = errors.New("path: no path to the peer")
	ErrPeerTaken   = errors.New("path: peer belongs to another bind")
	ErrMessageSize = errors.New("path: message size out of range")
	ErrReleased    = errors.New("path: bind released")
	ErrNoSocket    = errors.New("path: a bind has no socket to mark")
)

// wireguard-go keeps a buffer of 64 KiB per message of a batch, per receive
// routine.
const bindBatch = 16

// Bind is a WireGuard device's conn.Bind on top of a Node. WireGuard sees one
// stable endpoint per peer, its node id; underneath, each batch leaves through
// one of the peer's first hops, so switching paths never touches WireGuard's
// session.
//
// Endpoints handed up with received packets also carry the first hop they came
// through. WireGuard adopts an endpoint only from a packet it authenticated,
// so the endpoint it sends to tells the Bind which path the peer is using; the
// end of a pair that follows takes it.
type Bind struct {
	node  *Node
	in    chan inbound
	peers atomic.Pointer[map[NodeID]*peerState] // written under node.mu

	released bool // under node.mu

	endSession atomic.Pointer[func(peer NodeID, renew bool)] // OnSessionEnd's

	rmu  sync.RWMutex  // Open and Close against deliver
	open chan struct{} // closed by Close; nil while closed
}

var _ conn.Bind = (*Bind)(nil)

type inbound struct {
	buf *[]byte // a packet frame
	ep  *peerEndpoint
}

func (n *Node) NewBind() *Bind {
	b := &Bind{node: n, in: make(chan inbound, 1024)}
	b.peers.Store(&map[NodeID]*peerState{})
	n.mu.Lock()
	n.binds[b] = struct{}{}
	n.mu.Unlock()
	return b
}

func (b *Bind) SetPeers(peers []Peer) error {
	return b.node.SetPeers(map[*Bind][]Peer{b: peers})
}

// SetPeers replaces the peers of several Binds at once, so a peer can move
// between them in one step. It changes nothing if two Binds would have the
// same peer. A peer that stays in its Bind keeps its path state.
func (n *Node) SetPeers(set map[*Bind][]Peer) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	owner := make(map[NodeID]*Bind)
	for b := range n.binds {
		if _, replaced := set[b]; !replaced {
			for id := range *b.peers.Load() {
				owner[id] = b
			}
		}
	}
	for b, peers := range set {
		switch {
		case b.node != n:
			return errors.New("path: bind of another node")
		case b.released:
			return ErrReleased
		}
		for _, p := range peers {
			if p.ID == (NodeID{}) || p.ID == n.id {
				continue
			}
			if o := owner[p.ID]; o != nil && o != b {
				return fmt.Errorf("%w: %s", ErrPeerTaken, p.ID)
			}
			owner[p.ID] = b
		}
	}
	for b, peers := range set {
		old := *b.peers.Load()
		next := make(map[NodeID]*peerState, len(peers))
		for _, p := range peers {
			if p.ID == (NodeID{}) || p.ID == n.id {
				continue
			}
			ps := old[p.ID]
			if ps == nil {
				ps = &peerState{hopChoice: hopChoice{to: p.ID}}
				ps.bind.Store(b)
			}
			ps.mu.Lock()
			ps.follows = p.Follow || !p.Fastest && bytes.Compare(n.id[:], p.ID[:]) > 0
			if !p.Fastest {
				ps.measuring = measuring{}
			}
			ps.on = p.Fastest
			ps.setHops(withFirst(n.cleanHops(p.FirstHops), ps.best))
			ps.mu.Unlock()
			next[p.ID] = ps
		}
		b.peers.Store(&next)
	}
	n.indexPeersLocked()
	n.pruneLocked()
	return nil
}

func (n *Node) indexPeersLocked() {
	all := make(map[NodeID]*peerState)
	for b := range n.binds {
		for id, ps := range *b.peers.Load() {
			all[id] = ps
		}
	}
	n.peers.Store(&all)
}

// Release frees the Bind's peers for other Binds. Close it as well (its
// WireGuard device does).
func (b *Bind) Release() {
	n := b.node
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.binds, b)
	b.released = true
	b.peers.Store(&map[NodeID]*peerState{})
	n.indexPeersLocked()
}

// Current is the first hop the peer's packets go through (zero before the
// first), since when, and whether that path works as far as is known.
func (b *Bind) Current(peer NodeID) (hop NodeID, since time.Time, works bool) {
	ps := (*b.peers.Load())[peer]
	if ps == nil {
		return NodeID{}, time.Time{}, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.current == (NodeID{}) {
		return NodeID{}, time.Time{}, false
	}
	return ps.current, b.node.wall(ps.since), ps.works(b.node, b.node.now())
}

// Open reports port 0: there is none.
func (b *Bind) Open(uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	if b.open != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	open := make(chan struct{})
	b.open = open
	return []conn.ReceiveFunc{b.receiveFunc(open)}, 0, nil
}

// Packets arriving while closed are dropped.
func (b *Bind) Close() error {
	b.rmu.Lock()
	defer b.rmu.Unlock()
	if b.open == nil {
		return nil
	}
	close(b.open)
	b.open = nil
	for {
		select {
		case in := <-b.in:
			putBuf(in.buf)
		default:
			return nil
		}
	}
}

func (b *Bind) receiveFunc(open chan struct{}) conn.ReceiveFunc {
	c := &b.node.counters
	return func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		for {
			select {
			case <-open:
				return 0, net.ErrClosed
			default:
			}
			var in inbound
			select {
			case <-open:
				return 0, net.ErrClosed
			case in = <-b.in:
			}
			n := 0
			for {
				if m := (*in.buf)[HeaderSize:]; len(m) <= len(packets[n]) {
					sizes[n] = copy(packets[n], m)
					eps[n] = in.ep
					n++
					c.delivered.Add(1)
				} else {
					c.malformed.Add(1)
				}
				putBuf(in.buf)
				if n == len(packets) {
					return n, nil
				}
				select {
				case in = <-b.in:
					continue
				default:
				}
				break
			}
			if n > 0 {
				return n, nil
			}
		}
	}
}

// deliver takes packets through any adjacent node: maps need not route both
// ways alike, so a reply may come through a hop that isn't one of the peer's
// first hops. Only one that is counts as a sign of the peer's path.
func (b *Bind) deliver(ps *peerState, via NodeID, buf *[]byte, now int64) {
	c := &b.node.counters
	b.rmu.RLock()
	defer b.rmu.RUnlock()
	if b.open == nil { // the device is down
		putBuf(buf)
		return
	}
	ep := ps.endpoint(via)
	// Cookie replies and junk are no sign of it either.
	m := (*buf)[HeaderSize:]
	t := wgType(m)
	if t != 0 && t != wgCookie && ps.has(via) {
		ep.lastSeen.Store(now)
		b.node.peerVia(ps, via, now)
	}
	if t == wgData && !keepalive(m) {
		b.node.sawTraffic(ps, true)
	}
	select {
	case b.in <- inbound{buf: buf, ep: ep}:
	default:
		c.queueFull.Add(1)
		putBuf(buf)
	}
}

func (b *Bind) Send(bufs [][]byte, ep conn.Endpoint) error {
	pe, ok := ep.(*peerEndpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	n := b.node
	ps := (*b.peers.Load())[pe.peer]
	if ps == nil {
		return fmt.Errorf("%w: %s", ErrUnknownPeer, pe.peer)
	}
	cookies, asks, data := true, false, false
	for _, m := range bufs {
		data = data || wgType(m) == wgData && !keepalive(m)
		if wgType(m) != wgCookie {
			cookies = false
			asks = asks || !keepalive(m)
		}
	}
	suspends := n.suspends(ps)
	if suspends {
		n.noticeSleep()
		if asks { // before a link is picked: dialLoop.suspend goes by that
			n.sawTraffic(ps, data)
		}
	}
	l := ps.route(n, pe, cookies, asks)
	leaving := l == nil || l.leaving.Load() // looked at once: suspend may set it at any moment
	waits := suspends && asks && (leaving || !l.up())
	if !waits && leaving {
		n.counters.noPath.Add(uint64(len(bufs)))
		return fmt.Errorf("%w: %s", ErrNoPath, pe.peer)
	}
	h := header{hopLimit: n.opts.HopLimit, dst: pe.peer, src: n.id}
	var err error
	for _, m := range bufs {
		if len(m) == 0 || len(m) > MaxMessageSize {
			n.counters.tooLarge.Add(1)
			err = fmt.Errorf("%w: %d bytes", ErrMessageSize, len(m))
			continue
		}
		fb := getBuf()
		f := (*fb)[:HeaderSize+len(m)]
		putHeader(f, h)
		copy(f[HeaderSize:], m)
		*fb = f
		if waits {
			ps.hold(n, fb)
		} else if l.send(fb) {
			n.counters.sent.Add(1)
		}
	}
	if waits {
		n.releaseIfUp(ps)
	}
	return err
}

// Never mark WireGuard's device: links' sockets are marked by their transport
// adapters (udp.Options.Control).
func (b *Bind) SetMark(mark uint32) error {
	if mark != 0 {
		return ErrNoSocket
	}
	return nil
}

func (b *Bind) BatchSize() int { return bindBatch }

// An endpoint is a peer's node id in hex. Network addresses are refused.
func (b *Bind) ParseEndpoint(s string) (conn.Endpoint, error) {
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != len(NodeID{}) {
		return nil, fmt.Errorf("path: endpoint %q is not a node id", s)
	}
	var id NodeID
	copy(id[:], raw)
	if id == (NodeID{}) {
		return nil, fmt.Errorf("path: endpoint %q is the zero node id", s)
	}
	return &peerEndpoint{peer: id}, nil
}

type peerState struct {
	hopChoice
	follows bool // under mu: the peer leads
	measuring
	heldPackets
	bind atomic.Pointer[Bind]

	// Under mu. asked is when the first packet that nothing answered was sent
	// (0: none is); at due it is probed for, or its hop given up on.
	asked, due int64
	probes     int // sent since asked
	timer      *time.Timer

	eps sync.Map // via NodeID → *peerEndpoint

	lastVia atomic.Pointer[NodeID] // the first hop the peer's latest packet came through
}

const (
	// A packet sent within answerGap of the peer's latest is taken for the
	// answer to that, such as a TCP ACK, and asks for none.
	answerGap = 500 * time.Millisecond
	// A packet unanswered for askAfter to 3/2 askAfter is probed for, up to
	// maxPathProbes times about probeEvery apart: by then every relay has found
	// its own dead links and says so.
	askAfter      = 2 * time.Second
	probeEvery    = time.Second
	maxPathProbes = 4
	// A leader takes the hop the follower's packets come through once its own
	// brought nothing for this long.
	silentFor = 2 * time.Second
)

// When ps's packets start coming through another first hop, the links of the
// one before may have gone silent.
func (n *Node) peerVia(ps *peerState, via NodeID, now int64) {
	prev := ps.lastVia.Load()
	if prev != nil && *prev == via {
		return
	}
	ps.lastVia.Store(&via)
	if prev == nil {
		return
	}
	if nb := n.lookupNeighbor(*prev); nb != nil {
		for _, l := range nb.all() {
			l.hint(now)
		}
	}
}

func (ps *peerState) endpoint(via NodeID) *peerEndpoint {
	if ep, ok := ps.eps.Load(via); ok {
		return ep.(*peerEndpoint)
	}
	ep, _ := ps.eps.LoadOrStore(via, &peerEndpoint{peer: ps.to, via: via})
	return ep.(*peerEndpoint)
}

// Cookie replies go out without following or moving current: WireGuard sends
// them to the endpoint of a packet it hasn't authenticated. asks: some packet
// expects an answer.
func (ps *peerState) route(n *Node, pe *peerEndpoint, cookies, asks bool) *link {
	now := n.now()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	var followed NodeID
	if !cookies && pe.via != (NodeID{}) && now-pe.lastSeen.Load() < int64(n.opts.FollowFor) &&
		(ps.follows || ps.current != (NodeID{}) && now-max(ps.heard(ps.current), ps.since) >= int64(silentFor)) {
		followed = pe.via
	}
	hop := ps.chooseHop(n, now, followed)
	nb := n.lookupNeighbor(hop)
	if nb == nil {
		return nil
	}
	if !cookies {
		ps.use(n, hop, now)
		if asks {
			ps.measure(n, now)
			ps.ask(n, now)
		}
	}
	l, up := nb.pick()
	ps.over = ps.over && !up
	return l
}

func (ps *peerState) chooseHop(n *Node, now int64, followed NodeID) NodeID {
	// The leader has probed the hop it moved to. With no hop left that works, any
	// the peer comes through will do.
	lost := !ps.works(n, now)
	for h, t := range ps.trials {
		if (lost || ps.follows && h == followed) && ps.heard(h) > t.failed {
			t.failed = 0
		}
	}
	return ps.choose(n, now, n.id, followed, NodeID{}, ps.follows)
}

// heard is when the peer last came through hop.
func (ps *peerState) heard(hop NodeID) int64 {
	if v, ok := ps.eps.Load(hop); ok {
		return v.(*peerEndpoint).lastSeen.Load()
	}
	return 0
}

// use moves the traffic to hop, and probes the path there at once: the relays
// on it send what comes back the same way.
func (ps *peerState) use(n *Node, hop NodeID, now int64) {
	prev := ps.current
	if hop == prev || hop == (NodeID{}) {
		return
	}
	hops := *ps.hops.Load()
	ps.current, ps.since = hop, now
	if !ps.follows && slices.Index(hops, prev) < slices.Index(hops, hop) && prev != (NodeID{}) && n.candidate(prev, now).Up && ps.trial(prev).failed == 0 {
		ps.fail(n, prev, now) // it went silent
	}
	// Relays that follow may still be on the hop of this node's last session.
	if t := ps.trials[hop]; prev == (NodeID{}) && hop == hops[0] && !ps.on || t != nil && now < t.retry && t.failed != 0 {
		ps.asked = 0
		return
	}
	ps.asked, ps.probes = now, 0
	ps.probeCurrent(n, now)
}

// ask starts the wait for an answer. A direct link's own liveness covers a peer
// with no relay to go through.
func (ps *peerState) ask(n *Node, now int64) {
	heard := ps.heard(ps.current)
	if ps.asked > heard || now-heard < int64(answerGap) && heard != 0 {
		return
	}
	if hops := *ps.hops.Load(); len(hops) == 1 && hops[0] == ps.to {
		return
	}
	ps.asked, ps.probes = now, 0
	if !ps.works(n, now) {
		ps.probes = maxPathProbes - 1
	}
	ps.wait(n, now, askAfter+mrand.N(askAfter/2)) //nolint:gosec // timing spread, not a secret
}

func (ps *peerState) wait(n *Node, now int64, d time.Duration) {
	ps.due = now + int64(d)
	if ps.timer == nil {
		ps.timer = time.AfterFunc(d, func() { ps.unanswered(n) })
		return
	}
	ps.timer.Reset(d)
}

func (ps *peerState) probeCurrent(n *Node, now int64) {
	ps.probe(n, n.id, ps.current)
	ps.probes++
	ps.wait(n, now, jitter(probeEvery))
}

// unanswered runs when ps.due may have come.
func (ps *peerState) unanswered(n *Node) {
	now := n.now()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.asked == 0 || now < ps.due || (*n.peers.Load())[ps.to] != ps || n.ctx.Err() != nil {
		return
	}
	if ps.heard(ps.current) >= ps.asked {
		ps.asked = 0
		return
	}
	up := n.candidate(ps.current, now).Up
	if up && ps.probes < maxPathProbes {
		ps.probeCurrent(n, now)
		return
	}
	if up {
		ps.fail(n, ps.current, now)
	}
	ps.asked = 0
	ps.use(n, ps.chooseHop(n, now, NodeID{}), now)
}

// probed takes what came back for a probe: an answer through the peer, or a
// relay's word that it has no way on to it.
func (ps *peerState) probed(n *Node, token uint64, answered bool, now int64) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	hop := ps.byToken(token)
	switch {
	case hop == NodeID{}:
	case answered:
		ps.trial(hop).failed = 0
		ps.endpoint(hop).lastSeen.Store(now)
	default:
		ps.fail(n, hop, now)
		if hop == ps.current {
			ps.asked = 0
			ps.use(n, ps.chooseHop(n, now, NodeID{}), now)
		}
	}
}

// via is zero for an endpoint from ParseEndpoint. WireGuard sees the same
// address for every path to a peer.
type peerEndpoint struct {
	peer, via NodeID
	// lastSeen counts WireGuard-shaped messages but cookie replies, and only if
	// via is one of the peer's first hops.
	lastSeen atomic.Int64
}

func (e *peerEndpoint) ClearSrc()           {}
func (e *peerEndpoint) SrcToString() string { return "" }
func (e *peerEndpoint) DstToString() string { return e.peer.String() }

// DstToBytes keys WireGuard's cookies (mac2), so it is the same for every
// path to the peer.
func (e *peerEndpoint) DstToBytes() []byte { return slices.Clone(e.peer[:]) }

// DstIP keys WireGuard's handshake rate limiter. It is a stand-in address
// per peer in the IPv6 discard-only prefix 100::/64 (RFC 6666), never
// dialed or routed.
func (e *peerEndpoint) DstIP() netip.Addr {
	var a [16]byte
	a[0] = 0x01
	copy(a[8:], e.peer[:])
	return netip.AddrFrom16(a)
}

func (e *peerEndpoint) SrcIP() netip.Addr { return netip.Addr{} }
