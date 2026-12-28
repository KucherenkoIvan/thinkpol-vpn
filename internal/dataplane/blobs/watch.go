package blobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

// ServerNews is what a server tells: the map it runs, the sealed requests of the machines
// that wait at its places, by place, and its telemetry.
type ServerNews struct {
	MapVersion uint64
	Waiting    map[netmap.NodeID]SealedRequest
	// Records are those the asker hasn't had, oldest first, and Now is the one made for this
	// question; both are package telemetry's, and this one only passes them on.
	Records [][]byte
	Now     []byte
}

// SealedRequest is join's: this package only passes it on.
type SealedRequest = [512]byte

const (
	waitingSize  = len(netmap.NodeID{}) + len(SealedRequest{})
	maxStateSize = 8 + 1 + netmap.MaxPlaces*waitingSize
	maxNewsSize  = maxStateSize + 4 + telemetry.MaxSealedSize + maxRecordsSize

	// questionsPerPeer bounds the questions kept open for one peer; one more ends
	// its oldest, which its asker may have lost long ago (a laptop that slept).
	questionsPerPeer = 2

	// watchWait is the wait after a failed question, up to twice that at random; it
	// doubles up to watchWaitMax.
	watchWait    = 5 * time.Second
	watchWaitMax = 10 * time.Minute

	// nowEvery is how often somebody who looks is told how things are.
	nowEvery = 10 * time.Second
)

// encodeState is without the telemetry.
func (n ServerNews) encodeState() []byte {
	b := append(binary.BigEndian.AppendUint64(nil, n.MapVersion), byte(len(n.Waiting)))
	for _, id := range slices.SortedFunc(maps.Keys(n.Waiting), func(a, b netmap.NodeID) int { return bytes.Compare(a[:], b[:]) }) {
		sealed := n.Waiting[id]
		b = append(append(b, id[:]...), sealed[:]...)
	}
	return b
}

func (n ServerNews) encode() []byte {
	b := appendRecord(n.encodeState(), n.Now)
	for _, r := range n.Records {
		b = appendRecord(b, r)
	}
	return b
}

func decodeNews(b []byte) (ServerNews, error) {
	malformed := fmt.Errorf("%w: news of %d bytes", errProtocol, len(b))
	if len(b) < 9 || int(b[8]) > netmap.MaxPlaces || len(b)-9 < int(b[8])*waitingSize {
		return ServerNews{}, malformed
	}
	n := ServerNews{MapVersion: binary.BigEndian.Uint64(b), Waiting: map[netmap.NodeID]SealedRequest{}}
	waiting, b := b[9:9+int(b[8])*waitingSize], b[9+int(b[8])*waitingSize:]
	for ; len(waiting) > 0; waiting = waiting[waitingSize:] {
		n.Waiting[netmap.NodeID(waiting[:8])] = SealedRequest(waiting[8:waitingSize])
	}
	var ok bool
	if n.Now, b, ok = cutRecord(b); !ok {
		return ServerNews{}, malformed
	}
	for len(b) > 0 {
		var r []byte
		if r, b, ok = cutRecord(b); !ok || len(r) == 0 {
			return ServerNews{}, malformed
		}
		n.Records = append(n.Records, r)
	}
	return n, nil
}

// held is what the asker has once it has n, and had have before.
func (n ServerNews) held(have newsHeld) newsHeld {
	sum := sha256.Sum256(n.encodeState())
	have.state = [16]byte(sum[:])
	if len(n.Records) > 0 {
		have.record = recordID(n.Records[len(n.Records)-1])
	}
	return have
}

// news's channels: one is closed once the news may have changed, or the peers.
func (s *Service) news(have newsHeld) (news ServerNews, planned, waiting, records <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := ServerNews{MapVersion: s.plan.Map.Header().Version, Records: s.records.after(have.record)}
	if s.plan.Waiting != nil {
		n.Waiting, waiting = s.plan.Waiting()
	}
	return n, s.askAgain, waiting, s.records.changed
}

func (s *Service) keepsNews() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plan.KeepsNews
}

// questions are the open ones' connections, by peer, oldest first.
type questions map[string][]net.Conn

func (s *Service) openQuestion(key string, c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	open := append(s.questions[key], c)
	if len(open) > questionsPerPeer {
		_ = open[0].Close()
		open = open[1:]
	}
	s.questions[key] = open
}

func (s *Service) closeQuestion(key string, c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.questions[key] = slices.DeleteFunc(s.questions[key], func(x net.Conn) bool { return x == c })
	if len(s.questions[key]) == 0 {
		delete(s.questions, key)
	}
}

// serveWatch answers once the server's news differs from what the asker has,
// however long that takes: nothing goes over an open question meanwhile. One that asks
// for now is answered at once.
func (s *Service) serveWatch(ctx context.Context, asked *question, now func() []byte) {
	asked.release() // it may stay open for days
	if s.keepsNews() {
		_, _ = asked.conn.Write([]byte{byte(statusBadRequest)})
		return
	}
	c, remote, key, q := asked.conn, asked.remote, asked.peer, decodeWatchRequest(asked.head)
	s.openQuestion(key, c)
	defer s.closeQuestion(key, c)
	quiet(c)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	go func() {
		// The asker says nothing more: this ends when it is gone, or c closed.
		_, _ = c.Read(make([]byte, 1))
		cancel()
	}()
	for {
		news, planned, waiting, records := s.news(q.have)
		if !s.stillPeer(remote, key) {
			abort(c)
			return
		}
		if q.now || news.held(q.have) != q.have {
			if q.now {
				news.Now = now()
			}
			s.send(ctx, c, remote, key, news.encode(), func() { _ = c.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) })
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-planned:
		case <-waiting:
		case <-records:
		}
	}
}

// WatchOwn calls got with this node's own news as WatchServer does with a server's,
// while it runs a map.
func (s *Service) WatchOwn(ctx context.Context, got func(ServerNews)) {
	var have newsHeld
	for ctx.Err() == nil {
		news, planned, waiting, records := s.news(have)
		if held := news.held(have); news.MapVersion > 0 && held != have {
			have = held
			got(news)
		}
		select {
		case <-ctx.Done():
		case <-planned:
		case <-waiting:
		case <-records:
		}
	}
}

// quiet takes the deadline and TCP's keepalives off c: an open question sends
// nothing, so it gives the link under it no rhythm.
func quiet(c net.Conn) {
	_ = c.SetDeadline(time.Time{})
	if k, ok := c.(interface{ SetKeepAlive(on bool) error }); ok {
		_ = k.SetKeepAlive(false)
	}
}

// AskAgain asks every server watched anew: a neighbor's link came up, so the server may
// have restarted, or this node slept, and the open questions may be lost.
func (s *Service) AskAgain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.askAgainLocked()
}

func (s *Service) askAgainLocked() {
	close(s.askAgain)
	s.askAgain = make(chan struct{})
}

// WatchServer calls got with a server's news once it comes and each time it
// changes, until ctx ends. One question is open at a time. It is asked anew after
// an answer, [Service.AskAgain] or a new plan, and after a failure with a growing
// wait. With now it calls got every 10 s, each time with [ServerNews].Now.
func (s *Service) WatchServer(ctx context.Context, server netmap.NodeID, now bool, got func(ServerNews)) {
	var have newsHeld
	wait := time.Duration(0)
	for ctx.Err() == nil {
		s.mu.Lock()
		p, again := s.plan, s.askAgain
		s.mu.Unlock()
		turn, end := context.WithCancel(ctx)
		go func() {
			defer end()
			select {
			case <-again:
			case <-turn.Done():
			}
		}()
		news, err := s.askNews(turn, p, server, watchRequest{have: have, now: now})
		pause := time.Second/2 + rand.N(time.Second) // what comes at once is told at once
		switch {
		case err == nil:
			got(news)
			have, wait = news.held(have), 0
			if now {
				pause = nowEvery
			}
		case turn.Err() != nil:
			wait = 0
		default:
			wait = min(max(2*wait, watchWait), watchWaitMax)
			pause = wait + rand.N(wait)
			s.log.Debug("a server didn't tell its news", "server", server, "again_in", pause, "err", err)
		}
		select {
		case <-turn.Done():
		case <-time.After(pause):
		}
		end()
	}
}

func (s *Service) askNews(ctx context.Context, p Plan, server netmap.NodeID, req watchRequest) (news ServerNews, err error) {
	err = errNoSource
	for _, peer := range p.Peers {
		for _, addr := range peer.Addrs {
			local, ok := sourceFor(p.Local, addr)
			if peer.ID != server || !ok {
				continue
			}
			if news, err = s.askNewsAt(ctx, p.Interface, local, netip.AddrPortFrom(addr, Port), req); err == nil {
				return news, nil
			}
		}
	}
	return ServerNews{}, err
}

func (s *Service) askNewsAt(ctx context.Context, iface string, local netip.Addr, remote netip.AddrPort, asked watchRequest) (ServerNews, error) {
	dctx, cancel := context.WithTimeout(ctx, s.limits.DialTimeout)
	conn, err := s.openConn(dctx, iface, local, remote)
	cancel()
	if err != nil {
		return ServerNews{}, err
	}
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	defer closeConn()
	stop := context.AfterFunc(ctx, closeConn)
	defer stop()
	idle := func() { _ = conn.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) }
	idle()
	req := asked.encode()
	if _, err := conn.Write(req[:]); err != nil {
		return ServerNews{}, err
	}
	quiet(conn)
	st, err := readStatus(conn) // days later, maybe
	switch {
	case err != nil:
		return ServerNews{}, err
	case st == statusBusy:
		return ServerNews{}, errBusy
	case st != statusOK:
		return ServerNews{}, fmt.Errorf("%w: status %d", errProtocol, st)
	}
	idle()
	var size [8]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return ServerNews{}, err
	}
	length := binary.BigEndian.Uint64(size[:])
	if length > uint64(maxNewsSize) {
		return ServerNews{}, fmt.Errorf("%w: news of %d bytes", errProtocol, length)
	}
	var news []byte
	if err := readBlob(conn, length, &news, idle); err != nil {
		return ServerNews{}, err
	}
	n, err := decodeNews(news)
	if err == nil && !asked.now && n.held(asked.have) == asked.have {
		err = fmt.Errorf("%w: the same news again", errProtocol)
	}
	return n, err
}
