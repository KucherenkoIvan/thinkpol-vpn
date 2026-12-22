package path

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type Range struct{ Min, Max time.Duration }

func (r Range) check(name string) error {
	if r.Min <= 0 || r.Max < r.Min {
		return fmt.Errorf("path: %s range %v–%v: want 0 < Min ≤ Max", name, r.Min, r.Max)
	}
	return nil
}

const DefaultDialTimeout = 6 * time.Second

// The zero value of a field means its default. The liveness terms are
// docs/design/path-liveness.md's.
type Options struct {
	// Burst is S's range (default 500 ms–1.5 s): a frame written S after both
	// the latest answer and the previous frame opens a burst. On a shaped link
	// the top shrinks by D, never below Min.
	Burst Range
	// Response bounds R, the time a link waits for an answer before it
	// turns suspect: the probes' smoothed round trip plus four deviations,
	// clamped to it (default 250 ms–1 s); Max until measured.
	Response Range
	// Idle is I's range per transport name: a link that got no answer for I
	// probes. "reality" has 8–24 s by default.
	Idle map[string]Range
	// IdleDefault is I's range for transports Idle doesn't list (default
	// 5–14 s, udp's).
	IdleDefault Range
	// ControlHold is the longest each end's transport may hold a control
	// frame (default transport.MaxControlHold). A suspect link waits
	// T = 2·ControlHold + D + R for an answer before it is closed.
	ControlHold time.Duration
	// DialTimeout is how long a dial, and a link that was never answered, may
	// take (default DefaultDialTimeout).
	DialTimeout time.Duration
	// Rand, for tests, is where every link's draws come from. A Rand that fails
	// panics.
	Rand io.Reader
	// FollowFor is how long the leader's latest path stays worth following
	// after its last packet (default DialTimeout).
	FollowFor time.Duration
	// Between dials of one adjacent node (defaults 250 ms and 5 s).
	RedialMin, RedialMax time.Duration
	// PreferRetry is the backoff between attempts to return from a fallback
	// endpoint (default 2 s–60 s), PreferProof how long the earlier endpoint's
	// link must stay up before traffic moves to it (default 3 s).
	PreferRetry Range
	PreferProof time.Duration
	LossRedial  LossRedial
	// OnLinks is called each time a link comes up or closes, or a neighbor's
	// traffic moves to another link, on the goroutine that saw it: it must
	// neither block nor call into the node.
	OnLinks func()
	// HopLimit is what this node's packets start with and the most a
	// packet it relays may keep (default DefaultHopLimit).
	HopLimit uint8
	// QueueLen is per link, in packets (default 256).
	QueueLen int
	// LegacyQueue, above 0, is the lab's baseline only: one queue per link that
	// drops only when full, with no WireGuard control lane and no CoDel.
	// Production leaves it 0.
	LegacyQueue int
	// Selector is for peers and routes that don't bring their own (default
	// Failover with a 20 s hold-down).
	Selector Selector
	// Serve refuses links of another space.
	Space transport.SpaceID
	// Now must be monotonic: the node only ever subtracts its readings. Timers
	// run on the wall clock.
	Now func() time.Time
	// Nil discards.
	Log *slog.Logger

	watchEvery time.Duration // how often links' remotes are checked (tests)
	loss       lossTuning    // the loss rule's numbers (tests shorten them)
	// For tests: links' deadline timers on a fake clock.
	afterFunc func(time.Duration, func()) timer
}

func (o Options) checkLegacyQueue() error {
	switch {
	case o.LegacyQueue < 0:
		return fmt.Errorf("path: LegacyQueue %d, want 0 (off) or a number of packets", o.LegacyQueue)
	case o.LegacyQueue > 0 && o.QueueLen > 0:
		return fmt.Errorf("path: LegacyQueue %d and QueueLen %d both set; the legacy queue's length is LegacyQueue", o.LegacyQueue, o.QueueLen)
	}
	return nil
}

type timer interface {
	Reset(time.Duration) bool
	Stop() bool
}

// docs/design/path-liveness.md, owner's decision 2.
var defaultIdle = map[string]Range{"reality": {8 * time.Second, 24 * time.Second}}

func (o Options) withDefaults() (Options, error) {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	defRange := func(r *Range, v Range) {
		if *r == (Range{}) {
			*r = v
		}
	}
	defRange(&o.Burst, Range{500 * time.Millisecond, 1500 * time.Millisecond})
	defRange(&o.Response, Range{250 * time.Millisecond, time.Second})
	defRange(&o.IdleDefault, Range{5 * time.Second, 14 * time.Second})
	idle := maps.Clone(defaultIdle)
	maps.Copy(idle, o.Idle)
	o.Idle = idle
	def(&o.ControlHold, transport.MaxControlHold)
	def(&o.DialTimeout, DefaultDialTimeout)
	def(&o.FollowFor, o.DialTimeout)
	def(&o.RedialMin, 250*time.Millisecond)
	def(&o.RedialMax, max(5*time.Second, o.RedialMin))
	defRange(&o.PreferRetry, Range{2 * time.Second, time.Minute})
	def(&o.PreferProof, 3*time.Second)
	def(&o.watchEvery, 500*time.Millisecond)
	o.loss = o.loss.withOperator(o.LossRedial).withDefaults()
	if o.afterFunc == nil {
		o.afterFunc = func(d time.Duration, f func()) timer { return time.AfterFunc(d, f) }
	}
	if o.HopLimit == 0 {
		o.HopLimit = DefaultHopLimit
	}
	legacyErr := o.checkLegacyQueue() // before QueueLen's default
	if o.QueueLen <= 0 {
		o.QueueLen = 256
	}
	if o.Selector == nil {
		o.Selector = Failover{HoldDown: 20 * time.Second}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	errs := []error{o.Burst.check("Burst"), legacyErr, o.Response.check("Response"), o.IdleDefault.check("IdleDefault"), o.PreferRetry.check("PreferRetry")}
	for name, r := range o.Idle {
		errs = append(errs, r.check("Idle["+name+"]"))
		if r.Min <= o.Burst.Max {
			errs = append(errs, fmt.Errorf("path: Idle[%s] starts at %v, within Burst's %v", name, r.Min, o.Burst.Max))
		}
	}
	if o.IdleDefault.Min <= o.Burst.Max {
		errs = append(errs, fmt.Errorf("path: IdleDefault starts at %v, within Burst's %v", o.IdleDefault.Min, o.Burst.Max))
	}
	if o.RedialMax < o.RedialMin {
		errs = append(errs, fmt.Errorf("path: RedialMax %v is below RedialMin %v", o.RedialMax, o.RedialMin))
	}
	return o, errors.Join(errs...)
}

type Table struct {
	// Links are the nodes this node dials. Those that dial it arrive through
	// Serve instead.
	Links []Link
	// A node relays a packet only along a route for its destination, and only
	// from a source it has a route to, or an adjacent node.
	Routes []Route
}

type Link struct {
	Node NodeID
	// Endpoints are in priority order. While a link is on a fallback, earlier
	// endpoints of other transports are dialed in the background and traffic
	// moves to the first that stays up for Options.PreferProof; once a link dies
	// the first endpoint is tried again.
	Endpoints []Endpoint
}

type Endpoint struct {
	// Transport is the name in the registry.
	Transport string
	Dialer    transport.Dialer
	Address   string
	Config    transport.DialConfig
}

// NextHops are adjacent nodes in priority order; one may be the destination
// itself.
type Route struct {
	Destination NodeID
	NextHops    []NodeID
	// Nil means the node's. Its state, if any, is its own: pass the same value
	// again to keep it.
	Selector Selector
}

// Node is one node's path layer. It relays packets addressed to other nodes
// along its routes, delivers its own to the Bind that has their source as a
// peer, and drops everything else.
type Node struct {
	id    NodeID
	opts  Options
	start time.Time

	ctx    context.Context
	cancel context.CancelFunc
	life   sync.Mutex // orders spawn against Close
	wg     sync.WaitGroup

	mu    sync.Mutex // the table, the dials and the Binds' peers
	dials map[NodeID]*dialLoop
	binds map[*Bind]struct{}

	nmu       sync.RWMutex
	neighbors map[NodeID]*neighbor

	routes atomic.Pointer[map[NodeID]*routeState]
	peers  atomic.Pointer[map[NodeID]*peerState] // every Bind's peers

	counters counters

	randMu sync.Mutex // Options.Rand, if set
}

func NewNode(id NodeID, opts Options) (*Node, error) {
	if id == (NodeID{}) {
		return nil, errors.New("path: zero node id")
	}
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &Node{
		id: id, opts: opts, start: opts.Now(),
		ctx: ctx, cancel: cancel,
		dials:     make(map[NodeID]*dialLoop),
		binds:     make(map[*Bind]struct{}),
		neighbors: make(map[NodeID]*neighbor),
	}
	n.routes.Store(&map[NodeID]*routeState{})
	n.peers.Store(&map[NodeID]*peerState{})
	n.spawn(n.watch)
	return n, nil
}

func (n *Node) ID() NodeID { return n.id }

// now is never zero, which means "never" in the timestamps below.
func (n *Node) now() int64 { return max(int64(n.opts.Now().Sub(n.start)), 0) + 1 }

func (n *Node) wall(t int64) time.Time { return n.start.Add(time.Duration(t - 1)) }

func (n *Node) linksChanged() {
	if n.opts.OnLinks != nil {
		n.opts.OnLinks()
	}
}

// spawn runs nothing once the node is closed. Close waits for f.
func (n *Node) spawn(f func()) bool {
	n.life.Lock()
	defer n.life.Unlock()
	if n.ctx.Err() != nil {
		return false
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		f()
	}()
	return true
}

// Update keeps links whose endpoints didn't change, and the state of routes
// that stay. Entries naming no node, the node itself, or nowhere to go are
// skipped: the map's reader doesn't rule them out.
func (n *Node) Update(t Table) {
	want := make(map[NodeID][]Endpoint, len(t.Links))
	for _, l := range t.Links {
		if l.Node == (NodeID{}) || l.Node == n.id || want[l.Node] != nil {
			continue
		}
		var eps []Endpoint
		for _, e := range l.Endpoints {
			if e.Dialer != nil && e.Address != "" {
				eps = append(eps, e)
			}
		}
		if len(eps) > 0 {
			want[l.Node] = eps
		}
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ctx.Err() != nil {
		return
	}
	old := *n.routes.Load()
	routes := make(map[NodeID]*routeState, len(t.Routes))
	for _, r := range t.Routes {
		if r.Destination == (NodeID{}) || r.Destination == n.id || routes[r.Destination] != nil {
			continue
		}
		hops := n.cleanHops(r.NextHops)
		if len(hops) == 0 {
			continue
		}
		rs := old[r.Destination]
		if rs == nil {
			rs = &routeState{dst: r.Destination}
		}
		rs.mu.Lock()
		rs.hops, rs.selector = hops, r.Selector
		rs.mu.Unlock()
		routes[r.Destination] = rs
	}
	n.routes.Store(&routes)

	for id, d := range n.dials {
		if eps, ok := want[id]; !ok || !sameEndpoints(d.endpoints, eps) {
			d.stop()
			delete(n.dials, id)
		}
	}
	for id, eps := range want {
		if _, ok := n.dials[id]; !ok {
			n.dials[id] = n.startDial(id, eps)
		}
	}
	n.pruneLocked()
}

func (n *Node) cleanHops(in []NodeID) []NodeID {
	var hops []NodeID
	for _, h := range in {
		if h != (NodeID{}) && h != n.id && !slices.Contains(hops, h) {
			hops = append(hops, h)
		}
	}
	return hops
}

// Callers hold n.mu.
func (n *Node) pruneLocked() {
	used := make(map[NodeID]bool)
	for id := range n.dials {
		used[id] = true
	}
	for _, rs := range *n.routes.Load() {
		for _, h := range rs.hops {
			used[h] = true
		}
	}
	for _, ps := range *n.peers.Load() {
		for _, h := range *ps.hops.Load() {
			used[h] = true
		}
	}
	n.nmu.Lock()
	defer n.nmu.Unlock()
	for id, nb := range n.neighbors {
		if !used[id] && len(nb.all()) == 0 {
			delete(n.neighbors, id)
		}
	}
}

func sameEndpoints(a, b []Endpoint) bool {
	return slices.EqualFunc(a, b, func(x, y Endpoint) bool {
		return x.Transport == y.Transport && sameDialer(x.Dialer, y.Dialer) && x.Address == y.Address &&
			bytes.Equal(x.Config.Credential, y.Config.Credential) &&
			bytes.Equal(x.Config.Settings, y.Config.Settings) &&
			x.Config.Shaping == y.Config.Shaping
	})
}

// Dialers of a type == can't compare are never the same, so their links are
// redialed.
func sameDialer(a, b transport.Dialer) bool {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	return ta == tb && (ta == nil || ta.Comparable() && a == b)
}

// Serve returns nil when the node closed first. Links of another space are
// closed.
func (n *Node) Serve(transportName string, l transport.Listener) error {
	n.life.Lock()
	if n.ctx.Err() != nil {
		n.life.Unlock()
		return nil
	}
	n.wg.Add(1)
	n.life.Unlock()
	defer n.wg.Done()
	for {
		tl, peer, err := l.Accept(n.ctx)
		switch {
		case n.ctx.Err() != nil:
			if tl != nil {
				_ = tl.Close()
			}
			return nil
		case errors.Is(err, net.ErrClosed):
			return err
		case err != nil:
			select {
			case <-n.ctx.Done():
			case <-time.After(10 * time.Millisecond):
			}
			continue
		}
		switch {
		case peer.Space != n.opts.Space:
			n.counters.otherSpace.Add(1)
			_ = tl.Close()
		case peer.Node == (NodeID{}) || peer.Node == n.id:
			_ = tl.Close()
		default:
			n.addLink(peer.Node, tl, false, transportName, -1, transport.Shaping{})
		}
	}
}

// Close leaves closing the Binds to their WireGuard devices.
func (n *Node) Close() error {
	n.life.Lock()
	n.cancel()
	n.life.Unlock()
	n.mu.Lock()
	for id, d := range n.dials {
		d.stop()
		delete(n.dials, id)
	}
	n.mu.Unlock()
	n.nmu.RLock()
	for _, nb := range n.neighbors {
		for _, l := range nb.all() {
			l.close("the node stopped", nil)
		}
	}
	n.nmu.RUnlock()
	n.wg.Wait()
	return nil
}

func (n *Node) lookupNeighbor(id NodeID) *neighbor {
	n.nmu.RLock()
	defer n.nmu.RUnlock()
	return n.neighbors[id]
}

func (n *Node) candidate(h NodeID, now int64) Candidate {
	c := Candidate{Hop: h, HeardVia: -1}
	if nb := n.lookupNeighbor(h); nb != nil {
		nb.describe(&c, now)
	}
	return c
}

// Liveness isn't watch's: it runs on each link's own timer.
func (n *Node) watch() {
	tick := time.NewTicker(n.opts.watchEvery)
	defer tick.Stop()
	var pruned int64
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-tick.C:
		}
		now := n.now()
		if now-pruned >= int64(n.opts.DialTimeout) {
			n.mu.Lock()
			n.pruneLocked()
			n.mu.Unlock()
			pruned = now
		}
		n.nmu.RLock()
		nbs := make([]*neighbor, 0, len(n.neighbors))
		for _, nb := range n.neighbors {
			nbs = append(nbs, nb)
		}
		n.nmu.RUnlock()
		for _, nb := range nbs {
			for _, l := range nb.all() {
				l.watchRemote()
				l.observe()
			}
			nb.retireShadows(now, n.opts.loss.shadow)
		}
	}
}

// handle owns b from then on.
func (n *Node) handle(l *link, b *[]byte) {
	f := *b
	now := n.now()
	switch f[0] {
	case kindProbe:
		switch len(f) {
		case probeSizeV1:
			n.counters.controlReceived.Add(1)
			if f[1]&flagReadsAcks != 0 {
				l.readsAcks(f[2:6], now)
			}
			l.reply(b)
			return
		case probeSize:
			n.counters.controlReceived.Add(1)
			l.onFrame(now, f, probeSizeV1, 0)
			if f[1]&flagClosing != 0 {
				putBuf(b)
				l.close("the far end closed it", nil)
				return
			}
			l.reply(b)
			return
		}
	case kindProbeReply:
		if len(f) == probeSizeV1 || len(f) == probeSize {
			n.counters.controlReceived.Add(1)
			l.onFrame(now, f, seqAck(f), l.awaited(f))
			putBuf(b)
			return
		}
	case kindPacket, kindPacketV1:
		h, off, ok := parsePacket(f)
		if !ok {
			break
		}
		if k := seqAck(f); k >= 0 {
			l.onFrame(now, f, k, 0)
		}
		l.dataIn.Store(now)
		// Packets moving to another of the neighbor's links hint that the
		// one they came on before went silent.
		if prev := l.nb.lastRecv.Swap(l); prev != nil && prev != l && !prev.closed() {
			prev.hint(now)
		}
		if h.dst == n.id {
			n.deliver(h.src, l.nb.id, b, off)
		} else {
			n.forward(l, h, b)
		}
		return
	}
	n.counters.malformed.Add(1)
	putBuf(b)
}

// A link that doesn't read acks echoes the probe's flags, as V1 nodes do.
func (l *link) reply(b *[]byte) {
	f := (*b)[:probeSize]
	if len(*b) == probeSizeV1 {
		clear(f[probeSizeV1:])
	}
	f[0] = kindProbeReply
	l.lmu.Lock()
	if l.lv.acks {
		f[1] = flagReadsAcks
	}
	l.lmu.Unlock()
	*b = f
	l.sendControl(b)
}

func (n *Node) deliver(src, via NodeID, b *[]byte, off int) {
	ps := (*n.peers.Load())[src]
	if ps == nil {
		n.counters.unknownPeer.Add(1)
		putBuf(b)
		return
	}
	ps.bind.Load().deliver(ps, via, b, off, n.now())
}

// forward never sends a packet back to the neighbor it came from. The source
// check is a loose reverse-path check: a strict one would drop legitimate
// traffic on maps whose routes aren't symmetric.
func (n *Node) forward(from *link, h header, b *[]byte) {
	routes := *n.routes.Load()
	rs := routes[h.dst]
	hops := min(h.hopLimit, n.opts.HopLimit)
	switch {
	case rs == nil:
		n.counters.noRoute.Add(1)
	case h.src != from.nb.id && routes[h.src] == nil && n.lookupNeighbor(h.src) == nil:
		n.counters.spoofed.Add(1)
	case hops <= 1:
		n.counters.hopLimit.Add(1)
	default:
		to := rs.pick(n, from.nb.id)
		if to == nil {
			n.counters.noPath.Add(1)
			break
		}
		(*b)[1] = hops - 1
		if to.send(b) {
			n.counters.forwarded.Add(1)
		}
		return
	}
	putBuf(b)
}

type routeState struct {
	dst NodeID

	mu       sync.Mutex
	hops     []NodeID
	selector Selector
	current  NodeID
	since    int64
	cands    []Candidate
}

// exclude is split horizon. Relays don't follow.
func (rs *routeState) pick(n *Node, exclude NodeID) *link {
	now := n.now()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	cands := rs.cands[:0]
	for _, h := range rs.hops {
		c := Candidate{Hop: h, HeardVia: -1}
		if h != exclude {
			c = n.candidate(h, now)
		}
		cands = append(cands, c)
	}
	rs.cands = cands
	sel := rs.selector
	if sel == nil {
		sel = n.opts.Selector
	}
	hop, ok := sel.Select(Choice{Current: rs.current, Candidates: cands})
	if !ok || hop == exclude || !slices.Contains(rs.hops, hop) {
		return nil
	}
	if hop != rs.current {
		rs.current, rs.since = hop, now
	}
	nb := n.lookupNeighbor(hop)
	if nb == nil {
		return nil
	}
	l, _ := nb.pick()
	return l
}

// Route is the next hop last used for dst, and since when.
func (n *Node) Route(dst NodeID) (hop NodeID, since time.Time, ok bool) {
	rs := (*n.routes.Load())[dst]
	if rs == nil {
		return NodeID{}, time.Time{}, false
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.current == (NodeID{}) {
		return NodeID{}, time.Time{}, false
	}
	return rs.current, n.wall(rs.since), true
}

// Counters count since the node started.
type Counters struct {
	Sent      uint64 // packets this node's Binds queued on a link
	Delivered uint64 // packets a WireGuard device took from a Bind
	Forwarded uint64 // packets relayed toward their destination
	// Dropped, by reason.
	NoRoute     uint64 // not for this node, and no route for the destination
	Spoofed     uint64 // relayed for a source this node doesn't know
	HopLimit    uint64 // would have reached the next node with no hops left
	NoPath      uint64 // no link to any next or first hop
	UnknownPeer uint64 // for this node, from a node no Bind has as a peer
	// A link's packet or control lane, or a Bind's receive queue, was full.
	QueueFull uint64
	// A link's lane for WireGuard handshake messages and keepalives was full.
	WGControlQueueFull uint64
	// Dropped by CoDel for waiting too long.
	QueueExpired uint64
	Malformed    uint64 // not a frame this node understands, or too long for WireGuard
	OtherSpace   uint64 // links refused: their listener put them in another space
	// Longer than a WireGuard message may be, or than the network under a link
	// carries. Overlay MTUs above what the links carry show up here.
	TooLarge    uint64
	WriteFailed uint64 // a link's transport failed to write a packet for another reason
	ReadFailed  uint64 // a link's transport failed a read (a packet lost, the link kept)
	// Liveness's own frames, not packets: probes, their replies and close
	// notices.
	ControlSent     uint64
	ControlReceived uint64
	// A link's socket refused the unsent bound its transport set.
	UnsentBoundRefused uint64
}

type counters struct {
	sent, delivered, forwarded                      atomic.Uint64
	noRoute, spoofed, hopLimit, noPath, unknownPeer atomic.Uint64
	queueFull, malformed, otherSpace                atomic.Uint64
	wgControlQueueFull, queueExpired                atomic.Uint64
	tooLarge, writeFailed, readFailed               atomic.Uint64
	controlSent, controlReceived                    atomic.Uint64
	unsentBoundRefused                              atomic.Uint64
}

func (n *Node) Counters() Counters {
	c := &n.counters
	return Counters{
		Sent: c.sent.Load(), Delivered: c.delivered.Load(), Forwarded: c.forwarded.Load(),
		NoRoute: c.noRoute.Load(), Spoofed: c.spoofed.Load(), HopLimit: c.hopLimit.Load(), NoPath: c.noPath.Load(),
		UnknownPeer: c.unknownPeer.Load(), QueueFull: c.queueFull.Load(), Malformed: c.malformed.Load(),
		WGControlQueueFull: c.wgControlQueueFull.Load(), QueueExpired: c.queueExpired.Load(),
		OtherSpace: c.otherSpace.Load(), TooLarge: c.tooLarge.Load(), WriteFailed: c.writeFailed.Load(),
		ReadFailed: c.readFailed.Load(), ControlSent: c.controlSent.Load(), ControlReceived: c.controlReceived.Load(),
		UnsentBoundRefused: c.unsentBoundRefused.Load(),
	}
}

// NeighborStatus holds no network addresses, so it may go into telemetry.
type NeighborStatus struct {
	Node  NodeID
	Up    bool
	UpFor time.Duration
	// UpSince is on the node's clock; zero when down. Use it rather than
	// subtracting UpFor from a later clock reading, which moves it by the time
	// between the two.
	UpSince time.Time
	RTT     time.Duration
	Dialed  bool
	// Redials are zero unless this node dials it.
	Redials RedialCounts
	Links   []LinkStatus
}

type LinkStatus struct {
	Dialed    bool
	Transport string
	// Endpoint is the dialed endpoint's index in the table's Link; -1 for a link
	// the neighbor dialed.
	Endpoint int
	// Active: the link the neighbor's traffic goes out on.
	Active bool
	Up     bool
	UpFor  time.Duration
	RTT    time.Duration
	// MinRTT is the shortest of the latest few seconds of samples, 0 before one.
	// RTT is the probes' smoothed one, which a busy link doesn't send; an idle
	// link's MinRTT may be tens of seconds old.
	MinRTT     time.Duration
	PacketsIn  uint64
	PacketsOut uint64
	BytesIn    uint64
	BytesOut   uint64
	// This link's share of Counters' (a Bind's receive queue isn't a link's).
	QueueFull          uint64
	WGControlQueueFull uint64
	QueueExpired       uint64
	// Health is as last pulled while the link carried the traffic; HealthPulled
	// is false before the first pull, on a link the node never asks, and once
	// the traffic moved off it.
	Health       transport.Report
	HealthPulled bool
	Diag         map[string]string
}

// Neighbors lists a node it dials without ever getting a link (down, with no
// links) only once a dial has failed or DialTimeout has passed.
func (n *Node) Neighbors() []NeighborStatus {
	now := n.now()
	n.mu.Lock()
	dialing := make(map[NodeID]*dialLoop, len(n.dials))
	for id, d := range n.dials {
		dialing[id] = d
	}
	n.mu.Unlock()
	n.nmu.RLock()
	nbs := make([]*neighbor, 0, len(n.neighbors))
	for _, nb := range n.neighbors {
		nbs = append(nbs, nb)
	}
	n.nmu.RUnlock()
	out := make([]NeighborStatus, 0, len(nbs)+len(dialing))
	for _, nb := range nbs {
		c := Candidate{Hop: nb.id}
		nb.describe(&c, now)
		d, dialed := dialing[nb.id]
		st := NeighborStatus{Node: nb.id, Up: c.Up, UpFor: c.UpFor, RTT: c.RTT, Dialed: dialed, Links: nb.status(now)}
		if dialed {
			st.Redials = d.redials.counts()
		}
		if c.Up {
			st.UpSince = n.wall(now - int64(c.UpFor))
		}
		out = append(out, st)
		delete(dialing, nb.id)
	}
	// A dialed node keeps its neighbor once it had a link (pruning spares
	// dialed nodes), so what is left never linked since its dial started.
	for id, d := range dialing {
		if d.failed.Load() || now-d.started >= int64(n.opts.DialTimeout) {
			out = append(out, NeighborStatus{Node: id, Dialed: true, Redials: d.redials.counts()})
		}
	}
	slices.SortFunc(out, func(a, b NeighborStatus) int { return bytes.Compare(a.Node[:], b.Node[:]) })
	return out
}
