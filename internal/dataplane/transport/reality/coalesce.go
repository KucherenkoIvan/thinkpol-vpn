package reality

import (
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// headWait is the most a record's first frame waits at the far end
	// for the rest of its record where the record cap binds: CoDel's
	// target.
	headWait = 5 * time.Millisecond
	// fullFrame is the plaintext of a full packet's frame, by which the
	// record cap counts frames. The overlay's largest MTU makes it 50
	// bytes longer, which leaves a capped record's head under headWait.
	fullFrame = 1430
)

// recordCap is how many whole frames a record carries on a link written at
// rate bytes a second, or 0 for full records, whose last frame goes on in
// the next. Below the rate that sends a full record in headWait, a record
// is whole frames, so its size is one that a record per packet would sum
// to; before there is a rate it is one frame.
func recordCap(rate uint64) int {
	n := rate / uint64(time.Second/headWait)
	if n >= maxPlaintext {
		return 0
	}
	return max(1, int(n/fullFrame))
}

// coalescer is what a coalescing link holds of records not yet written;
// the link's wmu guards all but cap.
type coalescer struct {
	cap    atomic.Int64 // recordCap of the path layer's current rate
	buf    []byte       // plaintext held: whole frames but for the first's head
	frames int          // the frames that end in buf
	done   int          // frames wholly written, not yet reported
}

// Batching implements transport.BatchWriter: the option coalesce.
func (l *link) Batching() bool { return l.coalesce }

// WriteFrame implements transport.BatchWriter: the unit is a TLS record,
// its cap recordCap's.
func (l *link) WriteFrame(f []byte, more bool) (written int, capped bool, err error) {
	var refused error
	if len(f) > 0 {
		refused = transport.CheckPacketSize(f)
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if l.isClosed() {
		return 0, false, l.closedErr()
	}
	c, atCap := &l.co, l.atCap.Load()
	limit := int(c.cap.Load())
	if len(f) > 0 && refused == nil {
		if limit > 0 && len(c.buf)+frameHeader+len(f) > maxPlaintext {
			// No room for another whole frame.
			if err := l.writeHeldLocked(len(c.buf), true); err != nil {
				return 0, false, err
			}
		}
		c.buf = binary.BigEndian.AppendUint16(c.buf, uint16(len(f)))
		c.buf = append(c.buf, f...)
		c.frames++
	}
	switch {
	case limit == 0 && len(c.buf) >= maxPlaintext:
		err = l.writeHeldLocked(maxPlaintext, true)
	case limit > 0 && c.frames >= limit:
		err = l.writeHeldLocked(len(c.buf), true)
	}
	if err == nil && !more {
		err = l.flushLocked()
	}
	if err != nil {
		return 0, false, err
	}
	written, c.done = c.done, 0
	return written, l.atCap.Load() != atCap, refused
}

// flushLocked writes what is held, if anything, as one record.
func (l *link) flushLocked() error {
	if len(l.co.buf) == 0 {
		return nil
	}
	return l.writeHeldLocked(len(l.co.buf), false)
}

// writeHeldLocked writes the first n bytes held as one record, padded if
// that is all of them: what a full record leaves over is the last frame's
// tail. A frame adds less than a full record, so one is all a call fills.
func (l *link) writeHeldLocked(n int, atCap bool) error {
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
	if atCap {
		l.atCap.Add(1)
	}
	c.done += ends
	c.frames -= ends
	c.buf = c.buf[:copy(c.buf, rest)]
	return nil
}
