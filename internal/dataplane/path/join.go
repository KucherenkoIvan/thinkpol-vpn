package path

import (
	"bytes"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// askAgainAfter: an ask with no answer for this long is sent again with the
	// link's next frame, an idle link's probe at the latest.
	askAgainAfter = 5 * time.Second
	// askAgainSoon is that over a transport that tells news at once, with a frame of its own
	// and twice as long each time: a far end that is only slow has 4 minutes until maxAsks.
	askAgainSoon = time.Second
	// maxAsks is per connection: the asking end sends one, and one more for each
	// that got lost.
	maxAsks = 8
)

// asking is a link's: askedAt, wait and answered on the asking end, by the link's lmu,
// asks on the other, its reader's alone, and the last one answered, by lmu.
type asking struct {
	askedAt  int64
	wait     time.Duration // from askedAt until it asks again
	answered bool
	asks     int
	ask      []byte
}

func (l *link) dueToAskLocked(now int64) bool {
	a := &l.asking
	if !l.dialed || l.node.opts.Ask == nil || a.answered || l.upSince.Load() == 0 ||
		a.askedAt != 0 && now-a.askedAt < int64(a.wait) {
		return false
	}
	a.askedAt = now
	if l.tellsNewsAtOnce() {
		a.wait = max(2*a.wait, askAgainSoon)
	} else {
		a.wait = askAgainAfter
	}
	return true
}

// nextAskLocked is when the link's timer has it ask again, 0 for not.
func (l *link) nextAskLocked() int64 {
	if a := &l.asking; a.askedAt != 0 && !a.answered && l.tellsNewsAtOnce() {
		return a.askedAt + int64(a.wait)
	}
	return 0
}

func (l *link) tellsNewsAtOnce() bool {
	return l.node.linkSettings.Load().links[l.transport].timing().TellsNewsAtOnce
}

func joinFrame(body []byte) *[]byte {
	b := getBuf()
	f := (*b)[:HeaderSize+len(body)]
	clear(f[:HeaderSize])
	f[0] = kindJoin
	copy(f[HeaderSize:], body)
	*b = f
	return b
}

func (n *Node) handleJoin(l *link, body []byte) {
	if l.dialed {
		if n.opts.Ask == nil {
			return
		}
		l.lmu.Lock()
		l.asking.answered = true
		l.lmu.Unlock()
		n.opts.OnAnswer(body)
		return
	}
	l.asking.asks++
	var answer []byte
	if n.opts.OnAsk != nil && l.asking.asks <= maxAsks {
		answer = n.opts.OnAsk(l.identity(), body)
	}
	if answer == nil {
		l.close("its ask to join was refused", nil)
		return
	}
	l.lmu.Lock()
	l.asking.ask = bytes.Clone(body)
	l.lmu.Unlock()
	l.send(joinFrame(answer))
}

func (l *link) identity() transport.Identity {
	return transport.Identity{Space: l.node.opts.Space, Node: l.nb.id, Place: l.nb.place}
}

// AskLast sends ask on each link and closes it, within decide.CloseGrace. Close
// the node then, or it dials again. Without ask it only tells the far end that the links
// close, over transports that tell news at once: a place's way is free for the node then.
func (n *Node) AskLast(ask []byte) {
	links := slices.DeleteFunc(n.allLinks(), func(l *link) bool { return ask == nil && !l.tellsNewsAtOnce() })
	for _, l := range links {
		if ask != nil {
			l.sendControl(joinFrame(ask))
		}
		l.retire("its last ask")
	}
	for _, l := range links {
		<-l.done
	}
}

// HangUp closes the links of a machine that asks to join, telling the far end,
// which connects again and asks again: its answer has changed. Over a transport that tells
// news at once ([transport.Timing]) the new answer goes ahead of that. It returns once they
// are closed, within decide.CloseGrace.
func (n *Node) HangUp(place NodeID) {
	n.nmu.RLock()
	nb := n.places[place]
	n.nmu.RUnlock()
	if nb == nil {
		return
	}
	links := nb.all()
	for _, l := range links {
		l.lmu.Lock()
		ask := l.asking.ask
		l.lmu.Unlock()
		if ask != nil && l.tellsNewsAtOnce() {
			if answer := n.opts.OnAsk(l.identity(), ask); answer != nil {
				l.sendControl(joinFrame(answer))
			}
		}
		l.retire("the answer to its ask changed")
	}
	for _, l := range links {
		<-l.done
	}
}
