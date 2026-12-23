package supervisor

import (
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

const (
	// replyWindow is how long a link's remote end stays a destination for the
	// worker's replies. An active link never loses it: WireGuard sends at least
	// every 2 minutes on a live session, and the path layer probes each link
	// every 2 s. NAT mappings expire on a similar scale.
	replyWindow = 2 * time.Minute
	// replyPeersPerLink bounds the remote ends one link keeps; a new one
	// evicts that link's oldest, never another link's.
	replyPeersPerLink = 8
	replySweep        = 10 * time.Second
)

// route is one space's way to its current worker, across the worker's restarts.
type route struct {
	space    transport.SpaceID
	end      atomic.Pointer[workerSockets] // nil while no worker runs
	counters counters
	peers    replyPeers
}

// replyPeers are the remote ends the space's worker may answer.
type replyPeers struct {
	mu      sync.Mutex
	links   map[transport.NodeID]*linkRemotes
	remotes map[replyKey]*remote
	swept   time.Time
}

func newReplyPeers() replyPeers {
	return replyPeers{links: map[transport.NodeID]*linkRemotes{}, remotes: map[replyKey]*remote{}}
}

// replyKey is a remote end as the worker names it: unmapped and without a zone,
// since the IPC header carries neither.
type replyKey struct {
	listener uint32
	addr     netip.AddrPort
}

func keyOf(listener uint32, a netip.AddrPort) replyKey {
	return replyKey{listener, netip.AddrPortFrom(a.Addr().Unmap().WithZone(""), a.Port())}
}

type remote struct {
	holders int // links holding it
	at      time.Time
	to      netip.AddrPort // as received, zone included: where replies go
}

type linkRemotes struct {
	n       int
	entries [replyPeersPerLink]struct {
		key replyKey
		at  time.Time
	}
}

// remember makes the source of a link's live datagram a destination for replies.
func (p *replyPeers) remember(node transport.NodeID, key replyKey, to netip.AddrPort, now time.Time) (evicted bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sweep(now)
	lr := p.links[node]
	if lr == nil {
		lr = &linkRemotes{}
		p.links[node] = lr
	}
	if rm := p.remotes[key]; rm != nil {
		for i := range lr.n {
			if lr.entries[i].key == key {
				lr.entries[i].at = now
				rm.at, rm.to = now, to
				return false
			}
		}
	}
	if lr.n == replyPeersPerLink {
		oldest := 0
		for i := 1; i < lr.n; i++ {
			if lr.entries[i].at.Before(lr.entries[oldest].at) {
				oldest = i
			}
		}
		p.release(lr.entries[oldest].key)
		lr.n--
		lr.entries[oldest] = lr.entries[lr.n]
		evicted = true
	}
	lr.entries[lr.n].key, lr.entries[lr.n].at = key, now
	lr.n++
	rm := p.remotes[key]
	if rm == nil {
		rm = &remote{}
		p.remotes[key] = rm
	}
	rm.holders++
	rm.at, rm.to = now, to
	return evicted
}

// release needs p.mu held.
func (p *replyPeers) release(key replyKey) {
	if rm := p.remotes[key]; rm != nil {
		if rm.holders--; rm.holders <= 0 {
			delete(p.remotes, key)
		}
	}
}

// sweep needs p.mu held.
func (p *replyPeers) sweep(now time.Time) {
	if now.Sub(p.swept) < replySweep {
		return
	}
	p.swept = now
	for node, lr := range p.links {
		for i := 0; i < lr.n; {
			if now.Sub(lr.entries[i].at) <= replyWindow {
				i++
				continue
			}
			p.release(lr.entries[i].key)
			lr.n--
			lr.entries[i] = lr.entries[lr.n]
		}
		if lr.n == 0 {
			delete(p.links, node)
		}
	}
}

func (p *replyPeers) replyTo(key replyKey, now time.Time) (netip.AddrPort, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rm := p.remotes[key]
	if rm == nil || now.Sub(rm.at) > replyWindow {
		return netip.AddrPort{}, false
	}
	return rm.to, true
}

// reply sends out datagrams a space's worker wrote to one remote end. It must be one
// that an authenticated, fresh, non-replayed datagram of the space came from, through
// that listener, within replyWindow: a worker can't use the node's public address to
// reach anyone else, whatever egress its space has.
func (s *shared) reply(space transport.SpaceID, h ipc.DatagramHeader, ds [][]byte) {
	r := (*s.routes.Load())[space]
	if r == nil {
		return
	}
	pl := (*s.byID.Load())[h.Listener]
	if pl == nil || pl.udp == nil {
		r.counters.repliesNoListener.Add(uint64(len(ds)))
		return
	}
	to, ok := r.peers.replyTo(keyOf(h.Listener, h.Remote), s.now())
	if !ok {
		r.counters.repliesNotAllowed.Add(uint64(len(ds)))
		return
	}
	if s.fair != nil {
		ds = slices.DeleteFunc(ds, func(d []byte) bool {
			over := !s.fair.Allow(space, len(d))
			if over {
				r.counters.repliesOverShare.Add(1)
			}
			return over
		})
	}
	if len(ds) == 0 {
		return
	}
	if err := pl.udp.WriteBatch(ds, net.UDPAddrFromAddrPort(to)); err != nil {
		r.counters.replyErrors.Add(1)
		ds = ds[:len(ds)-1]
	}
	size := 0
	for _, d := range ds {
		size += len(d)
	}
	r.counters.replies.Add(uint64(len(ds)))
	r.counters.replyBytes.Add(uint64(size))
	if s.fair != nil {
		s.fair.Charge(space, size)
	}
}
