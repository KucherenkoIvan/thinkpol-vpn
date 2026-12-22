package reality

import (
	"encoding/binary"
	"slices"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// headWait is the most a record's first frame waits at the far end for
	// the rest of its record where the record cap binds: CoDel's target.
	headWait = 5 * time.Millisecond
	// fullFrame is the plaintext of a full packet's frame. The overlay's
	// largest MTU makes it 50 bytes longer, which leaves a capped record's
	// head under headWait.
	fullFrame = 1430
)

// recordCap is how many whole frames a record carries on a link written at rate
// bytes a second, or 0 for full records, whose last frame goes on in the next.
// Below the rate that sends a full record in headWait, a record is whole frames, so
// its size is one that a record per packet would sum to.
func recordCap(rate uint64) int {
	n := rate / uint64(time.Second/headWait)
	if n >= maxPlaintext {
		return 0
	}
	return max(1, int(n/fullFrame))
}

// recordRoom is the most plaintext a record of several frames carries: what the
// largest bucket holds, past which no bucket would hide the record's size. A frame
// too long for it is a record of its own.
func recordRoom(p transport.Padding) int {
	if p.Mode != transport.PadToBuckets {
		return maxPlaintext
	}
	return int(slices.Max(p.Buckets[:])) - recordOverhead
}

// coalescer is what a coalescing link holds of records not yet written; the link's
// wmu guards buf and frames.
type coalescer struct {
	cap    atomic.Int64 // recordCap of the path layer's current rate
	room   atomic.Int64 // recordRoom of the map's padding
	buf    []byte       // whole frames but for the first's head
	frames int          // the frames that end in buf
}

func (l *link) Batching() bool { return l.coalesce }

func (l *link) WriteFrame(f []byte, more bool) (held int, capped bool, err error) {
	var refused error
	if len(f) > 0 {
		if refused = transport.CheckPacketSize(f); refused != nil {
			f = nil
		}
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if l.isClosed() {
		return 0, false, l.closedErr()
	}
	c := &l.co
	limit, room := int(c.cap.Load()), int(c.room.Load())
	straddle := limit == 0 && room == maxPlaintext
	var atCap uint64
	if len(f) > 0 {
		if !straddle && len(c.buf) > 0 && len(c.buf)+frameHeader+len(f) > room {
			if err := l.writeHeldLocked(len(c.buf)); err != nil {
				return 0, false, err
			}
			atCap++
		}
		c.buf = binary.BigEndian.AppendUint16(c.buf, uint16(len(f)))
		c.buf = append(c.buf, f...)
		c.frames++
	}
	// f adds less than a full record, so it fills one at most: a second beside
	// the one it found no room in.
	switch {
	case straddle && len(c.buf) >= maxPlaintext:
		err = l.writeHeldLocked(maxPlaintext)
		atCap++
	case limit > 0 && c.frames >= limit:
		err = l.writeHeldLocked(len(c.buf))
		atCap++
	}
	if err == nil && !more {
		err = l.flushLocked()
	}
	if err != nil {
		return 0, false, err
	}
	l.atCap.Add(atCap)
	return c.frames, atCap > 0, refused
}

func (l *link) flushLocked() error {
	if len(l.co.buf) == 0 {
		return nil
	}
	return l.writeHeldLocked(len(l.co.buf))
}

// writeHeldLocked writes the first n bytes held as one record, padded only if that
// is all of them: what a full record leaves over is the last frame's tail.
func (l *link) writeHeldLocked(n int) error {
	c := &l.co
	ends := c.frames
	rest := c.buf[n:]
	if len(rest) > 0 {
		ends--
	} else {
		size := n + recordOverhead
		pad := l.shaping.Load().Padding.Size(size) - size
		c.buf = appendPadding(c.buf, min(pad, maxPlaintext-n))
	}
	if err := l.writeRecordLocked(c.buf[:len(c.buf)-len(rest)], ends, n-ends*frameHeader); err != nil {
		return err
	}
	c.frames -= ends
	c.buf = c.buf[:copy(c.buf, rest)]
	return nil
}
