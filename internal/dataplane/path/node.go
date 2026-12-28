package path

import (
	"bytes"
	"context"
	"encoding/binary"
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
	// Links are by transport name, for the links dialed and accepted alike. A
	// transport's Timing has I's range: a link that got no answer for I probes.
	Links map[string]LinkOptions
	// Idle, for tests, is I's range in place of every transport's own.
	Idle Range
	// ControlHold is the longest each end's transport may hold a control
	// frame (default transport.MaxControlHold). A suspect link waits
	// T = 2·ControlHold + D + R for an answer before it is closed.
	ControlHold time.Duration
	// DialTimeout is how long a dial, and a link that was never answered, may
	// take, besides the transport's wakeup limit (default DefaultDialTimeout).
	DialTimeout time.Duration
	// Rand, for tests, is where every link's draws come from. A Rand that fails
	// panics.
	Rand io.Reader
	// FollowFor is how long the leader's latest path stays worth following
	// after its last packet (default DialTimeout).
	FollowFor time.Duration
	// Between dials of one adjacent node (defaults 250 ms and 5 s).
	RedialMin, RedialMax time.Duration
	// RedialInterval is the least time between two dials of one endpoint, whether
	// the first failed or its link died later (default 0). A quarter at random is
	// added. Replacing a degraded link has [LossRedial]'s limits instead.
	RedialInterval time.Duration
	// OnLinks is called each time a link comes up or closes, a dial fails, or a
	// neighbor's traffic moves to another link, on the goroutine that saw it: it must
	// neither block nor call into the node.
	OnLinks func()
	// OnUp is called, as OnLinks is, when a neighbor's link comes up, and when a
	// link's far end is a new one: the neighbor may have restarted.
	OnUp func()
	// OnVersion is called with the map version in each probe and reply a
	// neighbor sent, on the link's reader: it must neither block nor call into
	// the node. Only the link's seal vouches for it.
	OnVersion func(from NodeID, version uint64)
	// Ask, if set, is sent on each connection this node dials, until it is
	// answered there. OnAnswer gets each answer, OnAsk each ask of a node or of
	// a machine at its place, and returns the answer, or nil to refuse the
	// connection. Both are called on the link's reader: they must neither block
	// nor call into the node, and own neither slice.
	Ask      []byte
	OnAnswer func(answer []byte)
	OnAsk    func(from transport.Identity, ask []byte) (answer []byte)
	// HopLimit is what this node's packets start with and the most a
	// packet it relays may keep (default DefaultHopLimit).
	HopLimit uint8
	// QueueLen is per link, in packets (default 256).
	QueueLen int
	// HoldDown is how long an earlier hop's link must have been up before
	// traffic goes back to it (default 20 s).
	HoldDown time.Duration
	// Serve refuses links of another space.
	Space transport.SpaceID
	// Nil discards.
	Log *slog.Logger
	// WallClock, for tests, is time.Now as seen by a machine that sleeps.
	WallClock func() time.Time
}

// LinkOptions are one transport's.
type LinkOptions struct {
	// WakeupLimit and IdleCheck, nil or an end of its range zero, are DefaultTiming's.
	WakeupLimit *time.Duration
	IdleCheck   *Range
	LossRedial  LossRedial
	// DefaultTiming is the transport's: a program of its own says it only once it
	// runs.
	DefaultTiming func() transport.Timing `json:"-"`
}

func (o LinkOptions) timing() transport.Timing {
	var t transport.Timing
	if o.DefaultTiming != nil {
		t = o.DefaultTiming()
	}
	if o.WakeupLimit != nil {
		t.WakeupLimit = *o.WakeupLimit
	}
	switch i := o.IdleCheck; {
	case i == nil:
	case i.Min == 0 && i.Max != 0:
		t.IdleCheckMin, t.IdleCheckMax = min(t.IdleCheckMin, i.Max), i.Max
	case i.Max == 0 && i.Min != 0:
		t.IdleCheckMin, t.IdleCheckMax = i.Min, max(i.Min, t.IdleCheckMax)
	case i.Min != 0:
		t.IdleCheckMin, t.IdleCheckMax = i.Min, i.Max
	}
	return t
}

// linkSettings are those of Options that a node takes while it runs.
type linkSettings struct {
	links          map[string]LinkOptions
	redialInterval time.Duration
}

// SetLinks is Options.Links and RedialInterval from now on. A link that is up goes by its
// new timing from its next answer on, and an endpoint's next dial begins the new interval.
func (n *Node) SetLinks(links map[string]LinkOptions, redialInterval time.Duration) {
	n.linkSettings.Store(&linkSettings{links, max(redialInterval, 0)})
	for _, l := range n.allLinks() {
		l.takeTiming()
	}
}

const watchEvery = 500 * time.Millisecond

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
	def(&o.ControlHold, transport.MaxControlHold)
	def(&o.DialTimeout, DefaultDialTimeout)
	def(&o.FollowFor, o.DialTimeout)
	def(&o.HoldDown, defaultHoldDown)
	def(&o.RedialMin, 250*time.Millisecond)
	def(&o.RedialMax, max(5*time.Second, o.RedialMin))
	if o.HopLimit == 0 {
		o.HopLimit = DefaultHopLimit
	}
	if o.QueueLen <= 0 {
		o.QueueLen = 256
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.WallClock == nil {
		o.WallClock = time.Now
	}
	errs := []error{o.Burst.check("Burst"), o.Response.check("Response")}
	if o.Idle != (Range{}) {
		errs = append(errs, o.Idle.check("Idle"))
		if o.Idle.Min <= o.Burst.Max {
			errs = append(errs, fmt.Errorf("path: Idle starts at %v, within Burst's %v", o.Idle.Min, o.Burst.Max))
		}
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
	// Endpoints are in priority order (doc.go, "Switching").
	Endpoints []Endpoint
	// Suspends: the link is there only while there is something to say (doc.go,
	// "Suspended links").
	Suspends bool
}

type Endpoint struct {
	// Transport is the name in the registry.
	Transport string
	Dialer    transport.Dialer
	Address   string // may be empty (transport.Dialer)
	Config    transport.DialConfig
	// ByEgressInterface only tells two endpoints apart: the way out is the
	// supervisor's, and a connection doesn't outlive a change of it.
	ByEgressInterface bool
	// Previous, until PreviousUntil (zero: none), is dialed where Config isn't
	// answered: the far end may still have the map before the credential changed.
	Previous      transport.DialConfig
	PreviousUntil time.Time
}

// NextHops are adjacent nodes in priority order; one may be the destination
// itself.
type Route struct {
	Destination NodeID
	NextHops    []NodeID
	// Follow: the destination picks among NextHops, so this node stays on the
	// one its latest probe came through.
	Follow bool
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
	// loops are dials, for the packet path.
	loops  atomic.Pointer[map[NodeID]*dialLoop]
	linked chan struct{} // there is a new link
	resting
	refreshing
	behind atomic.Int64 // how far the monotonic clock is behind the wall clock
	asleep atomic.Int64 // how long the machine slept, together
	// tryPreferred is for the next Update.
	tryPreferred NodeID
	binds        map[*Bind]struct{}

	nmu       sync.RWMutex
	neighbors map[NodeID]*neighbor
	// places have the links of machines that ask to join (transport.Identity).
	// They are no neighbors: nothing is routed to or from them.
	places map[NodeID]*neighbor

	routes atomic.Pointer[map[NodeID]*routeState]
	peers  atomic.Pointer[map[NodeID]*peerState] // every Bind's peers

	counters counters
	version  atomic.Uint64

	linkSettings atomic.Pointer[linkSettings]
	network      atomic.Pointer[network]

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
		id: id, opts: opts, start: time.Now(),
		ctx: ctx, cancel: cancel,
		dials:     make(map[NodeID]*dialLoop),
		binds:     make(map[*Bind]struct{}),
		neighbors: make(map[NodeID]*neighbor),
		places:    make(map[NodeID]*neighbor),
	}
	n.SetLinks(opts.Links, opts.RedialInterval)
	n.network.Store(n.newNetwork(true))
	n.linked = make(chan struct{}, 1)
	n.loops.Store(&map[NodeID]*dialLoop{})
	n.routes.Store(&map[NodeID]*routeState{})
	n.peers.Store(&map[NodeID]*peerState{})
	n.spawn(n.watch)
	return n, nil
}

func (n *Node) ID() NodeID { return n.id }

// now is never zero, which means "never" in the timestamps below.
func (n *Node) now() int64 { return max(int64(time.Since(n.start)), 0) + 1 }

// SetVersion sets the map version the links' probes and replies carry. A link
// that is up tells a new one within an idle link's wait (I), busy or
// not.
func (n *Node) SetVersion(v uint64) {
	if n.version.Swap(v) == v {
		return
	}
	n.nmu.RLock()
	defer n.nmu.RUnlock()
	for _, nb := range n.neighbors {
		for _, l := range nb.all() {
			l.lmu.Lock()
			l.lv.UntoldSince = n.now()
			l.lmu.Unlock()
		}
	}
}

func (n *Node) heardVersion(l *link, f []byte) {
	if n.opts.OnVersion != nil && !l.nb.place {
		n.opts.OnVersion(l.nb.id, binary.BigEndian.Uint64(f[probeVersion:]))
	}
}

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

// TryPreferred makes the next Update try the first endpoints of the link to id at
// once, whatever became of them before (doc.go, "Switching"). The link carries on
// meanwhile if its endpoint is still in the table, in whatever place.
func (n *Node) TryPreferred(id NodeID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.tryPreferred = id
}

// Update keeps links whose endpoints didn't change, and the state of routes
// that stay. Entries naming no node, the node itself, or nowhere to go are
// skipped: the map's reader doesn't rule them out.
func (n *Node) Update(t Table) {
	want := make(map[NodeID]Link, len(t.Links))
	for _, l := range t.Links {
		if l.Node == (NodeID{}) || l.Node == n.id || want[l.Node].Endpoints != nil {
			continue
		}
		var eps []Endpoint
		for _, e := range l.Endpoints {
			if e.Dialer != nil {
				eps = append(eps, e)
			}
		}
		if len(eps) > 0 {
			want[l.Node] = Link{Node: l.Node, Endpoints: eps, Suspends: l.Suspends}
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
			rs = &routeState{hopChoice: hopChoice{to: r.Destination}}
		}
		rs.mu.Lock()
		rs.follows = r.Follow
		rs.setHops(hops)
		rs.mu.Unlock()
		routes[r.Destination] = rs
	}
	n.routes.Store(&routes)

	for id, d := range n.dials {
		l, ok := want[id]
		switch {
		case ok && (id == n.tryPreferred || d.suspends != l.Suspends && sameEndpoints(d.endpoints, l.Endpoints)):
			n.dials[id] = n.startDial(l, d)
		case !ok || !sameEndpoints(d.endpoints, l.Endpoints):
			d.stop()
			delete(n.dials, id)
		}
	}
	n.tryPreferred = NodeID{}
	for id, l := range want {
		if _, ok := n.dials[id]; !ok {
			n.dials[id] = n.startDial(l, nil)
		}
	}
	n.loops.Store(new(maps.Clone(n.dials)))
	n.checkRested()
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

func (n *Node) prune() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pruneLocked()
}

// Callers hold n.mu.
func (n *Node) pruneLocked() {
	used := make(map[NodeID]bool)
	for id := range n.dials {
		used[id] = true
	}
	for _, rs := range *n.routes.Load() {
		for _, h := range *rs.hops.Load() {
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
	for id, nb := range n.places {
		if len(nb.all()) == 0 {
			delete(n.places, id)
		}
	}
}

func (n *Node) allLinks() []*link {
	n.nmu.RLock()
	defer n.nmu.RUnlock()
	var out []*link
	for _, in := range []map[NodeID]*neighbor{n.neighbors, n.places} {
		for _, nb := range in {
			out = append(out, nb.all()...)
		}
	}
	return out
}

func sameEndpoints(a, b []Endpoint) bool {
	return slices.EqualFunc(a, b, sameEndpoint)
}

func sameEndpoint(x, y Endpoint) bool {
	return x.Transport == y.Transport && sameDialer(x.Dialer, y.Dialer) && x.Address == y.Address && x.ByEgressInterface == y.ByEgressInterface &&
		sameConfig(x.Config, y.Config) && sameConfig(x.Previous, y.Previous) && x.PreviousUntil.Equal(y.PreviousUntil)
}

func sameConfig(x, y transport.DialConfig) bool {
	return bytes.Equal(x.Credential, y.Credential) && bytes.Equal(x.Settings, y.Settings) && x.Shaping == y.Shaping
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
			n.addLink(peer, tl, false, transportName, -1, transport.Shaping{})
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
	for _, l := range n.allLinks() {
		l.close("the node stopped", nil)
	}
	n.wg.Wait()
	n.Rest(false)
	return nil
}

func (n *Node) lookupNeighbor(id NodeID) *neighbor {
	n.nmu.RLock()
	defer n.nmu.RUnlock()
	return n.neighbors[id]
}

// Liveness isn't watch's: it runs on each link's own timer. Without a link it stands still.
func (n *Node) watch() {
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	var pruned int64
	for {
		next := tick.C
		if len(n.allLinks()) == 0 {
			n.prune()
			next = nil // and the ticker's timer with it
		}
		select {
		case <-n.ctx.Done():
			return
		case <-n.linked:
			continue
		case <-next:
		}
		n.noticeSleep()
		now := n.now()
		if now-pruned >= int64(n.opts.DialTimeout) {
			n.prune()
			pruned = now
		}
		for _, l := range n.allLinks() {
			l.watchRemote()
			l.observe()
		}
	}
}

// handle owns b from then on.
func (n *Node) handle(l *link, b *[]byte) {
	f := *b
	now := n.now()
	switch f[0] {
	case kindProbe:
		if len(f) != probeSize {
			break
		}
		n.counters.controlReceived.Add(1)
		l.onFrame(now, f, probeSeq, 0)
		if closeNotice(f) {
			l.farEndCloses(goodbye(f))
			putBuf(b)
			return
		}
		n.heardVersion(l, f)
		f[0] = kindProbeReply
		l.sendControl(b)
		return
	case kindProbeReply:
		if len(f) != probeSize {
			break
		}
		n.counters.controlReceived.Add(1)
		l.onFrame(now, f, probeSeq, l.awaited(f))
		n.heardVersion(l, f)
		putBuf(b)
		return
	case kindJoin:
		if len(f) <= HeaderSize {
			break
		}
		l.onFrame(now, f, packetSeq, 0)
		n.handleJoin(l, f[HeaderSize:])
		putBuf(b)
		return
	case kindPacket:
		h, ok := parsePacket(f)
		if !ok || l.nb.place {
			break
		}
		l.onFrame(now, f, packetSeq, 0)
		// Packets moving to another of the neighbor's links hint that the
		// one they came on before went silent.
		if prev := l.nb.lastRecv.Swap(l); prev != nil && prev != l && !prev.closed() {
			prev.hint(now)
		}
		switch {
		case pathMessage(f[HeaderSize:]):
			n.handlePathMessage(l, h, b)
		case h.dst == n.id:
			n.deliver(h.src, l.nb.id, b)
		default:
			n.forward(l, h, b)
		}
		return
	}
	n.counters.malformed.Add(1)
	putBuf(b)
	if l.nb.place {
		l.close("a machine that may only ask to join sent something else", nil)
	}
}

func (l *link) farEndCloses(goodbye bool) {
	why := "the far end closed it"
	if goodbye && !l.dialed {
		why = "the far end suspended it"
		l.leaving.Store(true)
	}
	l.nb.fails(l, FailureClosed)
	l.close(why, nil)
}

func (n *Node) deliver(src, via NodeID, b *[]byte) {
	ps := (*n.peers.Load())[src]
	if ps == nil {
		n.counters.unknownPeer.Add(1)
		putBuf(b)
		return
	}
	ps.bind.Load().deliver(ps, via, b, n.now())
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
		to := rs.pick(n, from.nb.id, h.src)
		if to == nil {
			n.counters.noPath.Add(1)
			break
		}
		(*b)[1] = hops - 1
		size := uint64(len(*b)) // to.send owns b
		if to.send(b) {
			n.counters.forwarded.Add(1)
			n.counters.forwardedBytes.Add(size)
		}
		return
	}
	putBuf(b)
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
	// ForwardedBytes are theirs, in each direction once.
	ForwardedBytes uint64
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
	sent, delivered, forwarded, forwardedBytes      atomic.Uint64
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
		Sent: c.sent.Load(), Delivered: c.delivered.Load(), Forwarded: c.forwarded.Load(), ForwardedBytes: c.forwardedBytes.Load(),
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
	Node NodeID
	Up   bool
	// Suspended: there is no link because nobody has anything to say. The next packet
	// of the dialing end opens one.
	Suspended bool
	// Dialing: the first dial since the start, new endpoints or the suspension is under
	// way. After a suspension Suspended stays true meanwhile.
	Dialing bool
	// NeverUsed: it waits for the first packet to dial at all.
	NeverUsed bool
	UpFor     time.Duration
	// UpSince is on the node's clock; zero when down. Use it rather than
	// subtracting UpFor from a later clock reading, which moves it by the time
	// between the two.
	UpSince time.Time
	// DownSince is zero while up or suspended, and before a link was up.
	DownSince time.Time
	// LastFailure is why a link, or a dial, last failed; it stays once another is up.
	LastFailure Failure
	RTT         time.Duration
	Dialed      bool
	// Redials counts the fresh connections this node dialed because the link was
	// degraded.
	Redials uint64
	Links   []LinkStatus
}

// Failure is a code. A link that was suspended, or that the map no longer has, didn't fail.
type Failure string

const (
	FailureNoAnswer    Failure = "no_answer"
	FailureClosed      Failure = "closed"      // by the far end, or by what lies between
	FailureRefused     Failure = "refused"     // the far end doesn't know the link's secret
	FailureGivenUp     Failure = "given_up"    // by its transport
	FailureUnreachable Failure = "unreachable" // a dial failed at once
)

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
	// RTT is the probes' smoothed one, or a refresh's own. A busy link sends no probe by
	// itself; an idle link's MinRTT may be tens of seconds old.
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
	// is false before the first pull and on a link the node never asks.
	Health       transport.Report
	HealthPulled bool
	Diag         map[string]string
}

// Neighbors lists a node it dials without ever getting a link as down only once a dial
// has failed or DialTimeout has passed.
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
		c := n.candidate(nb.id, now)
		d, dialed := dialing[nb.id]
		st := NeighborStatus{Node: nb.id, Up: c.Up, Suspended: !c.Up && nb.isSuspended(), UpFor: c.UpFor, Dialed: dialed, Links: nb.status(now)}
		if l, _ := nb.pick(); l != nil {
			st.RTT = time.Duration(l.rtt.Load())
		}
		if dialed {
			st.Redials = d.redials.Load()
			if !st.Up {
				st.Dialing, st.NeverUsed = d.untold(st.Suspended)
			}
		}
		if c.Up {
			st.UpSince = n.wall(now - int64(c.UpFor))
		}
		st.LastFailure, st.DownSince = nb.lastFailure(st.Up || st.Suspended)
		out = append(out, st)
		delete(dialing, nb.id)
	}
	// A dialed node keeps its neighbor once it had a link (pruning spares
	// dialed nodes), so what is left never linked since its dial started.
	for id, d := range dialing {
		if dialing, neverUsed := d.untold(false); dialing || neverUsed {
			out = append(out, NeighborStatus{Node: id, Dialed: true, Dialing: dialing, NeverUsed: neverUsed})
		} else if f := d.failure.Load(); f != nil || now-d.started >= int64(n.dialTimeout(d.endpoints[0].Transport)) {
			st := NeighborStatus{Node: id, Dialed: true, Redials: d.redials.Load()}
			if f != nil {
				st.LastFailure = *f
			}
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b NeighborStatus) int { return bytes.Compare(a.Node[:], b.Node[:]) })
	return out
}
