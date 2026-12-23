package path

import (
	"crypto/rand"
	"encoding/binary"
	"slices"
	"time"
)

const (
	// Every working hop is measured measureRounds times about measureEvery apart,
	// and its shortest trip counts: one lost or slow answer decides nothing.
	measureRounds = 5
	measureEvery  = 400 * time.Millisecond
	// The fastest hop goes first if its trip is shorter than the first one's by a
	// fifth and by fasterBy.
	fasterBy = 20 * time.Millisecond
)

// measuring finds the fastest first hop to a peer. Under hopChoice.mu.
type measuring struct {
	on     bool   // Peer.Fastest
	best   NodeID // first in the list, whatever the map's order
	began  int64
	next   int64
	rounds int              // sent
	token  uint64           // a probe's is this plus the time since began
	trips  map[NodeID]int64 // the shortest through each hop; nil: not measuring
}

// measure begins once a link to a hop has come up since it last did: after
// connecting, and after the network changed, which every link has to be dialed
// again for. Only traffic calls it, right after choose filled ps.cands.
func (ps *peerState) measure(n *Node, now int64) {
	m := &ps.measuring
	if !m.on || now < m.next {
		return
	}
	m.next = now + int64(jitter(measureEvery))
	if m.trips == nil {
		working, newest := 0, int64(0)
		for _, c := range ps.cands {
			if c.works() {
				working, newest = working+1, max(newest, now-int64(c.upFor))
			}
		}
		if working < 2 || newest <= m.began {
			return
		}
		var b [8]byte
		_, _ = rand.Read(b[:])
		m.token, m.began, m.rounds, m.trips = binary.BigEndian.Uint64(b[:]), now, 0, make(map[NodeID]int64)
	}
	if m.rounds == measureRounds {
		ps.judge(n, now)
		m.trips = nil
		return
	}
	m.rounds++
	for _, c := range ps.cands {
		if l := n.upLink(c.hop); l != nil && c.works() {
			l.send(pathProbe(header{hopLimit: n.opts.HopLimit, dst: ps.to, src: n.id}, m.token+uint64(now-m.began), c.hop)) //nolint:gosec // now is later
		}
	}
}

func (ps *peerState) judge(n *Node, now int64) {
	var first, best NodeID
	var limit int64
	settled := false
	for _, c := range ps.cands {
		trip, ok := ps.trips[c.hop]
		settled = settled || c.hop == ps.current && c.upFor >= n.opts.HoldDown
		switch {
		case !c.works():
		case first == NodeID{}:
			if !ok {
				return // nothing to compare with: if it broke, failover sees to it
			}
			first, best, limit = c.hop, c.hop, trip-max(trip/5, int64(fasterBy))
		case ok && trip < limit:
			best, limit = c.hop, trip
		}
	}
	// Back to the first is failover's, after the hold-down, unless the links have
	// just come up and another was sooner.
	prev := ps.current
	if best == first && (best == prev || settled) {
		return
	}
	ps.best = best
	ps.setHops(withFirst(*ps.hops.Load(), best))
	ps.use(n, best, now)
	n.opts.Log.Info("a faster first hop", "peer", ps.to, "hop", best, "round_trip", time.Duration(ps.trips[best]),
		"instead_of", prev, "its_round_trip", time.Duration(ps.trips[prev]))
}

func (ps *peerState) measured(token uint64, via NodeID, now int64) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	m := &ps.measuring
	sent := int64(token - m.token) //nolint:gosec // another measurement's token gives nonsense, refused below
	trip := now - m.began - sent
	if m.trips == nil || sent < 0 || trip < 0 {
		return
	}
	if t, ok := m.trips[via]; !ok || trip < t {
		m.trips[via] = trip
	}
}

// withFirst puts hop first, if it is one of hops.
func withFirst(hops []NodeID, hop NodeID) []NodeID {
	i := slices.Index(hops, hop)
	if i <= 0 {
		return hops
	}
	return slices.Insert(slices.Delete(slices.Clone(hops), i, i+1), 0, hop)
}
