package path

import (
	"math"
	"time"
)

type packetQueue interface {
	// CoDel calls pop only after more said a packet waits, and only the link's
	// writer takes packets, so one is there.
	pop() queuedFrame
	more() bool           // whether packets wait behind the one taken
	expire(q queuedFrame) // drops a packet that waited too long
}

// RFC 8289's defaults, in nanoseconds.
const (
	codelTarget   = int64(5 * time.Millisecond)
	codelInterval = int64(100 * time.Millisecond)
)

// codel is CoDel (RFC 8289) at dequeue: a queue that only tail-drops lets a
// slow link hold seconds of packets, while CoDel keeps the standing wait near
// its target at any rate. Only the link's writer uses it.
type codel struct {
	// firstAbove: when the wait will have been above target for an interval (0:
	// it isn't above); dropNext: when the next drop is due.
	firstAbove, dropNext int64
	// count: drops in this dropping state; lastCount: count when the
	// last dropping state began.
	count, lastCount uint32
	dropping         bool
}

// okToDrop is RFC 8289's ok_to_drop. The last packet waiting is never dropped
// (the RFC's "less than a packet's worth queued"), so a drop always leaves one
// to pop.
func (c *codel) okToDrop(now int64, q queuedFrame, pq packetQueue) bool {
	if now-q.at < codelTarget || !pq.more() {
		c.firstAbove = 0
		return false
	}
	if c.firstAbove == 0 {
		c.firstAbove = now + codelInterval
		return false
	}
	return now >= c.firstAbove
}

func (c *codel) controlLaw(t int64) int64 {
	return t + int64(float64(codelInterval)/math.Sqrt(float64(c.count)))
}

// dequeue is RFC 8289's, with q just taken off pq.
func (c *codel) dequeue(now int64, q queuedFrame, pq packetQueue) queuedFrame {
	ok := c.okToDrop(now, q, pq)
	if c.dropping {
		if !ok {
			c.dropping = false
			return q
		}
		for now >= c.dropNext && c.dropping {
			pq.expire(q)
			c.count++
			q = pq.pop()
			if !c.okToDrop(now, q, pq) {
				c.dropping = false
			} else {
				c.dropNext = c.controlLaw(c.dropNext)
			}
		}
		return q
	}
	if !ok {
		return q
	}
	pq.expire(q)
	c.dropping = true
	// Back in a dropping state soon after the last one: resume near the
	// drop rate it ended at.
	delta := c.count - c.lastCount
	if delta > 1 && now-c.dropNext < 16*codelInterval {
		c.count = delta
	} else {
		c.count = 1
	}
	c.dropNext = c.controlLaw(now)
	c.lastCount = c.count
	q = pq.pop()
	// Only for firstAbove: the packet behind is written whatever this
	// says.
	c.okToDrop(now, q, pq)
	return q
}
