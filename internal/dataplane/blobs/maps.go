package blobs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// maxMapsIn is how many peers may be handing a map over at once, each one map:
// one that offers rubbish leaves room for another, and both together are held in
// memory.
const maxMapsIn = 2

const (
	// mapWait is the longest a device waits before it first asks a peer. Within HandWithin
	// it leaves time for the answer, and for a packet lost on the way.
	mapWait = time.Second
	// mapRetry is the least it waits before it asks again: a peer that is there tells its
	// version more often.
	mapRetry = 15 * time.Second
	// HandWithin bounds HandToLeftOut.
	HandWithin = 3 * time.Second
)

// mapState is guarded by the service's mu. Versions in this file and in what nodes
// tell each other about maps are [netmap.Header.Order]: the key epoch counts first.
type mapState struct {
	take func(envelope []byte) error

	// The plan's map.
	version  uint64
	envelope []byte
	// have is the newest version taken, version until then: one that take
	// failed on isn't asked for again.
	have uint64
	// peers are those of the plan that don't sleep, on a node that asks (a member's).
	peers map[netmap.NodeID]*mapPeer
	// behind: a peer told an older version since the plan's map came.
	behind bool
	// in are the peers handing a map over.
	in map[string]bool
	// leftOut are HandToLeftOut's peers: each one's is closed once it has the map handed, which
	// is the plan's only a moment later.
	leftOut map[string]chan struct{}
	handed  []byte
}

type mapPeer struct {
	told uint64        // the version its latest probe or reply carried
	at   time.Time     // when to ask it (zero: no need)
	wait time.Duration // before the latest question; doubles
	// gone: the latest question failed, and it told nothing since the one before.
	gone bool
}

func (s *Service) updateMapLocked() {
	m, p := &s.maps, s.plan
	version := p.Map.Header().Order()
	replaced := m.version != 0 && version > m.version
	if version != m.version {
		m.version, m.have, m.envelope, m.behind = version, version, p.Map.Bytes(), false
	}
	previous := m.peers
	m.peers = map[netmap.NodeID]*mapPeer{}
	if _, server := s.answer[requestMagic]; server || version == 0 || m.take == nil {
		return
	}
	for _, peer := range p.Peers {
		if peer.Sleeps {
			continue
		}
		mp := previous[peer.ID]
		if mp == nil {
			mp = &mapPeer{}
		}
		if replaced {
			mp.at, mp.wait = time.Time{}, 0
		}
		m.peers[peer.ID] = mp
	}
	if replaced {
		s.offerAllLocked()
	}
}

// offerAllLocked makes the node offer its map to every peer that hasn't told
// that it has it: servers it has no link to, which tell it nothing, are among
// them.
func (s *Service) offerAllLocked() {
	s.maps.behind = true
	for _, mp := range s.maps.peers {
		if mp.told != s.maps.version {
			s.askLaterLocked(mp)
		}
	}
}

func (s *Service) askLaterLocked(mp *mapPeer) {
	if mp.at.IsZero() {
		if mp.wait == 0 {
			mp.wait = mapWait/5 + rand.N(mapWait*4/5)
		} else {
			mp.wait = max(2*mp.wait, mapRetry)
		}
		mp.at = time.Now().Add(mp.wait)
	}
}

// MapVersionHeard takes a neighbor's word for the version it runs. It is a hint:
// a wrong one costs a question, and each question to a peer waits twice as long
// as the one before, until the node's own map changes or the peer was gone.
func (s *Service) MapVersionHeard(from netmap.NodeID, version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := &s.maps
	mp := m.peers[from]
	if version == 0 || mp != nil && version == mp.told {
		return
	}
	if mp != nil {
		mp.told = version
		if mp.gone {
			mp.at, mp.wait, mp.gone = time.Time{}, 0, false
		}
	}
	switch {
	case version > m.have && mp != nil:
		s.askLaterLocked(mp)
	case version > m.have:
		// One that sleeps, or is no peer but on the way to others, hands
		// nothing over; the other peers may have the map.
		for _, mp := range m.peers {
			s.askLaterLocked(mp)
		}
	case version < m.version && !m.behind:
		// So the map is new to the space: the node took it while it was
		// down.
		s.offerAllLocked()
	case mp == nil:
		return
	case version < m.version:
		s.askLaterLocked(mp)
	default:
		if !mp.at.IsZero() && mp.wait < mapRetry {
			mp.wait = 0 // never asked, so the next question is the first
		}
		mp.at = time.Time{}
	}
	signal(s.wakeMaps)
}

// mapLoop asks one peer at a time.
func (s *Service) mapLoop(ctx context.Context) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		peer, next := s.nextToAsk()
		var linked <-chan struct{}
		if peer != nil {
			if linked = s.unlinked(); linked == nil {
				s.askAboutMap(ctx, *peer)
				continue
			}
		}
		if next.IsZero() || linked != nil {
			timer.Stop()
		} else {
			timer.Reset(time.Until(next))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wakeMaps:
		case <-linked:
		case <-timer.C:
		}
	}
}

// nextToAsk returns a peer due a question, one that told a version first (it is
// there), or else when the next is due.
func (s *Service) nextToAsk() (due *Peer, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var dueTold bool
	for _, peer := range s.plan.Peers {
		mp := s.maps.peers[peer.ID]
		if mp == nil || mp.at.IsZero() {
			continue
		}
		// While a map taken waits for the node to run it, only a newer
		// one is worth a question.
		if s.maps.have > s.maps.version && mp.told <= s.maps.have {
			mp.at = time.Time{}
			continue
		}
		if mp.at.After(now) {
			if next.IsZero() || mp.at.Before(next) {
				next = mp.at
			}
			continue
		}
		if due == nil || mp.told != 0 && !dueTold {
			due, dueTold = &peer, mp.told != 0
		}
	}
	return due, next
}

func (s *Service) askAboutMap(ctx context.Context, peer Peer) {
	s.mu.Lock()
	p, m := s.plan, &s.maps
	mp, envelope := m.peers[peer.ID], m.envelope
	q := mapRequest{have: m.have, version: m.version, size: uint64(len(m.envelope))}
	if mp == nil {
		s.mu.Unlock()
		return
	}
	mp.at = time.Time{} // before asking: a new map meanwhile sets it anew
	s.mu.Unlock()
	err := s.askPeer(ctx, p, peer, q, envelope)
	s.mu.Lock()
	defer s.mu.Unlock()
	// One that told another version is asked until it tells this one: it may
	// have lost the map it took.
	if err != nil || mp.told != 0 && mp.told != m.version {
		s.askLaterLocked(mp)
	}
	if err != nil {
		mp.gone, mp.told = mp.told == 0, 0
		s.log.Debug("map not exchanged with a peer", "peer", peer.ID, "again_in", mp.wait, "err", err)
	}
}

func (s *Service) askPeer(ctx context.Context, p Plan, peer Peer, q mapRequest, envelope []byte) error {
	for _, addr := range peer.Addrs {
		if local, ok := sourceFor(p.Local, addr); ok {
			return s.ask(ctx, p.Interface, local, netip.AddrPortFrom(addr, Port), q.encode(), netmap.MaxEnvelopeSize,
				func(ctx context.Context, conn net.Conn, idle func()) error {
					return s.tradeMaps(ctx, conn, addr, peer.ID.String(), envelope, idle)
				})
		}
	}
	return errNoSource
}

// HandToLeftOut hands m, newer than the plan's map, to those peers of the plan that m leaves out:
// once m is applied, nothing reaches them any more. It returns when each has it, and after
// HandWithin at the latest. The plan has m from then on, its peers still those of the map
// before. tell has a peer hear m's version: one that doesn't listen has to ask for m.
func (s *Service) HandToLeftOut(ctx context.Context, m *netmap.Map, to []netmap.NodeID, tell func(netmap.NodeID)) {
	s.mu.Lock()
	p := s.plan
	peers := slices.DeleteFunc(slices.Clone(p.Peers), func(peer Peer) bool { return !slices.Contains(to, peer.ID) })
	if len(peers) == 0 || p.Map == nil || m.Header().Order() <= p.Map.Header().Order() {
		s.mu.Unlock()
		return
	}
	s.maps.leftOut, s.maps.handed = map[string]chan struct{}{}, m.Bytes()
	var all []chan struct{}
	for _, peer := range peers {
		has := make(chan struct{})
		s.maps.leftOut[peer.ID.String()], all = has, append(all, has)
	}
	s.mu.Unlock()
	p.Map, p.Skipped = m, nil // those are logged already
	s.Update(p)

	ctx, cancel := context.WithTimeout(ctx, HandWithin)
	defer cancel()
	q := mapRequest{have: m.Header().Order(), version: m.Header().Order(), size: uint64(len(m.Bytes()))}
	for _, peer := range peers {
		tell(peer.ID)
		if !peer.Sleeps {
			go func() { _ = s.askPeer(ctx, p, peer, q, m.Bytes()) }() // one that can't be asked may ask
		}
	}
	for _, has := range all {
		select {
		case <-has:
		case <-ctx.Done():
			s.log.Info("a neighbor whose link the new map ends may not know that map", "within", HandWithin)
			return
		}
	}
}

// hasMap: the peer and this node have exchanged envelope, or agreed on it. The exchange of
// an older map may end only now.
func (s *Service) hasMap(key string, envelope []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if has := s.maps.leftOut[key]; has != nil && bytes.Equal(envelope, s.maps.handed) {
		close(has)
		delete(s.maps.leftOut, key)
	}
}

func (s *Service) tradeMaps(ctx context.Context, conn net.Conn, addr netip.Addr, key string, envelope []byte, idle func()) error {
	st, err := readStatus(conn)
	if err == nil && st == statusSend {
		if !s.sendBytes(ctx, conn, addr, key, envelope, idle) {
			return io.ErrUnexpectedEOF
		}
		if st, err = readStatus(conn); err == nil && st == statusSame {
			s.log.Info("map handed to a peer", "peer", key)
		}
	}
	switch {
	case err != nil:
		return err
	case st == statusBusy:
		return errBusy
	case st == statusSame:
		s.hasMap(key, envelope)
		return nil
	case st != statusOK:
		return nil
	}
	got, err := readEnvelope(conn, idle)
	if err != nil {
		return err
	}
	// The far end may wait for this (serveMap), and this map may end the link.
	_ = conn.Close()
	s.takeMap(got, key)
	return nil
}

// readEnvelope reads what follows statusOK.
func readEnvelope(conn net.Conn, idle func()) ([]byte, error) {
	var n [8]byte
	if _, err := io.ReadFull(conn, n[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint64(n[:])
	if size > netmap.MaxEnvelopeSize {
		return nil, fmt.Errorf("%w: a map of %d bytes", errProtocol, size)
	}
	var got []byte
	err := readBlob(conn, size, &got, idle)
	return got, err
}

// FirstMap asks peer for its map, for a node that has none yet: the caller checks
// what it returns. It needs no plan, and the service needn't run.
func (s *Service) FirstMap(ctx context.Context, iface string, local []netip.Addr, peer Peer) (envelope []byte, err error) {
	err = errNoSource
	for _, addr := range peer.Addrs {
		from, ok := sourceFor(local, addr)
		if !ok {
			continue
		}
		err = s.ask(ctx, iface, from, netip.AddrPortFrom(addr, Port), mapRequest{}.encode(), netmap.MaxEnvelopeSize,
			func(_ context.Context, conn net.Conn, idle func()) error {
				switch st, err := readStatus(conn); {
				case err != nil:
					return err
				case st == statusBusy:
					return errBusy
				case st != statusOK:
					return fmt.Errorf("%w: status %d", errProtocol, st)
				}
				envelope, err = readEnvelope(conn, idle)
				return err
			})
		if err == nil {
			return envelope, nil
		}
	}
	return nil, err
}

func readStatus(conn net.Conn) (status, error) {
	var b [1]byte
	_, err := io.ReadFull(conn, b[:])
	return status(b[0]), err
}

func (s *Service) takeMap(envelope []byte, from string) bool {
	m, err := s.snapshot().Map.Next(envelope)
	if errors.Is(err, netmap.ErrNotNewer) {
		return false // another peer's came first
	}
	if err != nil {
		s.count(func(st *Status) { st.Rejected++ })
		s.log.Warn("map refused: a peer sent something else than a newer map of the space", "peer", from, "err", err)
		return false
	}
	version := m.Header().Order()
	s.mu.Lock()
	news := version > s.maps.have
	if news {
		s.maps.have = version
	}
	s.mu.Unlock()
	if !news {
		return true
	}
	if err := s.maps.take(envelope); err != nil {
		s.log.Error("a newer map from a peer wasn't taken: this node keeps its map", "version", version, "peer", from, "err", err)
	}
	return true
}

func (s *Service) serveMap(ctx context.Context, asked *question) {
	c, remote, key, q := asked.conn, asked.remote, asked.peer, decodeMapRequest(asked.head)
	ctx, cancel := context.WithTimeout(ctx, s.limits.transferTimeout(netmap.MaxEnvelopeSize, s.limits.MinRate))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	idle := func() { _ = c.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) }

	answer, envelope := s.answerMap(key, q)
	switch answer {
	case statusOK:
		if s.send(ctx, c, remote, key, envelope, idle) {
			s.log.Info("map handed to a peer", "peer", key)
			// Sent isn't arrived: the peer closes once it has all of it.
			if _, err := c.Read(make([]byte, 1)); errors.Is(err, io.EOF) {
				s.hasMap(key, envelope)
			}
		}
		return
	case statusSame:
		s.hasMap(key, envelope)
	case statusSend:
		defer s.releaseMap(key)
		if _, err := c.Write([]byte{byte(statusSend)}); err != nil {
			return
		}
		var got []byte
		if err := readBlob(c, q.size, &got, idle); err != nil || !s.stillPeer(remote, key) {
			return
		}
		if answer = statusSame; !s.takeMap(got, key) {
			answer = statusBadRequest
		}
	}
	_, _ = c.Write([]byte{byte(answer)})
}

// answerMap with statusSend takes one of the maxMapsIn places, which
// releaseMap gives back.
func (s *Service) answerMap(key string, q mapRequest) (status, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := &s.maps
	switch {
	case s.plan.KeepsMap:
		return statusBadRequest, nil
	case m.version > q.have:
		return statusOK, m.envelope
	case q.version <= m.have || m.version == 0 || m.take == nil:
		return statusSame, m.envelope
	case q.size > netmap.MaxEnvelopeSize:
		return statusBadRequest, nil
	case m.in[key] || len(m.in) >= maxMapsIn:
		return statusBusy, nil
	}
	if m.in == nil {
		m.in = map[string]bool{}
	}
	m.in[key] = true
	return statusSend, nil
}

func (s *Service) releaseMap(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.maps.in, key)
}
