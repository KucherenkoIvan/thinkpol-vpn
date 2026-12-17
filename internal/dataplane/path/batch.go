package path

import (
	"errors"
	"net"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// The cut budget: lone handshakes end a record early at most once per
// cutEvery, with a burst of cutBurst, since a relayed peer can shape any
// packet like one.
const (
	cutEvery = int64(100 * time.Millisecond)
	cutBurst = 2
)

// cutBudget is a token bucket of cuts; fullAt is when it is full again.
type cutBudget struct{ fullAt int64 }

func (c *cutBudget) take(now int64) bool {
	fullAt := max(c.fullAt, now)
	if fullAt-now > (cutBurst-1)*cutEvery {
		return false
	}
	c.fullAt = fullAt + cutEvery
	return true
}

// batch is the writer's state on a link it batches to.
type batch struct {
	w transport.BatchWriter
	// held are the frames the transport took and hasn't wholly written,
	// oldest first: none means it holds nothing.
	held []heldFrame
	// behind: the run (the frames taken since the lanes were last empty)
	// has written a unit of the transport's cap.
	behind bool
	cuts   cutBudget
}

// heldFrame is what is settled of a frame once it is written.
type heldFrame struct {
	stamp
	size    int
	control bool
}

// writeBatches is writeLoop on a link whose transport batches: it hands
// on each frame with whether another waits, and so never waits in next
// while the transport holds part of a unit (the package doc, "Send
// queue").
func (l *link) writeBatches(w transport.BatchWriter) {
	b := &batch{w: w}
	for {
		p, ok := l.next()
		if !ok {
			return
		}
		// Read only now: CoDel may have dropped, in next, what waited
		// behind p.
		more := l.waiting()
		closing := closeNotice(*p)
		// Nothing follows a close notice.
		ok = l.writeBatched(b, *p, more && !closing)
		putBuf(p)
		if !ok {
			return
		}
		if closing {
			l.close(l.closeReason(), nil)
			return
		}
		if !more {
			b.behind = false
		}
	}
}

// writeBatched hands f on, in a unit of its own if it is a handshake
// message or a liveness frame and the writer isn't behind. It reports
// whether the link is still open.
func (l *link) writeBatched(b *batch, f []byte, more bool) bool {
	live := livenessFrame(f)
	if !b.behind && (live || handshakeFrame(f)) {
		switch {
		case len(b.held) == 0:
			more = false
		case live || b.cuts.take(l.node.now()):
			if !l.hand(b, nil, false) {
				return false
			}
			more = false
		}
	}
	return l.hand(b, f, more)
}

// hand gives the transport f, or with none the end mark, and settles what
// that wrote: frames are timed from the write that completed them. Every
// call counts as a write begun and ended, one that only holds f or writes
// what was held included, since each can block. It reports whether the link
// is still open.
func (l *link) hand(b *batch, f []byte, more bool) bool {
	var h heldFrame
	l.lmu.Lock()
	w := l.beginWriteLocked()
	if len(f) > 0 {
		h.control = livenessFrame(f)
		f, h.stamp = l.formatLocked(f)
		h.size = len(f)
	}
	l.lmu.Unlock()
	held, capped, err := b.w.WriteFrame(f, more)
	b.behind = b.behind || capped
	l.lmu.Lock()
	l.endWriteLocked()
	if errors.Is(err, net.ErrClosed) {
		l.lmu.Unlock()
		return l.writeFailed(h.size, err)
	}
	if len(f) > 0 && err == nil {
		b.held = append(b.held, h)
	}
	done := b.held[:len(b.held)-held]
	for _, d := range done {
		l.settleLocked(d.stamp, w, nil)
	}
	if err != nil {
		l.settleLocked(h.stamp, w, err)
	}
	l.lmu.Unlock()
	for _, d := range done {
		l.countOut(d.size, d.control)
	}
	b.held = b.held[:copy(b.held, b.held[len(done):])]
	return err == nil || l.writeFailed(h.size, err)
}
