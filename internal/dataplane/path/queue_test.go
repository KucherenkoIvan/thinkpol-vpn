package path

import (
	"testing"
	"time"
)

// queueLink is a link with no goroutines: the test queues frames with send
// and sendControl and takes them as the writer would, with next, on a
// fake clock.
func queueLink(t *testing.T, tune func(*Options)) (*link, *lclock) {
	t.Helper()
	c := &lclock{now: time.Unix(1_000_000, 0)}
	o := Options{Now: c.Now, afterFunc: c.AfterFunc, watchEvery: time.Hour, Rand: constRand(0), QueueLen: 4}
	if tune != nil {
		tune(&o)
	}
	n, err := NewNode(NodeID{1}, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	return &link{
		node: n, nb: &neighbor{id: NodeID{2}},
		queue:     make(chan queued, n.opts.QueueLen),
		handshake: make(chan *[]byte, handshakeLane),
		control:   make(chan *[]byte, maxProbes+1),
		aqm:       aqm{off: n.opts.tailDrop},
		done:      make(chan struct{}),
	}, c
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
// message has type typ and n bytes, its first payload byte tag (to tell
// frames apart).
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
	for {
		if len(l.control) == 0 && len(l.handshake) == 0 && len(l.queue) == 0 {
			return out
		}
		b, ok := l.next()
		if !ok {
			return out
		}
		out = append(out, whatOf(b))
		putBuf(b)
	}
}

func TestHandshakesGoAheadOfAFullQueue(t *testing.T) {
	l, _ := queueLink(t, nil)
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
			t.Fatalf("handshake message type %d (%d bytes) dropped with the packet queue full", m.typ, m.size)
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
	if c.QueueFull != 1 || c.HandshakeQueueFull != 0 || l.queueFull.Load() != 1 {
		t.Fatalf("QueueFull %d (link %d), HandshakeQueueFull %d; want 1, 1, 0", c.QueueFull, l.queueFull.Load(), c.HandshakeQueueFull)
	}

	got := drain(l)
	want := []what{
		{kind: -1, tag: 20},
		{wgInitiation, initiationSize, 10}, {wgResponse, responseSize, 11}, {wgCookie, cookieSize, 12}, {wgData, keepaliveSize, 13},
		{wgData, dataSize, 0}, // a packet after handshakeBurst handshake frames
		{wgInitiation, initiationSize, 14},
		{wgData, dataSize, 1}, {wgData, dataSize, 2}, {wgData, dataSize, 3},
	}
	if !equalWhat(got, want) {
		t.Fatalf("written in the order\n%v\nwant\n%v", got, want)
	}
}

func TestHandshakeLaneIsCappedAndCountedApart(t *testing.T) {
	l, _ := queueLink(t, nil)
	for i := range handshakeLane {
		if !l.send(wgFrame(wgInitiation, initiationSize, byte(i))) {
			t.Fatalf("initiation %d refused by a lane with room", i)
		}
	}
	if l.send(wgFrame(wgInitiation, initiationSize, 99)) {
		t.Fatalf("initiation %d went into a lane of %d", handshakeLane+1, handshakeLane)
	}
	// Packets that look like handshakes but aren't stay packets.
	for i, size := range []int{initiationSize + 16, keepaliveSize + 16} {
		typ := byte(wgInitiation)
		if i == 1 {
			typ = wgData
		}
		if !l.send(wgFrame(typ, size, byte(50+i))) {
			t.Fatalf("a %d-byte message of type %d didn't go into the packet queue", size, typ)
		}
	}
	c := l.node.Counters()
	if c.HandshakeQueueFull != 1 || l.handshakeQueueFull.Load() != 1 || c.QueueFull != 0 {
		t.Fatalf("HandshakeQueueFull %d (link %d), QueueFull %d; want 1, 1, 0", c.HandshakeQueueFull, l.handshakeQueueFull.Load(), c.QueueFull)
	}
	if len(l.queue) != 2 {
		t.Fatalf("%d in the packet queue, want 2", len(l.queue))
	}
}

// A flood of initiations (anything can be shaped like one) neither holds
// back a probe nor stops packets.
func TestHandshakeFloodStarvesNeither(t *testing.T) {
	l, _ := queueLink(t, func(o *Options) { o.QueueLen = 8 })
	for i := range handshakeLane {
		l.send(wgFrame(wgInitiation, initiationSize, byte(i)))
	}
	for i := range 3 {
		l.send(wgFrame(wgData, dataSize, byte(100+i)))
	}
	var got []what
	for i := 0; len(l.handshake) > 0 || len(l.queue) > 0; i++ {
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
	// The probe, then 4 handshake frames before each packet.
	if want := []int{5, 10, 15}; !equalInts(packetsAt, want) {
		t.Fatalf("packets written at %v, want %v: %v", packetsAt, want, got)
	}
}

// step takes the next frame as the writer would, after the clock moves by
// d, and returns its tag and how many packets CoDel has dropped so far.
func step(t *testing.T, l *link, c *lclock, d time.Duration) (byte, uint64) {
	t.Helper()
	c.add(d)
	if len(l.queue) == 0 {
		t.Fatal("nothing queued")
	}
	out := make(chan *[]byte, 1)
	go func() {
		b, _ := l.next()
		out <- b
	}()
	select {
	case b := <-out:
		defer putBuf(b)
		return whatOf(b).tag, l.node.Counters().QueueExpired
	case <-time.After(5 * time.Second):
		t.Fatalf("nothing written: every packet queued was dropped (%d)", l.node.Counters().QueueExpired)
		return 0, 0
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
	l, c := queueLink(t, func(o *Options) { o.QueueLen = 64 })
	queueData(l, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	for i, s := range []struct {
		d       time.Duration
		tag     byte
		dropped uint64
	}{
		{4 * time.Millisecond, 0, 0},   // under the target
		{6 * time.Millisecond, 1, 0},   // over it: the interval starts
		{0, 2, 0},                      // within the interval
		{60 * time.Millisecond, 3, 0},  // still within it
		{40 * time.Millisecond, 5, 1},  // an interval over the target: 4 dropped
		{0, 6, 1},                      // the next drop is an interval later
		{100 * time.Millisecond, 8, 2}, // 7 dropped; the next 100/sqrt(2) ms later
		{70 * time.Millisecond, 9, 2},  // not yet
		{time.Millisecond, 11, 3},      // 10 dropped
	} {
		tag, dropped := step(t, l, c, s.d)
		if tag != s.tag || dropped != s.dropped {
			t.Fatalf("step %d (+%v): wrote %d with %d dropped, want %d with %d", i, s.d, tag, dropped, s.tag, s.dropped)
		}
	}
	if n := l.queueExpired.Load(); n != 3 || l.node.Counters().QueueFull != 0 {
		t.Fatalf("the link's QueueExpired %d, QueueFull %d; want 3, 0", n, l.node.Counters().QueueFull)
	}
}

// A packet under the target ends the drops; a new standing queue must
// last an interval again before the next.
func TestCoDelStopsUnderTheTarget(t *testing.T) {
	l, c := queueLink(t, func(o *Options) { o.QueueLen = 64 })
	queueData(l, 0, 1, 2, 3, 4)
	for i, s := range []struct {
		d       time.Duration
		queue   []byte // queued before the step
		tag     byte
		dropped uint64
	}{
		{200 * time.Millisecond, nil, 0, 0},                 // over the target: the interval starts
		{100 * time.Millisecond, nil, 2, 1},                 // 1 dropped, the next due in 100 ms
		{0, nil, 3, 1},                                      //
		{0, []byte{10, 11}, 4, 1},                           //
		{0, nil, 10, 1},                                     // fresh, under the target: the drops end
		{0, nil, 11, 1},                                     //
		{100 * time.Millisecond, []byte{12, 13, 14}, 12, 1}, // when the next drop was due: none, the interval starts over
		{100 * time.Millisecond, nil, 14, 2},                // an interval over: 13 dropped
	} {
		queueData(l, s.queue...)
		tag, dropped := step(t, l, c, s.d)
		if tag != s.tag || dropped != s.dropped {
			t.Fatalf("step %d (+%v): wrote %d with %d dropped, want %d with %d", i, s.d, tag, dropped, s.tag, s.dropped)
		}
	}
}

// The last packet waiting is never dropped, however long it waited.
func TestCoDelKeepsTheLastPacket(t *testing.T) {
	l, c := queueLink(t, nil)
	queueData(l, 0, 1)
	if tag, _ := step(t, l, c, 50*time.Millisecond); tag != 0 {
		t.Fatalf("wrote %d first", tag)
	}
	if tag, dropped := step(t, l, c, time.Second); tag != 1 || dropped != 0 {
		t.Fatalf("wrote %d with %d dropped, want the last packet with none", tag, dropped)
	}
}

// With THINKPOL_LAB_PATH_QUEUE=taildrop the link queue is as it was
// before: one queue for every packet frame, dropping only when full.
func TestLabTailDropQueue(t *testing.T) {
	t.Setenv(labQueueVariable, "taildrop3")
	l, c := queueLink(t, func(o *Options) { o.QueueLen = 0 })
	queueData(l, 0, 1)
	l.send(wgFrame(wgInitiation, initiationSize, 2))
	if l.send(wgFrame(wgInitiation, initiationSize, 3)) {
		t.Fatal("a fourth frame went into a queue of 3")
	}
	var got []byte
	for _, d := range []time.Duration{time.Second, time.Second, time.Second} {
		tag, dropped := step(t, l, c, d)
		if dropped != 0 {
			t.Fatalf("%d dropped for waiting", dropped)
		}
		got = append(got, tag)
	}
	if string(got) != string([]byte{0, 1, 2}) {
		t.Fatalf("wrote %v, want 0 1 2 in queue order", got)
	}
}

func equalWhat(a, b []what) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
