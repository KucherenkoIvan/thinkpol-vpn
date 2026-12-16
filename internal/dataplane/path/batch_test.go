package path

import (
	"encoding/binary"
	"fmt"
	"net"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// unitLink is a transport that writes units of up to limit frames (0: no
// cap) and keeps what it wrote.
type unitLink struct {
	*fakeLink
	off   bool // the transport's option is off
	limit int
	// straddles: the last frame of a unit at the cap ends in the next.
	straddles bool
	// each runs in every WriteFrame, which is its n'th from 1, before it
	// takes f (nil: the end mark), and its error is the call's.
	each func(n int, f []byte) error

	calls   int
	frames  [][]byte // held
	done    int      // of frames, written and not reported; with straddles, all but a straddling one
	units   [][][]byte
	packets [][]byte // WritePacket's
}

func (u *unitLink) Batching() bool { return !u.off }

func (u *unitLink) WritePacket(f []byte) error {
	u.packets = append(u.packets, slices.Clone(f))
	return nil
}

func (u *unitLink) WriteFrame(f []byte, more bool) (written int, capped bool, err error) {
	u.calls++
	if u.each != nil {
		err = u.each(u.calls, f)
	}
	if err == net.ErrClosed {
		return 0, false, err
	}
	if len(f) > 0 && err == nil {
		u.frames = append(u.frames, slices.Clone(f))
	}
	if n := len(u.frames); u.limit > 0 && n > 0 && n%u.limit == 0 && len(f) > 0 && err == nil {
		capped = true
	}
	switch {
	case capped && u.straddles && more:
		// The frame's tail stays held.
		u.units = append(u.units, u.frames[:len(u.frames):len(u.frames)])
		written = len(u.frames) - 1
		u.frames = u.frames[len(u.frames)-1:]
	case (capped || !more) && len(u.frames) > 0:
		u.units = append(u.units, u.frames)
		written = len(u.frames)
		u.frames = nil
	}
	return written, capped, err
}

// wrote names the units written, each frame as whatOf does.
func (u *unitLink) wrote() [][]what {
	var out [][]what
	for _, unit := range u.units {
		var w []what
		for _, f := range unit {
			w = append(w, whatOf(&f))
		}
		out = append(out, w)
	}
	return out
}

// Frames as the batch tests queue and find them.
func dataWhat(tag byte) what  { return what{wgData, dataSize, tag} }
func hsWhat(tag byte) what    { return what{wgInitiation, initiationSize, tag} }
func probeWhat(tag byte) what { return what{kind: -1, tag: tag} }

func queueHandshake(l *link, tag byte) { l.send(wgFrame(wgInitiation, initiationSize, tag)) }

// batching runs f in a bubble over a link to u with no reader: what f
// queues is written once f calls settle, which runs the writer until it
// waits for a frame or ends, and fails if the transport holds one then.
func batching(t *testing.T, u *unitLink, f func(l *link, c *lclock, settle func())) {
	t.Helper()
	bubble(t, func(t *testing.T) {
		l, c := queueLink(t, func(o *Options) { o.QueueLen = 64 })
		l.nb.node = l.node
		u.fakeLink = l.tl.(*fakeLink)
		l.tl = u
		var ended chan struct{}
		settle := func() {
			t.Helper()
			if ended == nil {
				ended = make(chan struct{})
				go func() { defer close(ended); l.writeLoop() }()
			}
			synctest.Wait()
			select {
			case <-ended:
				if !l.closed() {
					t.Error("the writer ended on an open link")
				}
			default:
				if n := len(u.frames); n > 0 {
					t.Errorf("the writer waits for a frame while the transport holds %d", n)
				}
			}
		}
		f(l, c, settle)
		l.close("the test is over", nil)
		settle()
	})
}

func wantUnits(t *testing.T, u *unitLink, want ...[]what) {
	t.Helper()
	if got := u.wrote(); !slices.EqualFunc(got, want, slices.Equal[[]what]) {
		t.Errorf("wrote units\n%v\nwant\n%v", got, want)
	}
}

// at runs f in the n'th WriteFrame, and fails no call.
func at(calls map[int]func()) func(int, []byte) error {
	return func(n int, _ []byte) error {
		if f := calls[n]; f != nil {
			f()
		}
		return nil
	}
}

// A frame that comes to a waiting writer is written by itself at once,
// and so is the last of a burst: nothing waits for the next.
func TestAFrameLeavesAtOnce(t *testing.T) {
	u := &unitLink{}
	batching(t, u, func(l *link, _ *lclock, settle func()) {
		queueData(l, 1)
		settle()
		queueData(l, 2)
		settle()
		wantUnits(t, u, []what{dataWhat(1)}, []what{dataWhat(2)})
		u.each = at(map[int]func(){3: func() { queueData(l, 4, 5, 6) }})
		queueData(l, 3)
		settle()
		wantUnits(t, u, []what{dataWhat(1)}, []what{dataWhat(2)}, []what{dataWhat(3)}, []what{dataWhat(4), dataWhat(5), dataWhat(6)})
		if got := l.packetsOut.Load(); got != 6 || l.node.Counters().ControlSent != 0 {
			t.Errorf("%d packets out, %d control frames; want 6, 0", got, l.node.Counters().ControlSent)
		}
	})
}

// CoDel dropping what was behind a frame leaves the lane empty after the
// writer took it: the frame, and what is held, go out before the writer
// waits. A dropped frame is in no unit.
func TestATailIsWrittenBeforeTheWriterWaits(t *testing.T) {
	u := &unitLink{}
	batching(t, u, func(l *link, c *lclock, settle func()) {
		queueData(l, 1, 2, 3)
		c.add(10 * time.Millisecond) // over the target: 1 starts the interval
		u.each = at(map[int]func(){1: func() { c.add(codelDuration) }})
		settle()
		wantUnits(t, u, []what{dataWhat(1), dataWhat(3)})
		if n := l.queueExpired.Load(); n != 1 {
			t.Errorf("CoDel dropped %d, want 1: the test is of a drop", n)
		}
	})
}

const codelDuration = time.Duration(codelInterval)

// CoDel judges every packet of a batch: a standing queue drained into
// units loses what it loses written one by one.
func TestCoDelJudgesBatchedPackets(t *testing.T) {
	drops := func(off bool) (out []byte, dropped uint64) {
		u := &unitLink{off: off, limit: 4}
		batching(t, u, func(l *link, c *lclock, settle func()) {
			l.codel = codel{firstAbove: l.node.now(), count: 4, lastCount: 1, dropping: true, dropNext: l.node.now()}
			for i := range byte(20) {
				queueData(l, i)
			}
			c.add(codelDuration)
			settle()
			dropped = l.queueExpired.Load()
		})
		frames := u.packets
		for _, unit := range u.units {
			frames = append(frames, unit...)
		}
		for _, f := range frames {
			out = append(out, f[len(f)-1])
		}
		return out, dropped
	}
	want, n := drops(true)
	got, m := drops(false)
	if n == 0 || m != n || !slices.Equal(got, want) {
		t.Errorf("batched, %d dropped and %v written; one by one, %d and %v", m, got, n, want)
	}
}

// A link that closes while its transport holds frames ends its writer,
// with what still waits in the lanes taken and no wait in between; so does
// the transport closing under a write.
func TestAClosingLinkEndsItsBatches(t *testing.T) {
	t.Run("closed", func(t *testing.T) {
		u := &unitLink{}
		batching(t, u, func(l *link, _ *lclock, settle func()) {
			u.each = at(map[int]func(){2: func() { l.close("the node stopped", nil) }})
			queueData(l, 1, 2, 3, 4)
			settle()
			wantUnits(t, u, []what{dataWhat(1), dataWhat(2), dataWhat(3), dataWhat(4)})
		})
	})
	t.Run("the transport closed", func(t *testing.T) {
		u := &unitLink{each: func(n int, _ []byte) error {
			if n == 2 {
				return net.ErrClosed
			}
			return nil
		}}
		batching(t, u, func(l *link, _ *lclock, settle func()) {
			queueData(l, 1, 2, 3)
			settle()
			if !l.closed() || u.calls != 2 || len(u.units) != 0 || l.packetsOut.Load() != 0 {
				t.Errorf("closed %v after %d calls, %d units, %d packets out; want closed at the second, with nothing written or counted",
					l.closed(), u.calls, len(u.units), l.packetsOut.Load())
			}
		})
	})
	t.Run("at the end mark", func(t *testing.T) {
		u := &unitLink{}
		batching(t, u, func(l *link, _ *lclock, settle func()) {
			u.each = func(n int, f []byte) error {
				switch {
				case n == 1:
					queueHandshake(l, 9)
				case len(f) == 0:
					return net.ErrClosed
				}
				return nil
			}
			queueData(l, 1, 2)
			settle()
			if !l.closed() || u.calls != 2 {
				t.Errorf("closed %v after %d calls, want closed at the end mark, the second", l.closed(), u.calls)
			}
		})
	})
}

// A close notice goes out after what is held and ends the link.
func TestACloseNoticeEndsABatch(t *testing.T) {
	u := &unitLink{limit: 2}
	batching(t, u, func(l *link, _ *lclock, settle func()) {
		// At the third, so that the run has written a unit of the cap and
		// the notice rides.
		u.each = at(map[int]func(){3: func() {
			n := probeFrame(9)
			(*n)[1] |= flagClosing
			l.sendControl(n)
		}})
		queueData(l, 1, 2, 3, 4)
		settle()
		wantUnits(t, u, []what{dataWhat(1), dataWhat(2)}, []what{dataWhat(3), probeWhat(9)})
		if !l.closed() {
			t.Error("the link is open after its close notice")
		}
	})
}

// A frame the transport refuses is dropped and counted alone: what it
// held, and what follows, goes out, also when the refused frame was the
// last.
func TestARefusedFrameLeavesTheBatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused byte
		err     error
		want    []what
	}{
		{"too long, in the middle", 2, transport.ErrPacketTooLong, []what{dataWhat(1), dataWhat(3)}},
		{"too long, last", 3, transport.ErrPacketTooLong, []what{dataWhat(1), dataWhat(2)}},
		{"another error", 2, fmt.Errorf("busy"), []what{dataWhat(1), dataWhat(3)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &unitLink{each: func(_ int, f []byte) error {
				if f[len(f)-1] == tc.refused {
					return tc.err
				}
				return nil
			}}
			batching(t, u, func(l *link, _ *lclock, settle func()) {
				l.lv.acks = true
				queueData(l, 1, 2, 3)
				settle()
				wantUnits(t, u, tc.want)
				c := l.node.Counters()
				if tooLong := tc.err == transport.ErrPacketTooLong; l.packetsOut.Load() != 2 || (c.TooLarge == 1) != tooLong || (c.WriteFailed == 1) == tooLong {
					t.Errorf("%d packets out, %d too large, %d failed", l.packetsOut.Load(), c.TooLarge, c.WriteFailed)
				}
				// A refused frame's seq goes to the next.
				for i, f := range u.units[0] {
					if seq := binary.BigEndian.Uint32(f[headerSizeV1:]); seq != uint32(i+1) {
						t.Errorf("frame %d of the unit has seq %d, want %d", i, seq, i+1)
					}
				}
			})
		})
	}
}

// Frames take their seqs in the order they are written, whichever lane
// they came from, and each the latest ack.
func TestBatchedFramesAreStampedInOrder(t *testing.T) {
	u := &unitLink{limit: 3}
	batching(t, u, func(l *link, _ *lclock, settle func()) {
		l.lv.acks = true
		u.each = func(n int, _ []byte) error {
			l.lmu.Lock()
			l.lv.recv = uint32(100 + n)
			l.lmu.Unlock()
			if n == 4 {
				l.sendControl(probeFrame(9))
				queueHandshake(l, 8)
			}
			return nil
		}
		queueData(l, 1, 2, 3, 4, 5, 6)
		settle()
		wantUnits(t, u, []what{dataWhat(1), dataWhat(2), dataWhat(3)}, []what{dataWhat(4), probeWhat(9), hsWhat(8)}, []what{dataWhat(5), dataWhat(6)})
		n := uint32(0)
		for _, unit := range u.units {
			for _, f := range unit {
				n++
				off := headerSizeV1
				if f[0] == kindProbe {
					off = probeSizeV1
				}
				// The call before f's set the ack f takes.
				ack := 100 + n - 1
				if n == 1 {
					ack = 0
				}
				if seq := binary.BigEndian.Uint32(f[off:]); seq != n {
					t.Errorf("frame %d has seq %d", n, seq)
				}
				if got := binary.BigEndian.Uint32(f[off+4:]); got != ack {
					t.Errorf("frame %d acks %d, want %d", n, got, ack)
				}
			}
		}
	})
}

// A frame whose tail is held counts as written, and is timed, only from
// the write its last byte went in.
func TestAStraddlingFrameIsWrittenWithItsLastByte(t *testing.T) {
	u := &unitLink{limit: 2, straddles: true}
	batching(t, u, func(l *link, c *lclock, settle func()) {
		l.lv.acks = true
		var out []uint64
		var timed []uint32
		u.each = func(n int, _ []byte) error {
			out = append(out, l.packetsOut.Load())
			l.lmu.Lock()
			timed = append(timed, l.pace.timedSeq)
			// Answered at once: the next frame written is timed.
			l.pace.timedAt = 0
			l.lmu.Unlock()
			c.add(time.Millisecond)
			return nil
		}
		queueData(l, 1, 2, 3)
		start := l.node.now()
		settle()
		// 1 and 2 fill a unit, 2's tail goes with 3.
		if want := []uint64{0, 0, 1}; !slices.Equal(out, want) {
			t.Errorf("packets out before each write %v, want %v", out, want)
		}
		if want := []uint32{0, 0, 1}; !slices.Equal(timed, want) {
			t.Errorf("timed before each write seqs %v, want %v", timed, want)
		}
		if l.pace.timedSeq != 2 || l.pace.timedAt != start+2*int64(time.Millisecond) {
			t.Errorf("timed seq %d from %v, want 2 from the third write, 2ms", l.pace.timedSeq, time.Duration(l.pace.timedAt-start))
		}
		if n := l.packetsOut.Load(); n != 3 {
			t.Errorf("%d packets out, want 3", n)
		}
	})
}

// Until the writer's run wrote a unit of the cap, a handshake message and
// a probe are units of their own, what was held written first.
func TestAControlFrameIsAloneUnderLightLoad(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue func(l *link)
		want  what
	}{
		{"handshake", func(l *link) { queueHandshake(l, 9) }, hsWhat(9)},
		{"probe", func(l *link) { l.sendControl(probeFrame(9)) }, probeWhat(9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &unitLink{limit: 10}
			batching(t, u, func(l *link, _ *lclock, settle func()) {
				// Ahead of packets, with nothing held.
				tc.queue(l)
				queueData(l, 1, 2)
				// With 3 and 4 held.
				u.each = at(map[int]func(){3: func() { queueData(l, 3, 4, 5, 6) }, 5: func() { tc.queue(l) }})
				settle()
				wantUnits(t, u, []what{tc.want}, []what{dataWhat(1), dataWhat(2)},
					[]what{dataWhat(3), dataWhat(4)}, []what{tc.want}, []what{dataWhat(5), dataWhat(6)})
			})
		})
	}
	t.Run("keepalive rides", func(t *testing.T) {
		u := &unitLink{limit: 10}
		batching(t, u, func(l *link, _ *lclock, settle func()) {
			u.each = at(map[int]func(){1: func() { l.send(wgFrame(wgData, keepaliveSize, 9)) }})
			queueData(l, 1, 2)
			settle()
			wantUnits(t, u, []what{dataWhat(1), {wgData, keepaliveSize, 9}, dataWhat(2)})
		})
	})
}

// Once the run wrote a unit of the cap, both ride like packets; the next
// run starts over.
func TestAControlFrameRidesBehind(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue func(l *link)
		want  what
	}{
		{"handshake", func(l *link) { queueHandshake(l, 9) }, hsWhat(9)},
		{"probe", func(l *link) { l.sendControl(probeFrame(9)) }, probeWhat(9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &unitLink{limit: 3}
			batching(t, u, func(l *link, _ *lclock, settle func()) {
				u.each = at(map[int]func(){4: func() { tc.queue(l) }})
				queueData(l, 1, 2, 3, 4, 5)
				settle()
				wantUnits(t, u, []what{dataWhat(1), dataWhat(2), dataWhat(3)}, []what{dataWhat(4), tc.want, dataWhat(5)})
				// A new run: alone again.
				u.units = nil
				tc.queue(l)
				queueData(l, 6)
				settle()
				wantUnits(t, u, []what{tc.want}, []what{dataWhat(6)})
			})
		})
	}
}

// flood queues a packet and then a handshake-shaped frame in every
// WriteFrame that takes a packet, so each handshake meets a held packet,
// for n packets.
func flood(l *link, c *lclock, u *unitLink, n int, each time.Duration) {
	queueData(l, 0, 0)
	left := n
	u.each = func(_ int, f []byte) error {
		if len(f) == 0 || left == 0 || whatOf(&f).kind != wgData {
			return nil
		}
		left--
		c.add(each)
		queueHandshake(l, 1)
		queueData(l, 0)
		return nil
	}
}

// earlyUnits counts the units that a lone handshake follows: those it
// ended early.
func earlyUnits(u *unitLink) (early int) {
	for i, unit := range u.wrote() {
		if i > 0 && len(unit) == 1 && unit[0] == hsWhat(1) {
			early++
		}
	}
	return early
}

// A flood of handshake-shaped frames, as a relayed peer can send, ends at
// most a burst of two units early and one per 100 ms.
func TestAHandshakeFloodHasACutBudget(t *testing.T) {
	u := &unitLink{}
	batching(t, u, func(l *link, c *lclock, settle func()) {
		start := l.node.now()
		flood(l, c, u, 100, 4*time.Millisecond)
		settle()
		elapsed := time.Duration(l.node.now() - start)
		early, most := earlyUnits(u), 2+int(elapsed/(100*time.Millisecond))
		if early > most || early < most-1 {
			t.Errorf("%d units ended early in %v, want %d or one less", early, elapsed, most)
		}
	})
}

// A probe is alone, and takes no cut, however many handshakes there are.
func TestProbesSpendNoCut(t *testing.T) {
	u := &unitLink{}
	batching(t, u, func(l *link, _ *lclock, settle func()) {
		// Three probes, each with a packet held; then three handshakes.
		u.each = func(_ int, f []byte) error {
			if len(f) > 0 && whatOf(&f).kind == wgData {
				switch tag := f[len(f)-1]; {
				case tag <= 3:
					l.sendControl(probeFrame(tag))
				case tag <= 6:
					queueHandshake(l, tag)
				case tag == 7:
					l.sendControl(probeFrame(tag))
				}
			}
			return nil
		}
		queueData(l, 1, 2, 3, 4, 5, 6, 7, 8)
		settle()
		wantUnits(t, u,
			[]what{dataWhat(1)}, []what{probeWhat(1)}, []what{dataWhat(2)}, []what{probeWhat(2)}, []what{dataWhat(3)}, []what{probeWhat(3)},
			[]what{dataWhat(4)}, []what{hsWhat(4)}, []what{dataWhat(5)}, []what{hsWhat(5)},
			[]what{dataWhat(6), hsWhat(6), dataWhat(7)}, // no cut left
			[]what{probeWhat(7)}, []what{dataWhat(8)})
	})
}

// A handshake taken with nothing held ends nothing: eleven at once are
// each alone and leave the budget whole.
func TestHandshakesOnAnIdleLinkSpendNoCut(t *testing.T) {
	u := &unitLink{}
	batching(t, u, func(l *link, _ *lclock, settle func()) {
		var want [][]what
		for i := range byte(11) {
			queueHandshake(l, i)
			want = append(want, []what{hsWhat(i)})
		}
		settle()
		wantUnits(t, u, want...)
		u.units, u.calls = nil, 0
		u.each = at(map[int]func(){1: func() { queueHandshake(l, 21) }, 4: func() { queueHandshake(l, 22) }})
		queueData(l, 1, 2, 3)
		settle()
		wantUnits(t, u, []what{dataWhat(1)}, []what{hsWhat(21)}, []what{dataWhat(2)}, []what{hsWhat(22)}, []what{dataWhat(3)})
	})
}

// The cut budget: two at once, then one every 100 ms, and never more than
// two saved up.
func TestCutBudget(t *testing.T) {
	var c cutBudget
	ms := int64(time.Millisecond)
	for i, s := range []struct {
		at int64
		ok bool
	}{{1000, true}, {1000, true}, {1000, false}, {1099, false}, {1100, true}, {1100, false}, {1199, false}, {1200, true},
		{9000, true}, {9000, true}, {9000, false}} {
		if got := c.take(s.at * ms); got != s.ok {
			t.Errorf("take %d at %d ms: %v, want %v", i, s.at, got, s.ok)
		}
	}
}

// A transport whose batching is off gets a write a frame, as one that
// can't batch does.
func TestNoBatchesToATransportThatHasItOff(t *testing.T) {
	u := &unitLink{off: true}
	batching(t, u, func(l *link, _ *lclock, settle func()) {
		queueData(l, 1, 2, 3)
		settle()
		if u.calls != 0 || len(u.packets) != 3 {
			t.Errorf("%d WriteFrames and %d WritePackets, want 0 and 3", u.calls, len(u.packets))
		}
	})
}
