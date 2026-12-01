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

// neighbor is an adjacent node and its open links: the one this node dials,
// and any it accepted.
type neighbor struct {
	id      NodeID
	follows bool // this node's id is the higher: it sends where answers come from
	mu      sync.Mutex
	links   []*link
	active  *link // the link pick chose last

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
}

// pick returns the link to send on, and whether it is up. The leader
// (the lower node id) keeps its active link while it is up; the follower
// sends where the leader's latest packet came from, while that link is
// up (not where its latest answer came from: an idle link's probe reply
// would draw it there). Else the up link answered last, which becomes
// active; else any link.
func (nb *neighbor) pick() (*link, bool) {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	if a := nb.active; a != nil && a.up() && !nb.follows {
		return a, true
	}
	if r := nb.lastRecv.Load(); r != nil && r.up() && nb.follows {
		nb.active = r
		return r, true
	}
	var best *link
	var bestAnswer int64
	for _, l := range nb.links {
		if p := l.lastAnswer.Load(); l.up() && p > bestAnswer {
			best, bestAnswer = l, p
		}
	}
	if best != nil {
		nb.active = best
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

// describe fills in c from the link nb sends on.
func (nb *neighbor) describe(c *Candidate, now int64) {
	l, up := nb.pick()
	c.Up, c.Linked = up, l != nil
	if l != nil {
		c.RTT = time.Duration(l.rtt.Load())
		if up {
			c.UpFor = time.Duration(now - l.upSince.Load())
		}
	}
}

func (nb *neighbor) status(now int64) []LinkStatus {
	nb.mu.Lock()
	defer nb.mu.Unlock()
	out := make([]LinkStatus, 0, len(nb.links))
	for _, l := range nb.links {
		s := LinkStatus{
			Dialed: l.dialed, Transport: l.transport, Endpoint: l.endpoint, Active: l == nb.active,
			Up: l.up(), RTT: time.Duration(l.rtt.Load()),
			PacketsIn: l.packetsIn.Load(), PacketsOut: l.packetsOut.Load(),
			BytesIn: l.bytesIn.Load(), BytesOut: l.bytesOut.Load(), QueueFull: l.queueFull.Load(),
		}
		if s.Up {
			s.UpFor = time.Duration(now - l.upSince.Load())
		}
		out = append(out, s)
	}
	return out
}

// maxProbes is how many probes of one link may await a reply; older ones
// are forgotten, and their late replies ignored.
const maxProbes = 8

// link is one transport link to an adjacent node, with its send queue.
type link struct {
	node      *Node
	nb        *neighbor
	tl        transport.Link
	dialed    bool
	transport string
	endpoint  int
	queue     chan *[]byte // packets
	control   chan *[]byte // probes and replies, sent first

	done      chan struct{}
	closeOnce sync.Once
	upCh      chan struct{} // closed when the link comes up

	// Node times in nanoseconds; zero is never. A link is up once it was
	// answered (liveness.go), until it closes.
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

	packetsIn, packetsOut, bytesIn, bytesOut, queueFull atomic.Uint64
	readFailures, writeFailures, tooLong                atomic.Uint64

	// For logs: the socket's local port, and the far end's address as
	// last seen (the watcher's alone) with its tag (remoteTag).
	localPort        int
	remote, remoteID string
}

// shapedLink is a link that says how this end shapes it; an accepted link
// that doesn't counts as unshaped.
type shapedLink interface{ Shaping() transport.Shaping }

// addLink starts reading and writing tl, a link to the adjacent node id
// that this end shapes as s, and probes it at once: neither end counts a
// link as up before an answer.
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
		queue:   make(chan *[]byte, n.opts.QueueLen),
		control: make(chan *[]byte, maxProbes+1),
		done:    make(chan struct{}), upCh: make(chan struct{}), created: now,
		probes:    make(map[uint64]int64),
		localPort: portOf(tl.LocalAddr()),
		// The far end's shaping isn't known here: it is taken to be this
		// end's, as the map sets both ends of a link.
		delay: 2 * int64(s.MaxDelay()),
		idle:  idle,
		rand:  n.linkRand(),
	}
	l.initLiveness(now)
	l.remote = addrString(tl.RemoteAddr())
	l.remoteID = remoteTag(l.remote)
	// Found and joined under one lock, so pruning can't drop the neighbor
	// in between; joined before its goroutines start, so Close (which
	// cancels, then closes every link it finds) can't miss it, and spawning
	// fails once it has cancelled.
	n.nmu.Lock()
	l.nb = n.neighbors[id]
	if l.nb == nil {
		l.nb = &neighbor{id: id, follows: bytes.Compare(n.id[:], id[:]) > 0}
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

// logAttrs describe the link in logs: whose it is, how it came, what it
// carried. No network address: like Status, logs may leave the device. The
// local port and the far end's tag tell a NAT rebind or a new socket apart.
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

// close closes the link for why (err, if any, is what said so) and logs
// it: at info level for a link that was up, at debug for one that never
// was (a dial that went unanswered: its dial loop logs that).
func (l *link) close(why string, err error) {
	l.closeOnce.Do(func() {
		close(l.done)
		l.lmu.Lock()
		if l.timer != nil {
			l.timer.Stop()
		}
		l.lmu.Unlock()
		_ = l.tl.Close()
		l.nb.remove(l)
		defer l.node.linksChanged()
		now := l.node.now()
		attrs := append([]any{"reason", why}, l.logAttrs(now)...)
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

// failed logs a link's failed read or write: its first at info level, the
// rest at debug.
func (l *link) failed(op string, count *atomic.Uint64, err error) {
	level := slog.LevelDebug
	if count.Add(1) == 1 {
		level = slog.LevelInfo
	}
	l.node.opts.Log.Log(context.Background(), level, "link "+op+" failed", append(l.logAttrs(0), "err", redact(err))...)
}

// refusedTooLong logs a frame of size bytes the transport refused as too
// long for the link: the first of a link at warning level, since what the
// overlay sends at that size is lost until the link's network MTU is set
// lower (the map's link_mtu, or the node's), the rest at debug.
func (l *link) refusedTooLong(size int, err error) {
	level := slog.LevelDebug
	if l.tooLong.Add(1) == 1 {
		level = slog.LevelWarn
	}
	l.node.opts.Log.Log(context.Background(), level, "link refused a packet as too long for its network",
		append(l.logAttrs(0), "frame_bytes", size, "err", redact(err))...)
}

// watchRemote logs the far end's address changing under the link (a NAT
// rebind the listener follows), by its tag. Only the node's watcher calls
// it.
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

// remoteTag names an address in logs without saying it.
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

// addrPattern matches what an error may quote of a network address: IPv4
// with or without a port, bracketed IPv6 with a port, bare IPv6 (with a
// zone), IPv4-mapped IPv6. It errs on matching too much (a clock reading),
// never too little.
var addrPattern = regexp.MustCompile(`\[[0-9A-Za-z:.%_-]+\](:\d+)?|` +
	`(?i)::ffff:\d{1,3}(?:\.\d{1,3}){3}(?:%[0-9A-Za-z_-]+)?|` +
	`\b\d{1,3}(?:\.\d{1,3}){3}(:\d+)?\b|` +
	`[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:%[0-9A-Za-z_-]+)?`)

// redact is err's text without network addresses (a *net.OpError quotes
// both ends): logs may leave the device.
func redact(err error) string { return addrPattern.ReplaceAllString(err.Error(), "<addr>") }

// RedactError is err.Error() with network addresses replaced by <addr>.
func RedactError(err error) string {
	if err == nil {
		return ""
	}
	return redact(err)
}

// send queues a packet frame and owns b from then on. A closed link or a
// full queue drops it.
func (l *link) send(b *[]byte) bool { return l.enqueue(l.queue, b) }

// sendControl queues a probe or a reply ahead of packets, so a busy link
// still proves itself.
func (l *link) sendControl(b *[]byte) bool { return l.enqueue(l.control, b) }

func (l *link) enqueue(q chan *[]byte, b *[]byte) bool {
	if !l.closed() {
		select {
		case q <- b:
			return true
		default:
			l.queueFull.Add(1)
			l.node.counters.queueFull.Add(1)
		}
	}
	putBuf(b)
	return false
}

func (l *link) writeLoop() {
	for {
		var b *[]byte
		select {
		case b = <-l.control:
		default:
			select {
			case <-l.done:
				return
			case b = <-l.control:
			case b = <-l.queue:
			}
		}
		f := *b
		var err error
		closing := f[0] == kindProbe && f[1]&flagClosing != 0
		control := f[0] == kindProbe || f[0] == kindProbeReply
		if control {
			f, err = l.writeControl(f, closing)
		} else {
			f, err = l.writePacket(f)
		}
		size := len(f)
		putBuf(b)
		switch {
		case err == nil:
			l.packetsOut.Add(1)
			l.bytesOut.Add(uint64(size))
			if control {
				l.node.counters.controlSent.Add(1)
			}
		case errors.Is(err, net.ErrClosed):
			l.close("the transport closed it", err)
			return
		case errors.Is(err, transport.ErrPacketTooLong) || errors.Is(err, transport.ErrPacketSize):
			l.node.counters.tooLarge.Add(1)
			l.refusedTooLong(size, err)
		default:
			l.node.counters.writeFailed.Add(1)
			l.failed("write", &l.writeFailures, err)
		}
		if closing {
			l.close(l.closeReason(), nil)
			return
		}
	}
}

// stampLocked gives f, a frame with seq and ack, the next seq and the
// latest ack at off, and returns the seq. Only the writer stamps.
func (l *link) stampLocked(f []byte, off int) uint32 {
	lv := &l.lv
	lv.latest++
	binary.BigEndian.PutUint32(f[off:], lv.latest)
	binary.BigEndian.PutUint32(f[off+4:], lv.recv)
	return lv.latest
}

// written settles a stamped frame the transport took (err nil) or refused:
// a refused one never happened; one that expects an answer, written at w,
// meets the busy rules.
func (l *link) written(seq uint32, w int64, expects bool, err error) {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	if err != nil {
		if l.lv.latest == seq {
			l.lv.latest--
		}
		return
	}
	if expects {
		l.wroteLocked(w)
		l.armLocked(w)
	}
}

// writeControl writes a probe, reply or close notice (probeSize bytes as
// queued) in the format the link writes, and returns what it wrote.
func (l *link) writeControl(f []byte, closing bool) ([]byte, error) {
	l.lmu.Lock()
	if !l.lv.acks {
		l.lmu.Unlock()
		f = f[:probeSizeV1]
		// A transport that shapes may hold these a while; round trips
		// measured with them are upper bounds.
		return f, transport.WriteControl(l.tl, f)
	}
	seq := l.stampLocked(f, probeSizeV1)
	l.lmu.Unlock()
	w := l.node.now()
	err := transport.WriteControl(l.tl, f)
	l.written(seq, w, f[0] == kindProbe && !closing, err)
	return f, err
}

// writePacket writes a packet frame of either format in the format the
// link writes, and returns what it wrote. A V1 packet with no room
// for seq and ack (it already fills a buffer, or the transport refuses it
// longer) goes as it came, neither counting nor answering.
func (l *link) writePacket(f []byte) ([]byte, error) {
	l.lmu.Lock()
	if !l.lv.acks {
		l.lmu.Unlock()
		if f[0] == kindPacket {
			f = toV1(f)
		}
		return f, l.tl.WritePacket(f)
	}
	upgraded := f[0] == kindPacketV1
	if upgraded {
		if len(f)+seqAckSize > cap(f) {
			l.lmu.Unlock()
			return f, l.tl.WritePacket(f)
		}
		f = fromV1(f)
	}
	seq := l.stampLocked(f, headerSizeV1)
	l.lmu.Unlock()
	w := l.node.now()
	err := l.tl.WritePacket(f)
	if upgraded && errors.Is(err, transport.ErrPacketTooLong) {
		l.written(seq, w, false, err)
		f = toV1(f)
		return f, l.tl.WritePacket(f)
	}
	l.written(seq, w, len(f)-HeaderSize != keepaliveSize, err)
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

// probe sends a probe, its token remembered until its reply comes back or
// it is one of more than maxProbes waiting. The token counts the link's
// probes; a V1 probe's starts with the link's first seq less one instead
// (frame.go).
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

// awaited takes the token of a probe reply and returns when that probe was
// sent, or 0 for a reply to no probe the link is waiting for.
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

// dialLoop keeps one dialed link to an adjacent node up.
type dialLoop struct {
	endpoints []Endpoint
	cancel    context.CancelFunc
	started   int64       // n.now() when the loop started
	failed    atomic.Bool // a dial attempt has failed since started
}

func (d *dialLoop) stop() { d.cancel() }

// handoverGrace is how long a link that traffic moved off stays open: what
// the far end sent on it before it followed is still read.
const handoverGrace = time.Second

// startDial dials id's endpoints in priority order until one gives a link,
// keeps that link until it dies (hold), and starts over from the first
// endpoint. A link that was never proven counts as a failed dial: the next
// attempt tries the next endpoint, after a backoff.
func (n *Node) startDial(id NodeID, eps []Endpoint) *dialLoop {
	ctx, cancel := context.WithCancel(n.ctx)
	d := &dialLoop{endpoints: eps, cancel: cancel, started: n.now()}
	n.spawn(func() {
		backoff, next, failures := n.opts.RedialMin, 0, 0
		for ctx.Err() == nil {
			ep := eps[next]
			tl, err := n.dialEndpoint(ctx, ep)
			heard := false
			if err == nil {
				l := n.addLink(id, tl, true, ep.Transport, next, ep.Config.Shaping)
				var ok bool
				if heard, ok = n.hold(ctx, eps, l, next); !ok {
					return
				}
				if !heard {
					err = fmt.Errorf("no answer within %v", n.opts.DialTimeout)
				}
			}
			if heard {
				backoff, next, failures = n.opts.RedialMin, 0, 0
			} else {
				if ctx.Err() != nil {
					return
				}
				d.failed.Store(true)
				// The first failure of a run says why at info level; the
				// rest go to debug until a link comes up again.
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

// promotion is a link to an earlier endpoint that proved itself.
type promotion struct {
	link     *link
	endpoint int
}

// hold keeps l, dialed to endpoint i of eps, until it dies. While l is up
// on a fallback endpoint (i > 0), an earlier endpoint is dialed in the
// background (prefer); once its link proves itself, traffic moves to it
// and l closes (handOver), make before break, and hold keeps the new link
// instead. It reports whether any link it held came up, and false for ok
// once ctx ended (it closed the link then).
func (n *Node) hold(ctx context.Context, eps []Endpoint, l *link, i int) (heard, ok bool) {
	stopped := func() (bool, bool) {
		l.close("no longer dialed (the table changed, or the node stopped)", nil)
		return heard, false
	}
	for {
		select {
		case <-l.upCh:
		case <-l.done:
			return heard, true
		case <-ctx.Done():
			return stopped()
		}
		heard = true
		var found chan promotion
		stopPrefer := func() {}
		if preferable(eps, i, l.transport) {
			pctx, cancel := context.WithCancel(ctx)
			found, stopPrefer = make(chan promotion), cancel
			n.spawn(func() { n.prefer(pctx, l.nb.id, eps, i, l.transport, found) })
		}
		select {
		case <-l.done:
			stopPrefer()
			return heard, true
		case <-ctx.Done():
			stopPrefer()
			return stopped()
		case p := <-found:
			stopPrefer()
			n.handOver(l, p.link)
			l, i = p.link, p.endpoint
		}
	}
}

// preferable reports whether a link on endpoint i of eps, of transport
// cur, has an earlier endpoint to return to. Endpoints of its own
// transport don't count: they may share the far end's listener and the
// link's credential, and a listener keeps one link per credential (a new
// one supersedes the old, or the old follows the new sender), so the two
// would fight over one far end.
func preferable(eps []Endpoint, i int, cur string) bool {
	for _, e := range eps[:i] {
		if e.Transport != cur {
			return true
		}
	}
	return false
}

// prefer dials the endpoints of eps before cur that preferable allows, in
// priority order, a round after each backoff (Options.PreferRetry), until
// one's link stays up for Options.PreferProof; it hands that link over on
// found, or closes it once ctx ends first.
func (n *Node) prefer(ctx context.Context, id NodeID, eps []Endpoint, cur int, curTransport string, found chan<- promotion) {
	backoff := n.opts.PreferRetry.Min
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		for j, ep := range eps[:cur] {
			if ep.Transport == curTransport {
				continue
			}
			l := n.tryPreferred(ctx, id, ep, j)
			if l == nil {
				continue
			}
			select {
			case found <- promotion{l, j}:
			case <-ctx.Done():
				l.close("no longer needed (the link it would replace closed, or dialing stopped)", nil)
			}
			return
		}
		backoff = min(2*backoff, n.opts.PreferRetry.Max)
	}
}

// tryPreferred dials ep, endpoint j of id's link, and returns its link once
// it has been up for Options.PreferProof; nil if it didn't come up within
// DialTimeout, closed, or ctx ended (it is closed then).
func (n *Node) tryPreferred(ctx context.Context, id NodeID, ep Endpoint, j int) *link {
	tl, err := n.dialEndpoint(ctx, ep)
	if err != nil {
		n.opts.Log.Debug("preferred endpoint dial failed", "neighbor", id, "transport", ep.Transport, "endpoint", j, "err", redact(err))
		return nil
	}
	l := n.addLink(id, tl, true, ep.Transport, j, ep.Config.Shaping)
	wait := func(d time.Duration, until <-chan struct{}) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-until:
			return true
		case <-t.C:
			return until == nil
		case <-l.done:
		case <-ctx.Done():
			l.close("no longer needed (the link it would replace closed, or dialing stopped)", nil)
		}
		return false
	}
	if !wait(n.opts.DialTimeout, l.upCh) {
		l.close(fmt.Sprintf("no answer within %v", n.opts.DialTimeout), nil)
		return nil
	}
	if !wait(n.opts.PreferProof, nil) || l.closed() {
		return nil
	}
	return l
}

// handOver moves the neighbor's traffic from old to its successor nl and
// closes old handoverGrace later, with a close notice. The leader sends on
// nl at once and the follower follows its packets; a follower keeps
// sending where the leader's packets come from until old closes.
func (n *Node) handOver(old, nl *link) {
	nb := nl.nb
	nb.mu.Lock()
	nb.active = nl
	nb.mu.Unlock()
	n.opts.Log.Info("link moved to a preferred endpoint", append(nl.logAttrs(n.now()), "from_transport", old.transport, "from_endpoint", old.endpoint)...)
	n.spawn(func() {
		select {
		case <-time.After(handoverGrace):
			old.retire("traffic moved to a preferred endpoint")
		case <-old.done:
		case <-n.ctx.Done():
		}
	})
}
