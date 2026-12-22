package udp

import (
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Router routes datagrams for a shared listener (docs/design/server-agent.md
// "Server agent: one worker per space"), admitting them exactly as a Listener
// does. The worker's Listener decrypts and filters again; at our packet rates that
// costs nothing worth saving, and filtering here keeps a replay, which anyone with
// a passive tap can send, from costing a space anything.
//
// One Router serves every socket of the transport, across its listeners' reopens,
// so a datagram replayed to another listener is still a replay. A new Router (a
// supervisor restart) has no history, so it refuses whatever was sealed before the
// second it started in; RESIDUAL-RISKS.md RR34 is what that still lets in.
// A Router is safe for concurrent use.
type Router struct {
	t     *Transport
	peers transport.Peers

	admitLadder

	mu      sync.Mutex
	set     *peerSet
	changed <-chan struct{}
	table   *senderHistories
	scratch []byte
}

var _ transport.PacketRouter = (*Router)(nil)

func newRouter(t *Transport, peers transport.Peers) *Router {
	return &Router{t: t, peers: peers, admitLadder: admitLadder{start: startedAt(t)}, table: newSenderHistories(), scratch: make([]byte, 0, maxDatagram)}
}

func (r *Router) RouteDatagram(d []byte) (transport.Identity, transport.Verdict) {
	now := r.t.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refresh(now)
	e, o, v := r.admit(r.scratch[:0], r.set, r.table, d, now)
	switch v {
	case dropUnauthenticated:
		// The tag may have failed under an id that matched: the peer isn't named
		// even then.
		return transport.Identity{}, transport.Unknown
	case dropStaleTimestamp, dropStale:
		return e.link.Peer, transport.Stale
	case dropReplay:
		return e.link.Peer, transport.Replayed
	}
	r.counters.received(o.packets)
	return e.link.Peer, transport.Routed
}

// Counters counts what the router routed as Delivered and Cover.
func (r *Router) Counters() Counters { return r.counters.snapshot() }

func (r *Router) Rejected() []transport.PeerError {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refresh(r.t.now())
	return r.set.problems()
}

// refresh keeps each secret's sender history (a removed one's for as long as its
// datagrams stay fresh), so no table change reopens it to replays.
func (r *Router) refresh(now time.Time) {
	if r.set != nil {
		select {
		case <-r.changed:
		default:
			return
		}
	}
	var links []transport.PeerLink
	links, r.changed = r.peers.Snapshot()
	r.set = indexPeers(links, epochOf(now))
	r.table.follow(r.set, now)
}
