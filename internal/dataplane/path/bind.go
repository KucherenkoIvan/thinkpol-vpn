package path

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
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
	// Nil means the node's. Its state, if any, is its own: pass the same value
	// again to keep it.
	Selector Selector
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
// end of a pair with the higher node id follows it.
//
// Failover reacts to this node's own links: a first hop that is up but can't
// reach the peer further on goes unnoticed.
type Bind struct {
	node  *Node
	in    chan inbound
	peers atomic.Pointer[map[NodeID]*peerState] // written under node.mu

	released bool // under node.mu

	rmu  sync.RWMutex  // Open and Close against deliver
	open chan struct{} // closed by Close; nil while closed
}

var _ conn.Bind = (*Bind)(nil)

type inbound struct {
	buf *[]byte // a packet frame
	off int     // where its message starts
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
				ps = &peerState{id: p.ID, follows: bytes.Compare(n.id[:], p.ID[:]) > 0}
				ps.bind.Store(b)
			}
			hops := n.cleanHops(p.FirstHops)
			ps.hops.Store(&hops)
			ps.mu.Lock()
			ps.selector = p.Selector
			ps.mu.Unlock()
			next[p.ID] = ps
		}
		b.peers.Store(&next)
	}
	n.indexPeersLocked()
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

func (b *Bind) Current(peer NodeID) (hop NodeID, since time.Time, ok bool) {
	ps := (*b.peers.Load())[peer]
	if ps == nil {
		return NodeID{}, time.Time{}, false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.current == (NodeID{}) {
		return NodeID{}, time.Time{}, false
	}
	return ps.current, b.node.wall(ps.since), true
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
				if m := (*in.buf)[in.off:]; len(m) <= len(packets[n]) {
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
func (b *Bind) deliver(ps *peerState, via NodeID, buf *[]byte, off int, now int64) {
	c := &b.node.counters
	b.rmu.RLock()
	defer b.rmu.RUnlock()
	if b.open == nil { // the device is down
		putBuf(buf)
		return
	}
	ep := ps.endpoint(via)
	// Cookie replies and junk are no sign of it either.
	if t := wgType((*buf)[off:]); t != 0 && t != wgCookie && slices.Contains(*ps.hops.Load(), via) {
		ep.lastSeen.Store(now)
		b.node.peerVia(ps, via, now)
	}
	select {
	case b.in <- inbound{buf: buf, off: off, ep: ep}:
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
	cookies := true
	for _, m := range bufs {
		if wgType(m) != wgCookie {
			cookies = false
		}
	}
	l := ps.route(n, pe, cookies)
	if l == nil {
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
		if l.send(fb) {
			n.counters.sent.Add(1)
		}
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
	id      NodeID
	follows bool // this node's id is the higher of the pair
	bind    atomic.Pointer[Bind]
	hops    atomic.Pointer[[]NodeID]

	mu       sync.Mutex
	selector Selector
	current  NodeID
	since    int64
	cands    []Candidate // scratch for route

	eps sync.Map // via NodeID → *peerEndpoint

	lastVia atomic.Pointer[NodeID] // the first hop the peer's latest packet came through
}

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
	ep, _ := ps.eps.LoadOrStore(via, &peerEndpoint{peer: ps.id, via: via})
	return ep.(*peerEndpoint)
}

// Cookie replies go out without following or moving current: WireGuard sends
// them to the endpoint of a packet it hasn't authenticated.
func (ps *peerState) route(n *Node, pe *peerEndpoint, cookies bool) *link {
	now := n.now()
	o := &n.opts
	ps.mu.Lock()
	defer ps.mu.Unlock()
	hops := *ps.hops.Load()
	follow := ps.follows && !cookies && pe.via != (NodeID{}) && now-pe.lastSeen.Load() < int64(o.FollowFor)
	cands := ps.cands[:0]
	for _, h := range hops {
		c := n.candidate(h, now)
		if v, ok := ps.eps.Load(h); ok {
			if seen := v.(*peerEndpoint).lastSeen.Load(); seen != 0 {
				c.HeardVia = time.Duration(now - seen)
			}
		}
		c.Followed = follow && h == pe.via
		cands = append(cands, c)
	}
	ps.cands = cands
	sel := ps.selector
	if sel == nil {
		sel = o.Selector
	}
	hop, ok := sel.Select(Choice{Current: ps.current, Follows: ps.follows, Candidates: cands})
	if !ok || !slices.Contains(hops, hop) {
		return nil
	}
	if !cookies && hop != ps.current {
		ps.current, ps.since = hop, now
	}
	nb := n.lookupNeighbor(hop)
	if nb == nil {
		return nil
	}
	l, _ := nb.pick()
	return l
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
