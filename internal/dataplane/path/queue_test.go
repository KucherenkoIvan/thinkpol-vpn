package path

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// queueLink is a link with no goroutines: the test queues frames with send
// and sendControl and takes them as the writer would, with next, in a
// bubble.
func queueLink(t *testing.T, tune func(*Options)) *link {
	t.Helper()
	o := Options{Rand: constRand(0), QueueLen: 4}
	if tune != nil {
		tune(&o)
	}
	n, err := NewNode(NodeID{1}, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	return &link{node: n, nb: &neighbor{id: NodeID{2}}, tl: &fakeLink{done: make(chan struct{})}, lanes: newLanes(n.opts), done: make(chan struct{})}
}

// Sizes of WireGuard's messages: a data message's is 32 bytes over its
// padded plaintext.
const (
	initiationSize = 148
	responseSize   = 92
	cookieSize     = 64
	dataSize       = 32 + 96
)

// wgFrame queues nothing: it is a packet frame from node 1 to node 2 whose
// message has type typ and n bytes, its last byte tag (to tell frames
// apart).
func wgFrame(typ byte, n int, tag byte) *[]byte {
	b := getBuf()
	f := (*b)[:HeaderSize+n]
	clear(f)
	putHeader(f, header{hopLimit: 8, dst: NodeID{2}, src: NodeID{1}})
	f[HeaderSize] = typ
	f[HeaderSize+n-1] = tag
	*b = f
	return b
}

func probeFrame(tag byte) *[]byte {
	b := getBuf()
	f := (*b)[:probeSize]
	clear(f)
	f[0], f[2] = kindProbe, tag
	*b = f
	return b
}

// what names a frame as the tests queue them: its kind or WireGuard type
// and size, and its tag.
type what struct {
	kind, size int
	tag        byte
}

func whatOf(b *[]byte) what {
	f := *b
	switch f[0] {
	case kindProbe:
		return what{kind: -1, tag: f[2]}
	case kindPacketV1:
		return what{kind: int(f[headerSizeV1]), size: len(f) - headerSizeV1, tag: f[len(f)-1]}
	}
	return what{kind: int(f[HeaderSize]), size: len(f) - HeaderSize, tag: f[len(f)-1]}
}

// drain takes every frame the writer would write, in order.
func drain(l *link) []what {
	var out []what
	for len(l.control) > 0 || len(l.wgControl) > 0 || len(l.queue) > 0 {
		b, ok := l.next()
		if !ok {
			return out
		}
		out = append(out, whatOf(b))
		putBuf(b)
	}
	return out
}

func TestWGControlGoesAheadOfAFullQueue(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, nil)
		for i := range 4 {
			if !l.send(wgFrame(wgData, dataSize, byte(i))) {
				t.Fatalf("packet %d refused by a queue with room", i)
			}
		}
		if l.send(wgFrame(wgData, dataSize, 9)) {
			t.Fatal("a fifth packet went into a queue of 4")
		}
		for i, m := range []struct {
			typ  byte
			size int
		}{{wgInitiation, initiationSize}, {wgResponse, responseSize}, {wgCookie, cookieSize}, {wgData, keepaliveSize}} {
			if !l.send(wgFrame(m.typ, m.size, byte(10+i))) {
				t.Fatalf("WireGuard message type %d (%d bytes) dropped with the packet queue full", m.typ, m.size)
			}
		}
		// A V1 initiation, as a relay forwards an older node's.
		v1 := getBuf()
		*v1 = append((*v1)[:0], v1Packet(NodeID{1}, NodeID{2}, initiationSize)...)
		(*v1)[headerSizeV1] = wgInitiation
		(*v1)[len(*v1)-1] = 14
		if !l.send(v1) {
			t.Fatal("a V1 initiation dropped with the packet queue full")
		}
		if !l.sendControl(probeFrame(20)) {
			t.Fatal("probe refused")
		}
		c := l.node.Counters()
		if c.QueueFull != 1 || c.WGControlQueueFull != 0 || l.queueFull.Load() != 1 {
			t.Fatalf("QueueFull %d (link %d), WGControlQueueFull %d; want 1, 1, 0", c.QueueFull, l.queueFull.Load(), c.WGControlQueueFull)
		}

		got := drain(l)
		want := []what{
			{kind: -1, tag: 20},
			{wgInitiation, initiationSize, 10}, {wgResponse, responseSize, 11}, {wgCookie, cookieSize, 12}, {wgData, keepaliveSize, 13},
			{wgData, dataSize, 0}, // a packet after wgControlBurst WireGuard control frames
			{wgInitiation, initiationSize, 14},
			{wgData, dataSize, 1}, {wgData, dataSize, 2}, {wgData, dataSize, 3},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("written in the order\n%v\nwant\n%v", got, want)
		}
	})
}

func TestWGControlLaneIsCappedAndCountedApart(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, nil)
		for i := range wgControlLane {
			if !l.send(wgFrame(wgInitiation, initiationSize, byte(i))) {
				t.Fatalf("initiation %d refused by a lane with room", i)
			}
		}
		if l.send(wgFrame(wgInitiation, initiationSize, 99)) {
			t.Fatalf("initiation %d went into a lane of %d", wgControlLane+1, wgControlLane)
		}
		// Packets that look like WireGuard control messages but aren't stay
		// packets.
		for _, m := range []struct {
			typ  byte
			size int
		}{{wgInitiation, initiationSize + 16}, {wgData, keepaliveSize + 16}} {
			if !l.send(wgFrame(m.typ, m.size, 50)) {
				t.Fatalf("a %d-byte message of type %d didn't go into the packet queue", m.size, m.typ)
			}
		}
		c := l.node.Counters()
		if c.WGControlQueueFull != 1 || l.wgControlQueueFull.Load() != 1 || c.QueueFull != 0 {
			t.Fatalf("WGControlQueueFull %d (link %d), QueueFull %d; want 1, 1, 0", c.WGControlQueueFull, l.wgControlQueueFull.Load(), c.QueueFull)
		}
		if len(l.queue) != 2 {
			t.Fatalf("%d in the packet queue, want 2", len(l.queue))
		}
	})
}

// A flood of initiations (anything can be shaped like one) neither holds
// back a probe nor stops packets.
func TestWGControlFloodStarvesNeither(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, func(o *Options) { o.QueueLen = 8 })
		for i := range wgControlLane {
			l.send(wgFrame(wgInitiation, initiationSize, byte(i)))
		}
		for i := range 3 {
			l.send(wgFrame(wgData, dataSize, byte(100+i)))
		}
		var got []what
		for i := 0; len(l.wgControl) > 0 || len(l.queue) > 0; i++ {
			if i == 2 {
				l.sendControl(probeFrame(200))
			}
			b, _ := l.next()
			got = append(got, whatOf(b))
			putBuf(b)
		}
		if got[2] != (what{kind: -1, tag: 200}) {
			t.Fatalf("the probe queued third came out as %v; written %v", got[2], got)
		}
		var packetsAt []int
		for i, w := range got {
			if w.kind == wgData {
				packetsAt = append(packetsAt, i)
			}
		}
		// The probe, then 4 WireGuard control frames before each packet.
		if want := []int{5, 10, 15}; !slices.Equal(packetsAt, want) {
			t.Fatalf("packets written at %v, want %v: %v", packetsAt, want, got)
		}
	})
}

// Each lane's drops are the link's own on its status, beside the node's
// totals.
func TestLinkStatusCountsItsDrops(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, func(o *Options) { o.QueueLen = 3 })
		l.nb.links = []*link{l}
		queueData(l, 0, 1, 2, 3) // 3 dropped: the queue is full
		for i := range wgControlLane + 1 {
			l.send(wgFrame(wgInitiation, initiationSize, byte(i)))
		}
		for len(l.wgControl) > 0 {
			putBuf((<-l.wgControl).b)
		}
		pass(time.Second)
		runCodel(t, l, []codelStep{
			{nil, 0, 0, 0}, // over the target: the interval starts
			{nil, 200 * time.Millisecond, 2, 1},
		})
		got := l.nb.status(l.node.now())
		if len(got) != 1 || got[0].QueueFull != 1 || got[0].WGControlQueueFull != 1 || got[0].QueueExpired != 1 {
			t.Fatalf("link status %+v, want QueueFull, WGControlQueueFull and QueueExpired 1 each", got)
		}
	})
}

// codelStep is one frame the writer takes: queue's packets are queued,
// then the clock moves by d; the writer must write the packet tagged tag,
// with dropped packets dropped by CoDel so far.
type codelStep struct {
	queue   []byte
	d       time.Duration
	tag     byte
	dropped uint64
}

func runCodel(t *testing.T, l *link, steps []codelStep) {
	t.Helper()
	for i, s := range steps {
		queueData(l, s.queue...)
		pass(s.d)
		if len(l.queue) == 0 {
			t.Fatalf("step %d: nothing queued", i)
		}
		b, _ := l.next()
		tag, dropped := whatOf(b).tag, l.node.Counters().QueueExpired
		putBuf(b)
		if tag != s.tag || dropped != s.dropped {
			t.Fatalf("step %d (+%v): wrote %d with %d dropped, want %d with %d", i, s.d, tag, dropped, s.tag, s.dropped)
		}
	}
}

func queueData(l *link, tags ...byte) {
	for _, tag := range tags {
		l.send(wgFrame(wgData, dataSize, tag))
	}
}

// CoDel (RFC 8289): packets that wait over 5 ms for 100 ms start the
// drops, at dequeue, each next one sooner (100 ms / sqrt(count)).
func TestCoDelDropsAStandingQueue(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, func(o *Options) { o.QueueLen = 64 })
		runCodel(t, l, []codelStep{
			{[]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, 4 * time.Millisecond, 0, 0}, // under the target
			{nil, 6 * time.Millisecond, 1, 0},                                              // over it: the interval starts
			{nil, 0, 2, 0},                                                                 // within the interval
			{nil, 60 * time.Millisecond, 3, 0},                                             // still within it
			{nil, 40 * time.Millisecond, 5, 1},                                             // an interval over the target: 4 dropped
			{nil, 0, 6, 1},                                                                 // the next drop is an interval later
			{nil, 100 * time.Millisecond, 8, 2},                                            // 7 dropped; the next 100/sqrt(2) ms later
			{nil, 70 * time.Millisecond, 9, 2},                                             // not yet
			{nil, time.Millisecond, 11, 3},                                                 // 10 dropped
		})
		if n := l.queueExpired.Load(); n != 3 || l.node.Counters().QueueFull != 0 {
			t.Fatalf("the link's QueueExpired %d, QueueFull %d; want 3, 0", n, l.node.Counters().QueueFull)
		}
	})
}

// A packet under the target ends the drops; a new standing queue must
// last an interval again before the next.
func TestCoDelStopsUnderTheTarget(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, func(o *Options) { o.QueueLen = 64 })
		runCodel(t, l, []codelStep{
			{[]byte{0, 1, 2, 3, 4}, 200 * time.Millisecond, 0, 0}, // over the target: the interval starts
			{nil, 100 * time.Millisecond, 2, 1},                   // 1 dropped, the next due in 100 ms
			{nil, 0, 3, 1},
			{[]byte{10, 11}, 0, 4, 1},
			{nil, 0, 10, 1}, // fresh, under the target: the drops end
			{nil, 0, 11, 1},
			{[]byte{12, 13, 14}, 100 * time.Millisecond, 12, 1}, // when the next drop was due: none, the interval starts over
			{nil, 100 * time.Millisecond, 14, 2},                // an interval over: 13 dropped
		})
	})
}

// Back in a dropping state within 16 intervals of the last one's next
// drop, CoDel resumes at the rate that one reached (count less what it
// started with); later, it starts over at an interval.
func TestCoDelReentersAtItsLastRate(t *testing.T) {
	for _, c := range []struct {
		name string
		gap  time.Duration
		last codelStep
	}{
		// count resumes at 2: the next drop 100/sqrt(2) ms after.
		{"soon", 0, codelStep{nil, 71 * time.Millisecond, 34, 5}},
		// count starts over at 1: the next drop 100 ms after.
		{"late", 2 * time.Second, codelStep{nil, 71 * time.Millisecond, 33, 4}},
	} {
		t.Run(c.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				l := queueLink(t, func(o *Options) { o.QueueLen = 64 })
				// A dropping state of 3 drops, then a packet under the target
				// ends it with the queue empty.
				runCodel(t, l, []codelStep{
					{[]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, 6 * time.Millisecond, 0, 0},
					{nil, 100 * time.Millisecond, 2, 1},
					{nil, 100 * time.Millisecond, 4, 2},
					{nil, 71 * time.Millisecond, 6, 3},
					{[]byte{20}, 0, 7, 3},
					{nil, 0, 8, 3},
					{nil, 0, 9, 3},
					{nil, 0, 20, 3},
				})
				pass(c.gap)
				runCodel(t, l, []codelStep{
					{[]byte{30, 31, 32, 33, 34, 35}, 6 * time.Millisecond, 30, 3},
					{nil, 100 * time.Millisecond, 32, 4}, // back in a dropping state: 31 dropped
					c.last,
				})
			})
		})
	}
}

// The last packet waiting is never dropped, however long it waited.
func TestCoDelKeepsTheLastPacket(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, nil)
		runCodel(t, l, []codelStep{
			{[]byte{0, 1}, 50 * time.Millisecond, 0, 0},
			{nil, time.Second, 1, 0},
		})
	})
}

// With LegacyQueue, a link's queue is the lab's baseline: one queue of
// LegacyQueue for every packet frame, dropping only when full.
func TestLegacyQueueIsOneTailDropQueue(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		l := queueLink(t, func(o *Options) { o.QueueLen, o.LegacyQueue = 0, 3 })
		queueData(l, 0, 1)
		l.send(wgFrame(wgInitiation, initiationSize, 2))
		if l.send(wgFrame(wgInitiation, initiationSize, 3)) {
			t.Fatal("a fourth frame went into a queue of 3")
		}
		if n := l.node.Counters().QueueFull; n != 1 {
			t.Fatalf("QueueFull %d, want 1", n)
		}
		runCodel(t, l, []codelStep{
			{nil, time.Second, 0, 0},
			{nil, time.Second, 1, 0},
			{nil, time.Second, 2, 0},
		})
	})
}

// LegacyQueue never overrides QueueLen: set together, or negative, the
// node refuses them.
func TestLegacyQueueOptionsRefused(t *testing.T) {
	for _, c := range []struct {
		legacy, queueLen int
		err              string
	}{
		{3, 4, "both set"},
		{-1, 0, "LegacyQueue -1"},
		{3, 0, ""},
		{0, 4, ""},
	} {
		_, err := Options{LegacyQueue: c.legacy, QueueLen: c.queueLen}.withDefaults()
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("LegacyQueue %d, QueueLen %d: %v, want an error with %q", c.legacy, c.queueLen, err, c.err)
		}
	}
}
