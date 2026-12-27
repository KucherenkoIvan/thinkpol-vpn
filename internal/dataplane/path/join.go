package path

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// askAgainAfter: an ask with no answer for this long is sent again with the
	// link's next frame, an idle link's probe at the latest.
	askAgainAfter = 5 * time.Second
	// maxAsks is per connection: the asking end sends one, and one more for each
	// that got lost.
	maxAsks = 8
)

// asking is a link's: askedAt and answered on the asking end, by the link's lmu,
// asks on the other, its reader's alone.
type asking struct {
	askedAt  int64
	answered bool
	asks     int
}

func (l *link) dueToAskLocked(now int64) bool {
	a := &l.asking
	if !l.dialed || l.node.opts.Ask == nil || a.answered || l.upSince.Load() == 0 ||
		a.askedAt != 0 && now-a.askedAt < int64(askAgainAfter) {
		return false
	}
	a.askedAt = now
	return true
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
	l.send(joinFrame(answer))
}

func (l *link) identity() transport.Identity {
	return transport.Identity{Space: l.node.opts.Space, Node: l.nb.id, Place: l.nb.place}
}

// HangUp closes the links of a machine that asks to join, telling the far end,
// which connects again and asks again: its answer has changed. It returns once
// they are closed, within decide.CloseGrace.
func (n *Node) HangUp(place NodeID) {
	n.nmu.RLock()
	nb := n.places[place]
	n.nmu.RUnlock()
	if nb == nil {
		return
	}
	links := nb.all()
	for _, l := range links {
		l.retire("the answer to its ask changed")
	}
	for _, l := range links {
		<-l.done
	}
}
