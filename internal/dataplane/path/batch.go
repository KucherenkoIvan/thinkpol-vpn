package path

import (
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
	seq                       uint32
	size                      int
	stamped, expects, control bool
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
		closing := (*p)[0] == kindProbe && (*p)[1]&flagClosing != 0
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
	live := f[0] == kindProbe || f[0] == kindProbeReply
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
// that wrote: frames are timed from the write that completed them. It
// reports whether the link is still open.
func (l *link) hand(b *batch, f []byte, more bool) bool {
	var h heldFrame
	if len(f) > 0 {
		h.control = f[0] == kindProbe || f[0] == kindProbeReply
		f, h.seq, h.stamped = l.stamp(f)
		h.size, h.expects = len(f), h.stamped && expectsAnswer(f)
	}
	at := l.node.now()
	written, capped, err := b.w.WriteFrame(f, more)
	if len(f) > 0 && err == nil {
		b.held = append(b.held, h)
	}
	b.behind = b.behind || capped
	for _, w := range b.held[:written] {
		if w.stamped {
			l.written(w.seq, at, w.expects, nil)
		}
		l.countOut(w.size, w.control)
	}
	b.held = b.held[:copy(b.held, b.held[written:])]
	if err == nil {
		return true
	}
	if h.stamped {
		l.written(h.seq, at, false, err)
	}
	return l.writeFailed(h.size, err)
}
