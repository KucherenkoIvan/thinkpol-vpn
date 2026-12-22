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
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type neighbor struct {
	node    *Node
	id      NodeID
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
}

func (nb *neighbor) remove(l *link) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	nb.links = slices.DeleteFunc(nb.links, func(x *link) bool { return x == l })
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

// promote moves the traffic from prev to l. A follower pins l until the
// leader's packets come on it too, so both ends move before prev closes. The
// neighbor counts as up since prev came up, if it did.
func (nb *neighbor) promote(l, prev *link) {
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
// (promote, or a redial) or the active one is in doubt (the follower took the
// traffic back to its fallback: handOver). The follower sends on a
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

func (nb *neighbor) describe(c *Candidate, now int64) {
	l, up := nb.pick()
	c.Up, c.Linked = up, l != nil
	if l != nil {
		c.RTT = time.Duration(l.rtt.Load())
		if up {
			c.UpFor = time.Duration(now - nb.upSince(l))
		}
	}
}

func (nb *neighbor) status(now int64) []LinkStatus {
	nb.mu.Lock()
	links := slices.Clone(nb.links)
	out := make([]LinkStatus, 0, len(nb.links))
	for _, l := range nb.links {
		s := LinkStatus{
			Dialed: l.dialed, Transport: l.transport, Endpoint: l.endpoint, Active: l == nb.active,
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

// Only links this node dialed are asked (docs/design/link-health.md): the
// accepting end acts through liveness and the shadow rule.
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
	endpoint  int
	lanes

	done      chan struct{}
	closeOnce sync.Once
	upCh      chan struct{} // closed when the link comes up

	// Node times in nanoseconds; zero is never.
	created    int64
	lastAnswer atomic.Int64
	lastIn     atomic.Int64
	upSince    atomic.Int64
	rtt        atomic.Int64 // smoothed probe round trip

	delay int64 // D: both ends' shaping delay
	idle  Range // I's range, the transport's

	lmu    sync.Mutex
	lv     liveness
	rand   io.Reader // the link's draws (linkRand)
	timer  timer
	armed  int64  // the deadline the timer is set for
	probed uint32 // probes sent: the next one's token

	pmu    sync.Mutex
	probes map[uint64]int64 // token → when sent

	// health is nil before the first pull, once the traffic moved off the link
	// (handOver), and on links never asked.
	health atomic.Pointer[transport.Report]
	// Only the dial loop that dialed the link touches meter.
	meter lossMeter

	packetsIn, packetsOut, bytesIn, bytesOut, queueFull atomic.Uint64
	wgControlQueueFull, queueExpired                    atomic.Uint64
	readFailures, writeFailures, tooLong                atomic.Uint64

	// dataOut leaves out probes, replies and close notices.
	dataOut atomic.Uint64
	// dataIn is the node time a packet, not a probe or reply, last came in.
	dataIn atomic.Int64

	pace pace

	// For logs. remote is the watcher's alone, remoteID its tag.
	localPort        int
	remote, remoteID string
}

// An accepted link that isn't a shapedLink counts as unshaped.
type shapedLink interface{ Shaping() transport.Shaping }

// addLink probes the link at once: neither end counts a link as up before an
// answer.
func (n *Node) addLink(id NodeID, tl transport.Link, dialed bool, transportName string, endpoint int, s transport.Shaping) *link {
	now := n.now()
	if sl, ok := tl.(shapedLink); ok && !dialed {
		s = sl.Shaping()
	}
	idle, ok := n.opts.Idle[transportName]
	if !ok {
		idle = n.opts.IdleDefault
	}
	l := &link{
		tl: tl, node: n, dialed: dialed, transport: transportName, endpoint: endpoint,
		lanes: newLanes(n.opts),
		done:  make(chan struct{}), upCh: make(chan struct{}), created: now,
		probes:    make(map[uint64]int64),
		localPort: portOf(tl.LocalAddr()),
		// The far end's shaping isn't known here: it is taken to be this
		// end's, as the map sets both ends of a link.
		delay: 2 * int64(s.MaxDelay()),
		idle:  idle,
		rand:  n.linkRand(),
	}
	l.pace.rate.max = true
	l.initLiveness(now)
	l.remote = addrString(tl.RemoteAddr())
	l.remoteID = remoteTag(l.remote)
	// Found and joined under one lock, so pruning can't drop the neighbor in
	// between; joined before its goroutines start, so Close can't miss it, and
	// spawning fails once it has cancelled.
	n.nmu.Lock()
	l.nb = n.neighbors[id]
	if l.nb == nil {
		l.nb = &neighbor{node: n, id: id, follows: bytes.Compare(n.id[:], id[:]) > 0}
		n.neighbors[id] = l.nb
	}
	l.nb.add(l)
	n.nmu.Unlock()
	if !n.spawn(l.readLoop) || !n.spawn(l.writeLoop) {
		l.close("the node stopped", nil)
		return l
	}
	l.probe(now)
	return l
}

func (l *link) up() bool { return l.upSince.Load() != 0 && !l.closed() }

// doubted: suspect, or dead and closing.
func (l *link) doubted() bool {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	return l.lv.suspectSince != 0 || l.lv.closeAt != 0
}

// No network address: like Status, logs may leave the device. The local port
// and the far end's tag tell a NAT rebind or a new socket apart.
func (l *link) logAttrs(now int64) []any {
	attrs := []any{"neighbor", l.nb.id, "transport", l.transport, "dialed", l.dialed, "local_port", l.localPort, "remote", l.remoteID}
	if l.dialed {
		attrs = append(attrs, "endpoint", l.endpoint)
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
		l.lmu.Unlock()
		_ = l.tl.Close()
		l.nb.remove(l)
		defer l.node.linksChanged()
		attrs := append([]any{"reason", why}, l.logAttrs(now)...)
		attrs = append(attrs, rules...)
		if err != nil {
			attrs = append(attrs, "err", redact(err))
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
	l.node.opts.Log.Log(context.Background(), level, "link "+op+" failed", append(l.logAttrs(0), "err", redact(err))...)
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
		append(l.logAttrs(0), "frame_bytes", size, "err", redact(err))...)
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

// addrPattern errs on matching too much (a clock reading), never too little.
var addrPattern = regexp.MustCompile(`\[[0-9A-Za-z:.%_-]+\](:\d+)?|` +
	`(?i)::ffff:\d{1,3}(?:\.\d{1,3}){3}(?:%[0-9A-Za-z_-]+)?|` +
	`\b\d{1,3}(?:\.\d{1,3}){3}(:\d+)?\b|` +
	`[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:%[0-9A-Za-z_-]+)?`)

// A *net.OpError quotes both ends' addresses, and logs may leave the device.
func redact(err error) string { return addrPattern.ReplaceAllString(err.Error(), "<addr>") }

func RedactError(err error) string {
	if err == nil {
		return ""
	}
	return redact(err)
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

// With LegacyQueue only the packet lane is used.
func newLanes(o Options) lanes {
	n := o.QueueLen
	if o.LegacyQueue > 0 {
		n = o.LegacyQueue
	}
	return lanes{
		control:   make(chan queuedFrame, maxProbes+1),
		wgControl: make(chan queuedFrame, wgControlLane),
		queue:     make(chan queuedFrame, n),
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
	if l.node.opts.LegacyQueue == 0 && wgControlFrame(*b) {
		return l.enqueue(l.wgControl, b, &l.wgControlQueueFull, &l.node.counters.wgControlQueueFull)
	}
	return l.enqueue(l.queue, b, &l.queueFull, &l.node.counters.queueFull)
}

// Ahead of packets, so a busy link still proves itself.
func (l *link) sendControl(b *[]byte) bool {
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
	if l.node.opts.LegacyQueue > 0 {
		return q.b
	}
	return l.codel.dequeue(l.node.now(), q, l).b
}

func (l *link) pop() queuedFrame { return <-l.queue }

// A close notice, on the control lane, would pass what waits in the other two.
func (l *link) drained() bool { return len(l.queue) == 0 && len(l.wgControl) == 0 }

func (l *link) waiting() bool { return len(l.control) > 0 || !l.drained() }

func (l *link) more() bool { return len(l.queue) > 0 }

func (l *link) expire(q queuedFrame) {
	putBuf(q.b)
	l.queueExpired.Add(1)
	l.node.counters.queueExpired.Add(1)
}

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
		var err error
		closing, control := closeNotice(f), livenessFrame(f)
		if control {
			f, err = l.writeControl(f)
		} else {
			f, err = l.writePacket(f)
		}
		size := len(f)
		putBuf(b)
		if err == nil {
			l.countOut(size, control)
		} else if !l.writeFailed(size, err) {
			return
		}
		if closing {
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
	} else {
		l.dataOut.Add(1)
	}
}

// writeFailed reports whether the link is still open.
func (l *link) writeFailed(size int, err error) bool {
	switch {
	case errors.Is(err, net.ErrClosed):
		l.close("the transport closed it", err)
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

// Only the writer stamps.
func (l *link) stampLocked(f []byte, off int) uint32 {
	lv := &l.lv
	lv.latest++
	binary.BigEndian.PutUint32(f[off:], lv.latest)
	binary.BigEndian.PutUint32(f[off+4:], lv.recv)
	return lv.latest
}

// ok: the link's format has a seq; expects: the frame expects an answer.
type stamp struct {
	seq         uint32
	ok, expects bool
}

// Call end once the transport call that follows begin returned.
func (l *link) begin(f []byte) (out []byte, s stamp, w int64) {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	w = l.beginWriteLocked()
	out, s = l.formatLocked(f)
	return out, s, w
}

func (l *link) end(s stamp, w int64, err error) {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	l.endWriteLocked()
	l.settleLocked(s, w, err)
}

// A V1 packet with no room for seq and ack (it already fills a buffer) goes as
// it came, neither counting nor answering.
func (l *link) formatLocked(f []byte) ([]byte, stamp) {
	control := livenessFrame(f)
	if !l.lv.acks {
		switch {
		case control:
			f = f[:probeSizeV1]
		case f[0] == kindPacket:
			f = toV1(f)
		}
		return f, stamp{}
	}
	if control {
		seq := l.stampLocked(f, probeSizeV1)
		return f, stamp{seq: seq, ok: true, expects: f[0] == kindProbe && !closeNotice(f)}
	}
	if f[0] == kindPacketV1 {
		if len(f)+seqAckSize > cap(f) {
			return f, stamp{}
		}
		f = fromV1(f)
	}
	return f, stamp{seq: l.stampLocked(f, headerSizeV1), ok: true, expects: !keepalive(f[HeaderSize:])}
}

// A refused frame, the newest stamped, never happened.
func (l *link) settleLocked(s stamp, w int64, err error) {
	if !s.ok {
		return
	}
	if err != nil {
		if l.lv.latest == s.seq {
			l.lv.latest--
		}
		return
	}
	l.pace.timeLocked(s.seq, w, s.expects, int64(l.node.opts.Response.Max))
	if s.expects {
		l.wroteLocked(w)
		l.armLocked(w)
	}
}

func (l *link) writeControl(f []byte) ([]byte, error) {
	f, s, w := l.begin(f)
	// A transport that shapes may hold these a while; round trips
	// measured with them are upper bounds.
	err := transport.WriteControl(l.tl, f)
	l.end(s, w, err)
	return f, err
}

// A V1 packet the transport refuses with seq and ack goes as it came, neither
// counting nor answering.
func (l *link) writePacket(f []byte) ([]byte, error) {
	v1 := f[0] == kindPacketV1
	f, s, w := l.begin(f)
	err := l.tl.WritePacket(f)
	l.end(s, w, err)
	if v1 && s.ok && errors.Is(err, transport.ErrPacketTooLong) {
		f = toV1(f)
		l.lmu.Lock()
		l.beginWriteLocked()
		l.lmu.Unlock()
		err = l.tl.WritePacket(f)
		l.end(stamp{}, 0, err)
	}
	return f, err
}

func (l *link) readLoop() {
	failures := 0
	for {
		b := getBuf()
		n, err := l.tl.ReadPacket(*b)
		if err != nil {
			putBuf(b)
			if errors.Is(err, net.ErrClosed) {
				l.close("the transport closed it", err)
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

// The token counts the link's probes; a V1 probe's starts with the link's
// first seq less one (frame.go).
func (l *link) probe(now int64) {
	var token [8]byte
	l.lmu.Lock()
	l.probed++
	binary.BigEndian.PutUint32(token[4:], l.probed)
	if !l.lv.acks {
		binary.BigEndian.PutUint32(token[:4], l.lv.first-1)
	}
	l.lv.lastProbe = now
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
	l.probes[binary.BigEndian.Uint64(token[:])] = now
	l.pmu.Unlock()
	b := getBuf()
	f := (*b)[:probeSize]
	clear(f)
	f[0], f[1] = kindProbe, flagReadsAcks
	copy(f[2:], token[:])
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

type dialLoop struct {
	endpoints []Endpoint
	cancel    context.CancelFunc
	started   int64       // n.now() when the loop started
	failed    atomic.Bool // a dial attempt has failed since started
	redials   *redials    // the loop's loss rule
}

func (d *dialLoop) stop() { d.cancel() }

// A link that was never proven, or that its transport reported down, counts as
// a failed dial: the next attempt tries the next endpoint, after a backoff.
func (n *Node) startDial(id NodeID, eps []Endpoint) *dialLoop {
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialLoop{endpoints: eps, cancel: cancel, started: n.now(), redials: &redials{t: n.opts.loss}}
	n.spawn(func() {
		backoff, next, failures := n.opts.RedialMin, 0, 0
		var r returns
		for ctx.Err() == nil {
			ep := eps[next]
			tl, err := n.dialEndpoint(ctx, ep)
			heard := false
			if err == nil {
				l := n.addLink(id, tl, true, ep.Transport, next, ep.Config.Shaping)
				switch outcome, resume := n.hold(ctx, eps, l, next, &r, d.redials); outcome {
				case holdStopped:
					return
				case holdDied:
					heard = true
					backoff, next, failures = n.opts.RedialMin, resume, 0
				case holdDown:
					// As a failed dial: a transport that reports every link
					// down must not have it redialed at once, forever.
					next, err = resume, errors.New("its transport reported the link down")
				case holdNeverUp:
					err = fmt.Errorf("no answer within %v", n.opts.DialTimeout)
				}
			}
			if !heard {
				if ctx.Err() != nil {
					return
				}
				d.failed.Store(true)
				level := slog.LevelDebug
				if failures++; failures == 1 {
					level = slog.LevelInfo
				}
				n.opts.Log.Log(ctx, level, "dial failed", "neighbor", id, "transport", ep.Transport, "endpoint", next,
					"failures", failures, "retry_in", backoff, "err", redact(err))
				next = (next + 1) % len(eps)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if !heard {
				backoff = min(2*backoff, n.opts.RedialMax)
			}
		}
	})
	return d
}

func (n *Node) dialEndpoint(ctx context.Context, ep Endpoint) (transport.Link, error) {
	dctx, cancel := context.WithTimeout(ctx, n.opts.DialTimeout)
	defer cancel()
	return ep.Dialer.Dial(dctx, ep.Address, ep.Config)
}
