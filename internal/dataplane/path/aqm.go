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

// aqm drops packets that waited too long in a link's queue, at dequeue:
// a full queue tail-drops only once it is full, by which time a slow link
// holds seconds of packets. Only the link's writer uses it.
type aqm struct {
	maxWait int64 // fixed cap: drop what waited longer; 0: none
	codel   bool  // CoDel (RFC 8289) instead of the fixed cap

	// CoDel's state.
	target, interval     int64
	firstAbove, dropNext int64
	count, lastCount     uint32
	dropping             bool
}

// dequeue takes q, just taken off q's queue at now, and returns the
// packet to write: q, or one behind it once q was dropped; false once
// every packet waiting was.
func (a *aqm) dequeue(now int64, q queued, pq packetQueue) (queued, bool) {
	if a.codel {
		return a.codelDequeue(now, q, pq)
	}
	if a.maxWait <= 0 {
		return q, true
	}
	for now-q.at > a.maxWait {
		pq.expire(q)
		var ok bool
		if q, ok = pq.pop(); !ok {
			return queued{}, false
		}
	}
	return q, true
}

// okToDrop is RFC 8289's ok_to_drop: q's wait has been above target for
// an interval. The last packet waiting is never dropped (the RFC's "less
// than a packet's worth queued").
func (a *aqm) okToDrop(now int64, q queued, pq packetQueue) bool {
	if now-q.at < a.target || !pq.more() {
		a.firstAbove = 0
		return false
	}
	if a.firstAbove == 0 {
		a.firstAbove = now + a.interval
		return false
	}
	return now >= a.firstAbove
}

func (a *aqm) controlLaw(t int64) int64 {
	return t + int64(float64(a.interval)/math.Sqrt(float64(a.count)))
}

// codelDequeue is RFC 8289's dequeue.
func (a *aqm) codelDequeue(now int64, q queued, pq packetQueue) (queued, bool) {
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
	if delta > 1 && now-a.dropNext < 16*a.interval {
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

// Defaults for the queue's AQM.
const (
	defaultQueueMaxWait = 150 * time.Millisecond
	codelTarget         = 5 * time.Millisecond
	codelInterval       = 100 * time.Millisecond
)
