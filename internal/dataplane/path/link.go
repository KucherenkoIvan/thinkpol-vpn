package path

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path/decide"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/redact"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type neighbor struct {
	node    *Node
	id      NodeID
	place   bool // in Node.places
	follows bool // this node's id is the higher: it sends where answers come from
	mu      sync.Mutex
	links   []*link
	active  *link // the link pick chose last (setActiveLocked)
	// pinned is a link this follower moved its traffic to: it sends there until
	// the leader's packets come on it too.
	pinned *link
	// carried is a link that took over from another while that was up, and
	// carriedSince when the neighbor has been up since, without a gap.
	carried      *link
	carriedSince int64

	lastRecv atomic.Pointer[link] // the link the neighbor's latest packet came on

	linked atomic.Bool // there has been a link, if only one that never came up
	standing

	failure   Failure
	downSince int64 // 0 unless down
}

// fails notes why l is about to close, if that leaves the neighbor without a link that
// is up. The first reason counts; up is false for a link being suspended.
func (nb *neighbor) fails(l *link, why Failure) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	other := slices.ContainsFunc(nb.links, func(x *link) bool { return x != l && x.up() })
	if l.up() && !other && !l.noted {
		nb.failure, l.noted = why, true
	}
}

func (nb *neighbor) dialFailed(d *dialLoop, why Failure) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	if nb.loop != d {
		return
	}
	nb.failure, nb.without = why, Down
	nb.settleLocked()
}

func (nb *neighbor) all() []*link {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	return slices.Clone(nb.links)
}

func (nb *neighbor) add(l *link) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	nb.links = append(nb.links, l)
	nb.linked.Store(true)
}

func (nb *neighbor) remove(l *link, why string) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	nb.links = slices.DeleteFunc(nb.links, func(x *link) bool { return x == l })
	// A link that is suspended has said so, and one that is no longer dialed says nothing
	// of what is dialed instead.
	if l.upSince.Load() != 0 && !slices.ContainsFunc(nb.links, (*link).up) && !l.leaving.Load() && why != noLongerDialed {
		nb.without = Down
	}
	nb.settleLocked()
	if nb.active == l {
		nb.active = nil
	}
	if nb.pinned == l {
		nb.pinned = nil
	}
	if nb.carried == l {
		nb.carried = nil
	}
}

func (nb *neighbor) setActiveLocked(l *link) {
	if nb.active != l {
		nb.active = l
		nb.node.linksChanged()
	}
}

// moveTo moves the traffic from prev to l. A follower pins l until the
// leader's packets come on it too, so both ends move before prev closes. The
// neighbor counts as up since prev came up, if it did.
func (nb *neighbor) moveTo(l, prev *link) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	nb.setActiveLocked(l)
	if nb.follows {
		nb.pinned = l
	}
	since := prev.upSince.Load()
	if nb.carried == prev {
		since = min(since, nb.carriedSince)
	}
	if since != 0 {
		nb.carried, nb.carriedSince = l, since
	}
}

func (nb *neighbor) upSince(l *link) int64 {
	since := l.upSince.Load()
	nb.mu.Lock()
	defer nb.mu.Unlock()
	if nb.carried == l {
		since = min(since, nb.carriedSince)
	}
	return since
}

// pick: the leader (the lower node id) keeps its active link while it is up,
// but moves to an accepted one the follower's packets come on if that is newer
// (moveTo, or a redial) or the active one is in doubt (the follower took the
// traffic back: dialLoop.move). The follower sends on a
// pinned link while that is up, else where the leader's latest packet came
// from, not its latest answer: an idle link's probe reply would draw it there.
func (nb *neighbor) pick() (*link, bool) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	if !nb.follows {
		if r, a := nb.lastRecv.Load(), nb.active; r != nil && r != a && !r.dialed && r.up() && (a == nil || r.created > a.created || a.doubted()) {
			nb.setActiveLocked(r)
		}
		if a := nb.active; a != nil && a.up() {
			return a, true
		}
	}
	if p := nb.pinned; p != nil && nb.follows {
		if p.up() {
			if nb.lastRecv.Load() == p {
				nb.pinned = nil
			}
			nb.setActiveLocked(p)
			return p, true
		}
		nb.pinned = nil
	}
	if r := nb.lastRecv.Load(); r != nil && r.up() && nb.follows {
		nb.setActiveLocked(r)
		return r, true
	}
	if a := nb.active; a != nil && a.up() {
		return a, true
	}
	var best *link
	var bestAnswer int64
	for _, l := range nb.links {
		if p := l.lastAnswer.Load(); l.up() && p > bestAnswer {
			best, bestAnswer = l, p
		}
	}
	if best != nil {
		nb.setActiveLocked(best)
		return best, true
	}
	if nb.active != nil {
		return nb.active, false
	}
	if len(nb.links) > 0 {
		return nb.links[len(nb.links)-1], false
	}
	return nil, false
}

func (nb *neighbor) status(now int64) []LinkStatus {
	nb.mu.Lock()
	links := slices.Clone(nb.links)
	out := make([]LinkStatus, 0, len(nb.links))
	for _, l := range nb.links {
		s := LinkStatus{
			Dialed: l.dialed, Transport: l.transport, Endpoint: int(l.endpoint.Load()), Active: l == nb.active,
			Up: l.up(), RTT: time.Duration(l.rtt.Load()),
			PacketsIn: l.packetsIn.Load(), PacketsOut: l.packetsOut.Load(),
			BytesIn: l.bytesIn.Load(), BytesOut: l.bytesOut.Load(), QueueFull: l.queueFull.Load(),
			WGControlQueueFull: l.wgControlQueueFull.Load(), QueueExpired: l.queueExpired.Load(),
		}
		if s.Up {
			s.UpFor = time.Duration(now - l.upSince.Load())
		}
		if h := l.health.Load(); h != nil {
			s.Health, s.HealthPulled = *h, true
		}
		l.lmu.Lock()
		s.MinRTT = time.Duration(l.pace.rtt.value())
		l.lmu.Unlock()
		out = append(out, s)
	}
	nb.mu.Unlock()
	// Outside the lock: a transport's Diag is its own code.
	for i, l := range links {
		out[i].Diag = l.tl.Diag()
	}
	return out
}

// Only the link a dial loop carries the traffic on is asked.
func (l *link) pullHealth() transport.Report {
	h := l.tl.Health()
	l.health.Store(&h)
	return h
}

// maxProbes is how many probes of one link may await a reply; older ones are
// forgotten.
const maxProbes = 8

type link struct {
	node      *Node
	nb        *neighbor
	tl        transport.Link
	dialed    bool
	transport string
	endpoint  atomic.Int32 // in the table's order, which a pick may change
	// until is when a dialed link's previous credential ends, zero for a link
	// on the current one. Only the dial loop touches it.
	until time.Time
	lanes

	leaving   atomic.Bool // suspended, or older than it looks: it takes no more traffic
	done      chan struct{}
	closeOnce sync.Once
	upCh      chan struct{} // closed once the link is up and the neighbor's state says so
	noted     bool          // why it closes, in nb.failure; under nb.mu

	// Node times in nanoseconds; zero is never.
	created    int64
	lastAnswer atomic.Int64
	lastIn     atomic.Int64
	upSince    atomic.Int64
	rtt        atomic.Int64 // probe round trip: smoothed, or a refresh's own

	lmu    sync.Mutex
	lv     decide.Liveness
	rand   io.Reader // the link's draws (linkRand)
	asking asking
	timer  *time.Timer
	armed  int64  // the deadline the timer is set for
	probed uint64 // probes sent: the latest one's token
	// measured, for a refresh, is closed with the next reply, or with the link.
	measured chan struct{}

	pmu    sync.Mutex
	probes map[uint64]int64 // token → when sent

	// health is nil on links never asked.
	health atomic.Pointer[transport.Report]

	packetsIn, packetsOut, bytesIn, bytesOut, queueFull atomic.Uint64
	wgControlQueueFull, queueExpired                    atomic.Uint64
	readFailures, writeFailures, tooLong                atomic.Uint64

	pace pace

	// For logs. remote is the watcher's alone, remoteID its tag.
	localPort        int
	remote, remoteID string
}

// An accepted link that isn't a shapedLink counts as unshaped.
type shapedLink interface{ Shaping() transport.Shaping }

func (n *Node) wakeupLimit(transportName string) time.Duration {
	return n.linkSettings.Load().links[transportName].timing().WakeupLimit
}

// idle is I's range.
func (n *Node) idle(transportName string) Range {
	if n.opts.Idle != (Range{}) {
		return n.opts.Idle
	}
	t := n.linkSettings.Load().links[transportName].timing()
	return Range{max(t.IdleCheckMin, transport.MinIdleCheck), max(t.IdleCheckMax, transport.MinIdleCheck)}
}

func (l *link) takeTiming() {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	// Read under the lock, so that the newest settings are the last written.
	l.lv.Idle, l.lv.WakeupLimit = decide.Range(l.node.idle(l.transport)), l.node.wakeupLimit(l.transport)
}

// dialTimeout is the longest a dial, and a link never answered, may take.
func (n *Node) dialTimeout(transportName string) time.Duration {
	return n.opts.DialTimeout + n.wakeupLimit(transportName)
}

// addLink probes the link at once: neither end counts a link as up before an
// answer.
func (n *Node) addLink(peer transport.Identity, tl transport.Link, dialed bool, transportName string, endpoint int, s transport.Shaping) *link {
	now := n.now()
	if sl, ok := tl.(shapedLink); ok && !dialed {
		s = sl.Shaping()
	}
	l := &link{
		tl: tl, node: n, dialed: dialed, transport: transportName,
		lanes: newLanes(n.opts),
		done:  make(chan struct{}), upCh: make(chan struct{}), created: now,
		probes:    make(map[uint64]int64),
		localPort: portOf(tl.LocalAddr()),
		rand:      n.linkRand(),
	}
	l.endpoint.Store(int32(endpoint)) //nolint:gosec // a map's list is short
	l.pace.rate.max = true
	l.initLiveness(now, decide.Timing{
		Burst: decide.Range(n.opts.Burst), Response: decide.Range(n.opts.Response), Idle: decide.Range(n.idle(transportName)),
		ControlHold: n.opts.ControlHold,
		// The far end's shaping isn't known here: it is taken to be this
		// end's, as the map sets both ends of a link.
		Delay:       2 * s.MaxDelay(),
		WakeupLimit: n.wakeupLimit(transportName), DialTimeout: n.dialTimeout(transportName),
	})
	l.remote = addrString(tl.RemoteAddr())
	l.remoteID = remoteTag(l.remote)
	// Found and joined under one lock, so pruning can't drop the neighbor in
	// between; joined before its goroutines start, so Close can't miss it, and
	// spawning fails once it has cancelled.
	n.nmu.Lock()
	l.nb = n.neighborLocked(peer)
	l.nb.add(l)
	n.nmu.Unlock()
	signal(n.linked)
	l.takeTiming() // SetLinks may just have missed it
	if !n.spawn(l.readLoop) || !n.spawn(l.writeLoop) {
		l.close("the node stopped", nil)
		return l
	}
	l.probe(now)
	return l
}

// Under n.nmu.
func (n *Node) neighborLocked(peer transport.Identity) *neighbor {
	id, in := peer.Node, n.neighbors
	if peer.Place {
		in = n.places
	}
	if in[id] == nil {
		in[id] = &neighbor{node: n, id: id, place: peer.Place, follows: bytes.Compare(n.id[:], id[:]) > 0}
	}
	return in[id]
}

func (l *link) up() bool { return l.upSince.Load() != 0 && !l.leaving.Load() && !l.closed() }

func (l *link) doubted() bool {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	return l.lv.Doubted()
}

// No network address: like Status, logs may leave the device. The local port
// and the far end's tag tell a NAT rebind or a new socket apart.
func (l *link) logAttrs(now int64) []any {
	attrs := []any{"neighbor", l.nb.id, "transport", l.transport, "dialed", l.dialed, "local_port", l.localPort, "remote", l.remoteID}
	if l.dialed {
		attrs = append(attrs, "endpoint", l.endpoint.Load())
	}
	if rtt := l.rtt.Load(); rtt != 0 {
		attrs = append(attrs, "rtt", time.Duration(rtt).Round(time.Millisecond))
	}
	if now == 0 {
		return attrs
	}
	ago := func(t int64) any {
		if t == 0 {
			return "never"
		}
		return time.Duration(now - t).Round(time.Millisecond)
	}
	return append(attrs, "age", time.Duration(now-l.created).Round(time.Millisecond),
		"last_answer", ago(l.lastAnswer.Load()), "last_in", ago(l.lastIn.Load()),
		"packets_in", l.packetsIn.Load(), "packets_out", l.packetsOut.Load())
}

func (l *link) closed() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

func (l *link) close(why string, err error) {
	l.closeOnce.Do(func() {
		close(l.done)
		now := l.node.now()
		// Read before the transport closes, which ends a blocked write.
		rules := l.livenessAttrs(now)
		l.lmu.Lock()
		if l.timer != nil {
			l.timer.Stop()
		}
		l.measuredLocked()
		l.lmu.Unlock()
		if s, ok := l.tl.(transport.Suspender); ok && l.leaving.Load() && why != machineSlept {
			s.Suspend()
		} else {
			_ = l.tl.Close()
		}
		l.nb.remove(l, why)
		defer l.node.linksChanged()
		attrs := append([]any{"reason", why}, l.logAttrs(now)...)
		attrs = append(attrs, rules...)
		if err != nil {
			attrs = append(attrs, "err", redact.Error(err))
		}
		if up := l.upSince.Load(); up != 0 {
			// From its first answer to its last: not the silence before
			// the close.
			attrs = append(attrs, "proven_for", time.Duration(l.lastAnswer.Load()-up).Round(time.Millisecond))
			l.node.opts.Log.Info("link closed", attrs...)
			return
		}
		l.node.opts.Log.Debug("link closed before it came up", attrs...)
	})
}

func (l *link) failed(op string, count *atomic.Uint64, err error) {
	level := slog.LevelDebug
	if count.Add(1) == 1 {
		level = slog.LevelInfo
	}
	l.node.opts.Log.Log(context.Background(), level, "link "+op+" failed", append(l.logAttrs(0), "err", redact.Error(err))...)
}

// refusedTooLong warns once: what the overlay sends at that size is lost until
// the link's network MTU is set lower (the map's link_mtu, or the node's
// transports.udp.options.max_send_mtu).
func (l *link) refusedTooLong(size int, err error) {
	level := slog.LevelDebug
	if l.tooLong.Add(1) == 1 {
		level = slog.LevelWarn
	}
	l.node.opts.Log.Log(context.Background(), level, "link refused a packet as too long for its network",
		append(l.logAttrs(0), "frame_bytes", size, "err", redact.Error(err))...)
}

// watchRemote logs a NAT rebind the listener follows. Only the node's watcher
// calls it.
func (l *link) watchRemote() {
	a := addrString(l.tl.RemoteAddr())
	if a == l.remote {
		return
	}
	prev := l.remoteID
	l.remote, l.remoteID = a, remoteTag(a)
	l.node.opts.Log.Info("link remote moved", append(l.logAttrs(0), "previous", prev)...)
}

// processKey keys remoteTag: tags stay comparable within one process, and
// no table of addresses turns them back into addresses.
var processKey = func() []byte {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return k
}()

func remoteTag(addr string) string {
	if addr == "" {
		return ""
	}
	m := hmac.New(sha256.New, processKey)
	m.Write([]byte(addr))
	return hex.EncodeToString(m.Sum(nil)[:4])
}

func addrString(a net.Addr) string {
	if a == nil {
		return ""
	}
	return a.String()
}

func portOf(a net.Addr) int {
	if ap, err := netip.ParseAddrPort(addrString(a)); err == nil {
		return int(ap.Port())
	}
	return 0
}

type queuedFrame struct {
	b  *[]byte
	at int64
}

type lanes struct {
	control   chan queuedFrame // probes, replies and close notices
	wgControl chan queuedFrame // WireGuard handshake messages and keepalives
	queue     chan queuedFrame

	// Only the writer touches these.
	wgControlRun int // WireGuard control frames written in a row while packets waited
	codel        codel
}

func newLanes(o Options) lanes {
	return lanes{
		control:   make(chan queuedFrame, maxProbes+1),
		wgControl: make(chan queuedFrame, wgControlLane),
		queue:     make(chan queuedFrame, o.QueueLen),
	}
}

// WireGuard sends an initiation per peer at most every REKEY_TIMEOUT (5 s), a
// response per initiation, cookie replies under load only and a keepalive per
// peer at most every 10 s: a relay's lane serves many peers.
const wgControlLane = 32

// wgControlBurst keeps a flood of WireGuard control frames (anything can be
// shaped like one) from stopping packets.
const wgControlBurst = 4

// send owns b from then on.
func (l *link) send(b *[]byte) bool {
	if wgControlFrame(*b) {
		return l.enqueue(l.wgControl, b, &l.wgControlQueueFull, &l.node.counters.wgControlQueueFull)
	}
	return l.enqueue(l.queue, b, &l.queueFull, &l.node.counters.queueFull)
}

// Ahead of packets, so a busy link still proves itself.
func (l *link) sendControl(b *[]byte) bool {
	if l.leaving.Load() { // nothing follows the goodbye
		putBuf(b)
		return false
	}
	return l.enqueue(l.control, b, &l.queueFull, &l.node.counters.queueFull)
}

func (l *link) enqueue(q chan queuedFrame, b *[]byte, linkFull, nodeFull *atomic.Uint64) bool {
	if !l.closed() {
		select {
		case q <- queuedFrame{b: b, at: l.node.now()}:
			return true
		default:
			linkFull.Add(1)
			nodeFull.Add(1)
		}
	}
	putBuf(b)
	return false
}

// next takes whatever waits before a closed link ends the wait.
func (l *link) next() (*[]byte, bool) {
	select {
	case q := <-l.control:
		return q.b, true
	default:
	}
	if l.wgControlRun < wgControlBurst || len(l.queue) == 0 {
		select {
		case q := <-l.wgControl:
			l.wgControlRun++
			return q.b, true
		default:
		}
	}
	select {
	case q := <-l.queue:
		return l.admit(q), true
	default:
	}
	select {
	case <-l.done:
		return nil, false
	case q := <-l.control:
		return q.b, true
	case q := <-l.wgControl:
		l.wgControlRun++
		return q.b, true
	case q := <-l.queue:
		return l.admit(q), true
	}
}

// The time CoDel measures runs from send to here: a transport that holds the
// writer (Jitter, BatchWindow) counts as waiting in the queue.
func (l *link) admit(q queuedFrame) *[]byte {
	l.wgControlRun = 0
	return l.codel.dequeue(l.node.now(), q, l).b
}

func (l *link) pop() queuedFrame { return <-l.queue }

func (l *link) waiting() bool {
	return len(l.control) > 0 || len(l.queue) > 0 || len(l.wgControl) > 0
}

func (l *link) more() bool { return len(l.queue) > 0 }

func (l *link) expire(q queuedFrame) {
	putBuf(q.b)
	l.queueExpired.Add(1)
	l.node.counters.queueExpired.Add(1)
}

// isLast: l closes behind f. A goodbye of the dialing end's waits for its answer.
func (l *link) isLast(f []byte) bool { return closeNotice(f) && (!l.dialed || !goodbye(f)) }

func (l *link) writeLoop() {
	if w, ok := l.tl.(transport.BatchWriter); ok && w.Batching() {
		l.writeBatches(w)
		return
	}
	for {
		b, ok := l.next()
		if !ok {
			return
		}
		f := *b
		size, last, control := len(f), l.isLast(f), livenessFrame(f)
		err := l.write(f, control)
		putBuf(b)
		if err == nil {
			l.countOut(size, control)
		} else if !l.writeFailed(size, err) {
			return
		}
		if last {
			l.close(l.closeReason(), nil)
			return
		}
	}
}

func (l *link) countOut(size int, control bool) {
	l.packetsOut.Add(1)
	l.bytesOut.Add(uint64(size))
	if control {
		l.node.counters.controlSent.Add(1)
	}
}

func (l *link) transportClosed(err error) {
	if !errors.Is(err, transport.ErrSuperseded) { // by the far end's next link
		l.nb.fails(l, FailureClosed)
	}
	l.close(l.endedAs("the transport closed it"), err)
}

// writeFailed reports whether the link is still open.
func (l *link) writeFailed(size int, err error) bool {
	switch {
	case errors.Is(err, net.ErrClosed):
		l.transportClosed(err)
		return false
	case errors.Is(err, transport.ErrPacketTooLong) || errors.Is(err, transport.ErrPacketSize):
		l.node.counters.tooLarge.Add(1)
		l.refusedTooLong(size, err)
	default:
		l.node.counters.writeFailed.Add(1)
		l.failed("write", &l.writeFailures, err)
	}
	return true
}

type stamp struct {
	seq     uint32
	expects bool // an answer
}

// Only the writer stamps.
func (l *link) stampLocked(f []byte) stamp {
	lv := &l.lv
	lv.Latest++
	off, expects := probeSeq, f[0] == kindProbe && !closeNotice(f)
	switch f[0] {
	case kindPacket:
		off, expects = packetSeq, !keepalive(f[HeaderSize:])
	case kindJoin:
		off = packetSeq
	}
	binary.BigEndian.PutUint32(f[off:], lv.Latest)
	binary.BigEndian.PutUint32(f[off+4:], lv.Recv)
	if livenessFrame(f) {
		version := l.node.version.Load()
		if l.nb.place {
			version = 0
		}
		binary.BigEndian.PutUint64(f[probeVersion:], version)
	}
	return stamp{seq: lv.Latest, expects: expects}
}

// A refused frame, the newest stamped, never happened.
func (l *link) settleLocked(s stamp, w int64, err error) {
	if err != nil {
		if l.lv.Latest == s.seq {
			l.lv.Latest--
		}
		return
	}
	l.pace.timeLocked(s.seq, w, s.expects, int64(l.node.opts.Response.Max))
	if s.expects {
		l.lv.Wrote(w)
		l.armLocked(w)
	}
}

func (l *link) write(f []byte, control bool) error {
	l.lmu.Lock()
	w := l.beginWriteLocked()
	s := l.stampLocked(f)
	l.lmu.Unlock()
	var err error
	if control {
		// A transport that shapes may hold these a while; round trips
		// measured with them are upper bounds.
		err = transport.WriteControl(l.tl, f)
	} else {
		err = l.tl.WritePacket(f)
	}
	l.lmu.Lock()
	defer l.lmu.Unlock()
	l.endWriteLocked()
	l.settleLocked(s, w, err)
	return err
}

func (l *link) readLoop() {
	failures := 0
	for {
		b := getBuf()
		n, err := l.tl.ReadPacket(*b)
		if err != nil {
			putBuf(b)
			if errors.Is(err, net.ErrClosed) {
				l.transportClosed(err)
				return
			}
			l.node.counters.readFailed.Add(1)
			l.failed("read", &l.readFailures, err)
			// Any other error loses one packet; don't spin on a run of them.
			if failures++; failures > 3 {
				select {
				case <-l.done:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
			continue
		}
		failures = 0
		if n == 0 {
			putBuf(b)
			continue
		}
		l.lastIn.Store(l.node.now())
		l.packetsIn.Add(1)
		l.bytesIn.Add(uint64(n))
		*b = (*b)[:n]
		l.node.handle(l, b)
	}
}

func (l *link) probe(now int64) {
	l.lmu.Lock()
	l.probed++
	token := l.probed
	l.armLocked(now)
	l.lmu.Unlock()
	l.pmu.Lock()
	if len(l.probes) >= maxProbes {
		var oldest uint64
		first := true
		for t, at := range l.probes {
			if first || at < l.probes[oldest] {
				oldest, first = t, false
			}
		}
		delete(l.probes, oldest)
	}
	l.probes[token] = now
	l.pmu.Unlock()
	b := getBuf()
	f := (*b)[:probeSize]
	clear(f)
	f[0] = kindProbe
	binary.BigEndian.PutUint64(f[2:], token)
	*b = f
	l.sendControl(b)
}

// awaited returns 0 for a reply to no probe the link is waiting for.
func (l *link) awaited(f []byte) int64 {
	token := binary.BigEndian.Uint64(f[2:])
	l.pmu.Lock()
	defer l.pmu.Unlock()
	sent, ok := l.probes[token]
	if !ok {
		return 0
	}
	delete(l.probes, token)
	return sent
}
