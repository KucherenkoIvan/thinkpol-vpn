package gate

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Counts are what one listener did.
type Counts struct {
	ID uint32
	// Routed counts datagrams or connections that authenticated as a link of a
	// served space, NoSpace those of a space not served any more.
	Routed, Unauthenticated, NoSpace uint64
	// StreamsOverloaded counts connections past maxRoutingStreams, sent to the
	// camouflage. StreamsBoundClosed counts those the transport closed past its
	// own bounds: a flood, or splices pinned open.
	StreamsOverloaded, StreamsBoundClosed uint64
	// SocketDrops counts datagrams the kernel dropped before we read them, a run it
	// had joined as one; 0 where the OS doesn't say.
	SocketDrops uint64
	// Refused counts the peer links the router can't use, e.g. two links
	// sharing a secret: both are dropped rather than one guessed.
	Refused int
}

const (
	// streamRouteTimeout bounds how long a new connection may take to show
	// the router who it is.
	streamRouteTimeout = 10 * time.Second
	// maxRoutingStreams bounds the connections one listener has in their
	// routing work at once (until RouteStream's waiting); more go straight to
	// the camouflage. Connections waiting on their dialer's bytes are the
	// transport's own bound.
	maxRoutingStreams = 1024
)

// workerSockets is a running worker's end of the shared listeners. Both sends must not
// block.
type workerSockets struct {
	data interface {
		TrySendDatagrams(*ipc.Datagrams) error
	}
	control interface{ TrySend(ipc.Message) error }
}

// shared is what the gate does with the node's public listeners. No send to a worker
// blocks, so one stuck worker never holds up another space's traffic.
type shared struct {
	reg *transport.Registry
	log *slog.Logger
	now func() time.Time

	routingLimit int
	// camouflage gets what a datagram listener turns away (tests); nil drops it.
	camouflage transport.Camouflage

	mu sync.Mutex // guards the fields down to the routers
	// listeners are all, those being opened too; byID has those that serve.
	listeners map[uint32]*publicListener
	tables    map[string]*transport.PeerTable
	// One router per transport, shared by all its listeners and kept across
	// their reopens: replay state is per credential, not per socket.
	packetRouters map[string]transport.PacketRouter
	streamRouters map[string]transport.StreamRouter

	// Read on every datagram, so swapped as a whole.
	routes atomic.Pointer[map[transport.SpaceID]*route]
	byID   atomic.Pointer[map[uint32]*publicListener]
}

func newShared(reg *transport.Registry, log *slog.Logger, now func() time.Time) *shared {
	s := &shared{
		reg: reg, log: log, now: now, routingLimit: maxRoutingStreams,
		listeners: map[uint32]*publicListener{}, tables: map[string]*transport.PeerTable{},
		packetRouters: map[string]transport.PacketRouter{}, streamRouters: map[string]transport.StreamRouter{},
	}
	s.routes.Store(&map[transport.SpaceID]*route{})
	s.byID.Store(&map[uint32]*publicListener{})
	return s
}

type counters struct {
	forwarded, forwardedBytes, streams, stale, replayed, noWorker, workerFull,
	streamsRefused, replies, replyBytes, repliesNotAllowed, repliesNoListener,
	replyErrors, replyPeersEvicted atomic.Uint64
}

func (c *counters) snapshot() ipc.SharedCounters {
	return ipc.SharedCounters{
		Forwarded: c.forwarded.Load(), ForwardedBytes: c.forwardedBytes.Load(), Streams: c.streams.Load(),
		Stale: c.stale.Load(), Replayed: c.replayed.Load(),
		NoWorker: c.noWorker.Load(), WorkerFull: c.workerFull.Load(),
		StreamsRefused: c.streamsRefused.Load(),
		Replies:        c.replies.Load(), ReplyBytes: c.replyBytes.Load(),
		RepliesNotAllowed: c.repliesNotAllowed.Load(), RepliesNoListener: c.repliesNoListener.Load(),
		ReplyErrors:       c.replyErrors.Load(),
		ReplyPeersEvicted: c.replyPeersEvicted.Load(),
	}
}

type publicListener struct {
	Listener
	udp     transport.BatchConn
	packets transport.PacketRouter
	ln      transport.StreamListener
	streams transport.StreamRouter
	camo    transport.Camouflage // a datagram listener's
	ctx     context.Context      // ends when the listener closes
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	routing chan struct{} // a token per stream being routed

	routed, unauthenticated, noSpace, streamsOverloaded, streamsBoundClosed atomic.Uint64
}

func (pl *publicListener) rejected() []transport.PeerError {
	if pl.packets != nil {
		return pl.packets.Rejected()
	}
	return pl.streams.Rejected()
}

// setSpaces makes the credential tables and the routes those of inbound. Every entry's
// Space is stamped with the space it is listed under, whatever it said.
func (s *shared) setSpaces(inbound map[transport.SpaceID]map[string][]transport.PeerLink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Routes before tables: a link that authenticates has a route.
	old := *s.routes.Load()
	routes := make(map[transport.SpaceID]*route, len(inbound))
	for space := range inbound {
		r := old[space]
		if r == nil {
			r = &route{peers: newReplyPeers()}
		}
		routes[space] = r
	}
	s.routes.Store(&routes)
	merged := map[string][]transport.PeerLink{}
	for _, space := range slices.SortedFunc(maps.Keys(inbound), func(a, b transport.SpaceID) int { return bytes.Compare(a[:], b[:]) }) {
		for name, links := range inbound[space] {
			for _, pl := range links {
				pl.Peer.Space = space
				merged[name] = append(merged[name], pl)
			}
		}
	}
	for name, links := range merged {
		s.table(name).Set(links)
	}
	for name, t := range s.tables {
		if _, ok := merged[name]; !ok {
			t.Set(nil)
		}
	}
}

func (s *shared) dropExpired() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tables {
		t.DropExpired()
	}
}

// s.mu held.
func (s *shared) table(name string) *transport.PeerTable {
	t := s.tables[name]
	if t == nil {
		t = transport.NewPeerTable()
		s.tables[name] = t
	}
	return t
}

// One router per transport, over its merged table.
func (s *shared) packetRouter(name string, t transport.PacketRoutable) transport.PacketRouter {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.packetRouters[name]
	if r == nil {
		r = t.PacketRouter(s.table(name))
		s.packetRouters[name] = r
	}
	return r
}

// One router per transport, over its merged table.
func (s *shared) streamRouter(name string, t transport.StreamRoutable) transport.StreamRouter {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.streamRouters[name]
	if r == nil {
		r = t.StreamRouter(s.table(name))
		s.streamRouters[name] = r
	}
	return r
}

// Socket is a public one the supervisor bound: a datagram socket, or, by Listen, a
// stream one that refuses connections until then.
type Socket struct {
	Packets *net.UDPConn
	Listen  func() (net.Listener, error)
}

// add is before serve, so that an order to close l finds it.
func (s *shared) add(l Listener) *publicListener {
	pl := &publicListener{Listener: l, camo: transport.OrDrop(s.camouflage), routing: make(chan struct{}, s.routingLimit)}
	pl.ctx, pl.cancel = context.WithCancel(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners[l.ID] = pl
	return pl
}

// serve returns once pl serves on so. A stream transport's checks may take seconds, or
// until pl is closed.
func (s *shared) serve(pl *publicListener, so Socket) error {
	if err := pl.open(s, so); err != nil {
		s.closeListener(pl.ID)
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listeners[pl.ID] != pl { // closed meanwhile
		pl.close()
		return net.ErrClosed
	}
	s.setServing(func(byID map[uint32]*publicListener) { byID[pl.ID] = pl })
	pl.wg.Add(1)
	if pl.udp != nil {
		go s.serveDatagrams(pl)
	} else {
		go s.serveStreams(pl)
	}
	return nil
}

func (pl *publicListener) open(s *shared, so Socket) (err error) {
	t, _ := s.reg.Get(pl.Transport)
	pt, packets := t.(transport.PacketRoutable)
	st, streams := t.(transport.StreamRoutable)
	switch {
	case packets && so.Packets != nil:
		pl.udp, pl.packets = transport.NewBatchConn(so.Packets), s.packetRouter(pl.Transport, pt)
	case streams && so.Listen != nil:
		pl.streams = s.streamRouter(pl.Transport, st)
		pl.ln, err = st.ListenStream(pl.ctx, pl.Settings, so.Listen, pl.streams)
	default:
		err = fmt.Errorf("transport %q can't serve on such a socket", pl.Transport)
	}
	return err
}

// s.mu held.
func (s *shared) setServing(change func(map[uint32]*publicListener)) {
	byID := maps.Clone(*s.byID.Load())
	change(byID)
	s.byID.Store(&byID)
}

func (s *shared) closeListener(id uint32) {
	s.mu.Lock()
	pl, served := s.listeners[id], (*s.byID.Load())[id] != nil
	delete(s.listeners, id)
	s.setServing(func(byID map[uint32]*publicListener) { delete(byID, id) })
	s.mu.Unlock()
	switch {
	case served:
		pl.close()
	case pl != nil:
		pl.cancel() // serve closes it
	}
}

func (pl *publicListener) camouflage() transport.Camouflage {
	if pl.ln != nil {
		return pl.ln.Camouflage()
	}
	return pl.camo
}

func (pl *publicListener) close() {
	pl.cancel()
	if pl.udp != nil {
		_ = pl.udp.Close()
	}
	if pl.ln != nil {
		_ = pl.ln.Close()
	}
	pl.wg.Wait()
}

func (pl *publicListener) closed() bool { return pl.ctx.Err() != nil }

func (pl *publicListener) counts() Counts {
	var socketDrops uint64
	if c, ok := pl.udp.(interface{ Dropped() uint64 }); ok {
		socketDrops = c.Dropped()
	}
	return Counts{
		ID:     pl.ID,
		Routed: pl.routed.Load(), Unauthenticated: pl.unauthenticated.Load(), NoSpace: pl.noSpace.Load(),
		StreamsOverloaded: pl.streamsOverloaded.Load(), StreamsBoundClosed: pl.streamsBoundClosed.Load(),
		SocketDrops: socketDrops, Refused: len(pl.rejected()),
	}
}

func (s *shared) counts() []Counts {
	byID := *s.byID.Load()
	out := make([]Counts, 0, len(byID))
	for _, pl := range byID {
		out = append(out, pl.counts())
	}
	slices.SortFunc(out, func(a, b Counts) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func (s *shared) counters(space transport.SpaceID) ipc.SharedCounters {
	if r := (*s.routes.Load())[space]; r != nil {
		return r.counters.snapshot()
	}
	return ipc.SharedCounters{}
}

func (s *shared) close() {
	s.mu.Lock()
	ids := slices.Collect(maps.Keys(s.listeners))
	s.mu.Unlock()
	for _, id := range ids {
		s.closeListener(id)
	}
}

// attach routes space's traffic to a running worker's sockets until detach is called.
func (s *shared) attach(space transport.SpaceID, ws *workerSockets) (detach func()) {
	r := (*s.routes.Load())[space]
	if r == nil {
		return func() {} // dropped since: its worker is being stopped
	}
	r.end.Store(ws)
	return func() { r.end.CompareAndSwap(ws, nil) }
}

func (s *shared) serveDatagrams(pl *publicListener) {
	defer pl.wg.Done()
	var out outgoing
	var pause time.Duration
	for {
		ds, err := pl.udp.ReadBatch()
		if err != nil {
			if pl.closed() || errors.Is(err, net.ErrClosed) {
				return
			}
			// e.g. an ICMP error surfacing on the socket
			pause = min(max(2*pause, time.Millisecond), 100*time.Millisecond)
			time.Sleep(pause)
			continue
		}
		pause = 0
		for _, d := range ds {
			if !s.routeDatagram(pl, d, &out) {
				pl.camouflage().Datagram(d.B, d.From)
			}
		}
		s.flush(&out)
	}
}

// outgoing is what one space's worker is about to be sent.
type outgoing struct {
	r   *route
	msg ipc.Datagrams
	n   int
	// size is of the datagrams alone.
	size int
}

// routeDatagram reports whether d was a space's own. It goes to the worker with out.
func (s *shared) routeDatagram(pl *publicListener, d transport.Datagram, out *outgoing) bool {
	peer, verdict := pl.packets.RouteDatagram(d.B)
	if verdict == transport.Unknown {
		pl.unauthenticated.Add(1)
		return false
	}
	r := (*s.routes.Load())[peer.Space]
	switch {
	case r == nil:
		pl.noSpace.Add(1)
	case verdict == transport.Stale:
		r.counters.stale.Add(1)
	case verdict == transport.Replayed:
		r.counters.replayed.Add(1)
	case verdict == transport.Routed:
		pl.routed.Add(1)
		s.forward(out, r, pl.ID, peer.Node, d.From.(*net.UDPAddr).AddrPort(), d.B)
		return true
	}
	return false
}

func (s *shared) forward(out *outgoing, r *route, listener uint32, node transport.NodeID, from netip.AddrPort, d []byte) {
	if r.end.Load() == nil {
		r.counters.noWorker.Add(1)
		return
	}
	key := keyOf(listener, from)
	// Remembered before the worker has the datagram: the worker is another
	// process and may answer before flush returns. A failed hand-off still
	// counts: the datagram was authenticated, fresh and not replayed, which is
	// all the reply rule asks.
	if r.peers.remember(node, key, from, s.now()) {
		r.counters.replyPeersEvicted.Add(1)
	}
	h := ipc.DatagramHeader{Listener: listener, Remote: key.addr}
	if r != out.r || !out.msg.Add(h, d) {
		s.flush(out)
		out.r = r
		out.msg.Add(h, d)
	}
	out.n++
	out.size += len(d)
}

// flush doesn't block on the worker.
func (s *shared) flush(out *outgoing) {
	if out.n == 0 {
		return
	}
	r, n := out.r, uint64(out.n)
	err := net.ErrClosed
	if ws := r.end.Load(); ws != nil {
		err = ws.data.TrySendDatagrams(&out.msg)
	}
	switch {
	case err == nil:
		r.counters.forwarded.Add(n)
		r.counters.forwardedBytes.Add(uint64(out.size))
	case errors.Is(err, ipc.ErrFull):
		r.counters.workerFull.Add(n)
	default:
		r.counters.noWorker.Add(n) // its socket is going away
	}
	out.msg.Reset()
	out.r, out.n, out.size = nil, 0, 0
}

// serveStreams routes each connection on its own goroutine, so a slow one holds up no
// other.
func (s *shared) serveStreams(pl *publicListener) {
	defer pl.wg.Done()
	var pause time.Duration
	for {
		conn, err := pl.ln.Accept()
		if err != nil {
			if pl.closed() || errors.Is(err, net.ErrClosed) {
				return
			}
			pause = min(max(2*pause, 5*time.Millisecond), time.Second)
			time.Sleep(pause)
			continue
		}
		pause = 0
		select {
		case pl.routing <- struct{}{}:
		default:
			pl.streamsOverloaded.Add(1)
			pl.camouflage().Stream(conn, nil)
			continue
		}
		pl.wg.Add(1)
		go func() {
			defer pl.wg.Done()
			done := sync.OnceFunc(func() { <-pl.routing })
			defer done()
			s.routeStream(pl, conn, done)
		}()
	}
}

// routeStream: what the listener turns away it sends to its camouflage itself. waiting
// lets go of the connection's routing slot.
func (s *shared) routeStream(pl *publicListener, conn net.Conn, waiting func()) {
	_ = conn.SetReadDeadline(s.now().Add(streamRouteTimeout))
	stop := context.AfterFunc(pl.ctx, func() { _ = conn.SetReadDeadline(time.Unix(1, 0)) })
	serves := func(peer transport.Identity) bool { return (*s.routes.Load())[peer.Space] != nil }
	h, verdict := pl.ln.RouteStream(conn, serves, waiting)
	stop()
	var r *route
	if verdict != transport.StreamUnknown && verdict != transport.StreamBoundClosed {
		r = (*s.routes.Load())[h.Peer.Space]
	}
	switch {
	case verdict == transport.StreamUnknown:
		pl.unauthenticated.Add(1)
		return
	case verdict == transport.StreamBoundClosed:
		pl.streamsBoundClosed.Add(1)
		return
	case verdict == transport.StreamUnserved || r == nil:
		pl.noSpace.Add(1)
		h.Close() // a space dropped since it was asked
		return
	case verdict == transport.StreamStale:
		r.counters.stale.Add(1)
		return
	case verdict == transport.StreamReplayed:
		r.counters.replayed.Add(1)
		return
	}
	_ = h.Conn.SetReadDeadline(time.Time{})
	pl.routed.Add(1)
	defer h.Close() // the worker has its own descriptors
	ws := r.end.Load()
	if ws == nil {
		r.counters.streamsRefused.Add(1)
		return
	}
	files, err := filesOf(h)
	if err != nil {
		r.counters.streamsRefused.Add(1)
		s.log.Warn("handing over a connection", "err", err)
		return
	}
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	var target *os.File
	if len(files) == 2 {
		target = files[1]
	}
	m := ipc.StreamMessage(ipc.Stream{Listener: pl.ID, Consumed: h.Consumed, TargetRead: h.TargetRead, Learned: h.Learned}, files[0], target)
	if err := ws.control.TrySend(m); err != nil {
		r.counters.streamsRefused.Add(1)
		return
	}
	r.counters.streams.Add(1)
}

// filesOf duplicates the descriptors of a handoff's connection and of its target, if any.
func filesOf(h transport.StreamHandoff) ([]*os.File, error) {
	f, err := fileOf(h.Conn)
	if err != nil {
		return nil, err
	}
	if h.Target == nil {
		return []*os.File{f}, nil
	}
	tf, err := fileOf(h.Target)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return []*os.File{f, tf}, nil
}

func fileOf(conn net.Conn) (*os.File, error) {
	fc, ok := conn.(interface{ File() (*os.File, error) })
	if !ok {
		return nil, fmt.Errorf("a %T has no descriptor to hand over", conn)
	}
	return fc.File()
}
