package path

import (
	"context"
	"sync"
	"time"
)

// A refresh: doc.go has the rules.
const (
	refreshWithin = 10 * time.Second
	// refreshRest is how long after a refresh another one sends nothing.
	refreshRest = 2 * time.Second
)

// refreshing is a node's.
type refreshing struct {
	refreshMu sync.Mutex
	known     chan struct{} // the latest refresh's
	knownAt   int64         // 0: it is under way
}

// Refresh asks how every link is now: one that is up sends a probe, any other that this
// node dials is dialed. The channel is closed once each has answered or failed, after 10 s
// at the latest. One that is under way, or was until just now, stands for the next.
func (n *Node) Refresh() <-chan struct{} {
	n.refreshMu.Lock()
	defer n.refreshMu.Unlock()
	if n.known != nil && (n.knownAt == 0 || n.sinceStart()-n.knownAt < int64(refreshRest)) {
		return n.known
	}
	known := make(chan struct{})
	n.known, n.knownAt = known, 0
	if !n.spawn(func() {
		n.refresh()
		n.refreshMu.Lock()
		defer n.refreshMu.Unlock()
		n.knownAt = n.sinceStart()
		close(known)
	}) {
		close(known)
	}
	return known
}

func (n *Node) refresh() {
	ctx, cancel := context.WithTimeout(n.ctx, refreshWithin)
	defer cancel()
	var known []<-chan struct{}
	for _, l := range n.allLinks() {
		if l.up() && !l.nb.place {
			known = append(known, l.measure())
		}
	}
	// A dial that asks the far end through the tunnel needs a server's link for it.
	for _, viaTunnel := range []bool{false, true} {
		var dialed []<-chan struct{}
		for _, d := range *n.loops.Load() {
			if d.viaTunnel == viaTunnel {
				dialed = append(dialed, d.dialNow())
			}
		}
		await(ctx, dialed)
	}
	await(ctx, known)
}

func await(ctx context.Context, all []<-chan struct{}) {
	for _, one := range all {
		select {
		case <-one:
		case <-ctx.Done():
			return
		}
	}
}

// measure sends a probe, unless the link is in doubt and has sent one. It is a frame like
// any other: only no answer to it puts the link in doubt. The channel is closed with the
// next reply, or with the link.
func (l *link) measure() <-chan struct{} {
	l.lmu.Lock()
	if l.measured == nil {
		l.measured = make(chan struct{})
	}
	measured, probe := l.measured, !l.lv.Doubted()
	if l.closed() {
		l.measuredLocked()
		probe = false
	}
	l.lmu.Unlock()
	if probe {
		l.probe(l.node.now())
	}
	return measured
}

func (l *link) measuredLocked() {
	if l.measured != nil {
		close(l.measured)
		l.measured = nil
	}
}

// hurrying is a dial loop's.
type hurrying struct {
	hurryMu sync.Mutex
	hurry   chan struct{} // dial without the wait; only while tried is there
	tried   chan struct{} // closed once a dial has ended, or the loop
}

// dialNow has the loop dial at once if it has no link, or wakes it. The dial that is under
// way will do. The channel is closed once that has ended.
func (d *dialLoop) dialNow() <-chan struct{} {
	d.hurryMu.Lock()
	defer d.hurryMu.Unlock()
	if d.tried == nil {
		d.tried = make(chan struct{})
	}
	tried := d.tried
	if d.ctx.Err() != nil || !d.node.network.Load().online || d.node.LinkUp(d.id) {
		d.nb.settle() // a link that is just coming up may not have
		d.triedLocked()
		return tried
	}
	if d.suspends {
		d.traffic.Store(d.node.sinceStart())
		signal(d.wake)
	}
	signal(d.hurry)
	return tried
}

func (d *dialLoop) dialEnded() {
	d.hurryMu.Lock()
	defer d.hurryMu.Unlock()
	d.triedLocked()
}

func (d *dialLoop) triedLocked() {
	if d.tried != nil {
		close(d.tried)
		d.tried = nil
	}
	select {
	case <-d.hurry:
	default:
	}
}
