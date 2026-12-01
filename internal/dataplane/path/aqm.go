package path

import (
	"math"
	"time"
)

// packetQueue is a link's packet queue as its AQM sees it, at dequeue.
type packetQueue interface {
	pop() (queued, bool) // the next packet, without waiting
	more() bool          // whether packets wait behind the one taken
	expire(q queued)     // drops a packet that waited too long
}

// CoDel's parameters (RFC 8289's defaults): a packet's wait above
// codelTarget for codelInterval starts the drops.
const (
	codelTarget   = int64(5 * time.Millisecond)
	codelInterval = int64(100 * time.Millisecond)
)

// aqm is CoDel (RFC 8289) on a link's packet queue, at dequeue: a queue
// that only tail-drops drops once it is full, by which time a slow link
// holds seconds of packets, while CoDel keeps the standing wait near its
// target at any rate. Only the link's writer uses it.
type aqm struct {
	off                  bool // tail drop only (THINKPOL_LAB_PATH_QUEUE)
	firstAbove, dropNext int64
	count, lastCount     uint32
	dropping             bool
}

// okToDrop is RFC 8289's ok_to_drop: q's wait has been above target for
// an interval. The last packet waiting is never dropped (the RFC's "less
// than a packet's worth queued").
func (a *aqm) okToDrop(now int64, q queued, pq packetQueue) bool {
	if now-q.at < codelTarget || !pq.more() {
		a.firstAbove = 0
		return false
	}
	if a.firstAbove == 0 {
		a.firstAbove = now + codelInterval
		return false
	}
	return now >= a.firstAbove
}

func (a *aqm) controlLaw(t int64) int64 {
	return t + int64(float64(codelInterval)/math.Sqrt(float64(a.count)))
}

// dequeue is RFC 8289's: it takes q, just taken off pq at now, and
// returns the packet to write, q or one behind it once q was dropped;
// false once every packet waiting was.
func (a *aqm) dequeue(now int64, q queued, pq packetQueue) (queued, bool) {
	if a.off {
		return q, true
	}
	ok := a.okToDrop(now, q, pq)
	if a.dropping {
		if !ok {
			a.dropping = false
			return q, true
		}
		for now >= a.dropNext && a.dropping {
			pq.expire(q)
			a.count++
			var more bool
			if q, more = pq.pop(); !more {
				a.dropping = false
				a.firstAbove = 0
				return queued{}, false
			}
			if !a.okToDrop(now, q, pq) {
				a.dropping = false
			} else {
				a.dropNext = a.controlLaw(a.dropNext)
			}
		}
		return q, true
	}
	if !ok {
		return q, true
	}
	pq.expire(q)
	a.dropping = true
	delta := a.count - a.lastCount
	if delta > 1 && now-a.dropNext < 16*codelInterval {
		a.count = delta
	} else {
		a.count = 1
	}
	a.dropNext = a.controlLaw(now)
	a.lastCount = a.count
	next, more := pq.pop()
	if !more {
		a.firstAbove = 0
		return queued{}, false
	}
	a.okToDrop(now, next, pq)
	return next, true
}
