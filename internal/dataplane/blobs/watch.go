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
)

// ServerNews is what a server tells: the map it runs, and the sealed requests of
// the machines that wait at its places, by place.
type ServerNews struct {
	MapVersion uint64
	Waiting    map[netmap.NodeID]SealedRequest
}

// SealedRequest is join's: this package only passes it on.
type SealedRequest = [512]byte

const (
	waitingSize = len(netmap.NodeID{}) + len(SealedRequest{})
	maxNewsSize = 8 + netmap.MaxPlaces*waitingSize

	// questionsPerPeer bounds the questions kept open for one peer; one more ends
	// its oldest, which its asker may have lost long ago (a laptop that slept).
	questionsPerPeer = 2

	// watchWait is the wait after a failed question, up to twice that at random; it
	// doubles up to watchWaitMax.
	watchWait    = 5 * time.Second
	watchWaitMax = 10 * time.Minute
)

func (n ServerNews) encode() []byte {
	b := binary.BigEndian.AppendUint64(nil, n.MapVersion)
	for _, id := range slices.SortedFunc(maps.Keys(n.Waiting), func(a, b netmap.NodeID) int { return bytes.Compare(a[:], b[:]) }) {
		sealed := n.Waiting[id]
		b = append(append(b, id[:]...), sealed[:]...)
	}
	return b
}

func decodeNews(b []byte) (ServerNews, error) {
	if len(b) < 8 || (len(b)-8)%waitingSize != 0 {
		return ServerNews{}, fmt.Errorf("%w: news of %d bytes", errProtocol, len(b))
	}
	n := ServerNews{MapVersion: binary.BigEndian.Uint64(b), Waiting: map[netmap.NodeID]SealedRequest{}}
	for b = b[8:]; len(b) > 0; b = b[waitingSize:] {
		n.Waiting[netmap.NodeID(b[:8])] = SealedRequest(b[8:waitingSize])
	}
	return n, nil
}

// news's channels: one is closed once the news may have changed, or the peers.
func (s *Service) news() (news []byte, planned, waiting <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := ServerNews{MapVersion: s.plan.Map.Header().Version}
	if s.plan.Waiting != nil {
		n.Waiting, waiting = s.plan.Waiting()
	}
	return n.encode(), s.askAgain, waiting
}

func (s *Service) keepsMap() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plan.KeepsMap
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
// however long that takes: nothing goes over an open question meanwhile.
func (s *Service) serveWatch(ctx context.Context, asked *question) {
	asked.release() // it may stay open for days
	if s.keepsMap() {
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
		news, planned, waiting := s.news()
		if !s.stillPeer(remote, key) {
			abort(c)
			return
		}
		if sha256.Sum256(news) != q.have {
			s.send(ctx, c, remote, key, news, func() { _ = c.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) })
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-planned:
		case <-waiting:
		}
	}
}

// WatchOwn calls got with this node's own news as WatchServer does with a server's,
// while it runs a map.
func (s *Service) WatchOwn(ctx context.Context, got func(ServerNews)) {
	var have []byte
	for ctx.Err() == nil {
		news, planned, waiting := s.news()
		if n, err := decodeNews(news); err == nil && n.MapVersion > 0 && !bytes.Equal(news, have) {
			have = news
			got(n)
		}
		select {
		case <-ctx.Done():
		case <-planned:
		case <-waiting:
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
// wait.
func (s *Service) WatchServer(ctx context.Context, server netmap.NodeID, got func(ServerNews)) {
	var have [sha256.Size]byte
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
		var n ServerNews
		news, err := s.askNews(turn, p, server, have)
		if err == nil {
			n, err = decodeNews(news)
		}
		pause := time.Second/2 + rand.N(time.Second) // what comes at once is told at once
		switch {
		case err == nil:
			got(n)
			have, wait = sha256.Sum256(news), 0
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

func (s *Service) askNews(ctx context.Context, p Plan, server netmap.NodeID, have [sha256.Size]byte) (news []byte, err error) {
	err = errNoSource
	for _, peer := range p.Peers {
		for _, addr := range peer.Addrs {
			local, ok := sourceFor(p.Local, addr)
			if peer.ID != server || !ok {
				continue
			}
			if news, err = s.askNewsAt(ctx, p.Interface, local, netip.AddrPortFrom(addr, Port), have); err == nil {
				return news, nil
			}
		}
	}
	return nil, err
}

func (s *Service) askNewsAt(ctx context.Context, iface string, local netip.Addr, remote netip.AddrPort, have [sha256.Size]byte) ([]byte, error) {
	dctx, cancel := context.WithTimeout(ctx, s.limits.DialTimeout)
	conn, err := s.openConn(dctx, iface, local, remote)
	cancel()
	if err != nil {
		return nil, err
	}
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	defer closeConn()
	stop := context.AfterFunc(ctx, closeConn)
	defer stop()
	idle := func() { _ = conn.SetDeadline(time.Now().Add(s.limits.IdleTimeout)) }
	idle()
	req := watchRequest{have: have}.encode()
	if _, err := conn.Write(req[:]); err != nil {
		return nil, err
	}
	quiet(conn)
	st, err := readStatus(conn) // days later, maybe
	switch {
	case err != nil:
		return nil, err
	case st == statusBusy:
		return nil, errBusy
	case st != statusOK:
		return nil, fmt.Errorf("%w: status %d", errProtocol, st)
	}
	idle()
	var size [8]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint64(size[:])
	if n > uint64(maxNewsSize) {
		return nil, fmt.Errorf("%w: news of %d bytes", errProtocol, n)
	}
	var news []byte
	if err := readBlob(conn, n, &news, idle); err != nil {
		return nil, err
	}
	if sha256.Sum256(news) == have {
		return nil, fmt.Errorf("%w: the same news again", errProtocol)
	}
	return news, nil
}
