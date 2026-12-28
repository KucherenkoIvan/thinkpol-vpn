package meeting

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const (
	// Between two connections of a third of the listening, doubled until one lasted.
	minPause = 2 * time.Second
	maxPause = 5 * time.Minute
	lasted   = time.Minute
)

// Plan is where to meet whom.
type Plan struct {
	Boards []Board // both ends have the same, in one order
	Peers  []Peer
}

type Peer struct {
	ID netmap.NodeID
	// Place is whether it is a machine that asks to join at a place of that id.
	Place     bool
	Key       netmap.WireGuardKey
	Addresses []netip.Addr
}

func (p Plan) at(a netip.Addr) (Peer, bool) {
	i := slices.IndexFunc(p.Peers, func(p Peer) bool { return slices.Contains(p.Addresses, a) })
	if i < 0 {
		return Peer{}, false
	}
	return p.Peers[i], true
}

// Meeting is a p2p.Courier. A process has one: it knows which requests it took.
type Meeting struct {
	own    netmap.WireGuardPrivateKey
	plan   func() Plan
	answer func(ctx context.Context, from Peer, r p2p.Request) (p2p.Answer, error)
	log    *slog.Logger

	start  transport.StartRule
	mu     sync.Mutex
	latest map[netmap.WireGuardKey]time.Time // the time of the last request taken
}

// New's plan is for Ask, and answer for Listen.
func New(own netmap.WireGuardPrivateKey, plan func() Plan, answer func(ctx context.Context, from Peer, r p2p.Request) (p2p.Answer, error), log *slog.Logger) *Meeting {
	return &Meeting{own: own, plan: plan, answer: answer, log: log, latest: map[netmap.WireGuardKey]time.Time{},
		start: transport.StartedAt(time.Now(), func(start, now time.Time) time.Duration { return now.Sub(start) }),
	}
}

type listening struct {
	*Meeting
	ctx   context.Context // Listen's
	peers []listened

	mu    sync.Mutex
	conns map[Conn]bool
}

type listened struct {
	Peer
	keys keys
}

// Listen answers the requests of at's peers at three of its boards, until ctx ends.
func (m *Meeting) Listen(ctx context.Context, at Plan) {
	l := &listening{Meeting: m, ctx: ctx, conns: map[Conn]bool{}}
	for _, p := range at.Peers {
		k, err := requestKeys(m.own, p.Key, p.Key, m.own.Public())
		if err != nil {
			m.log.Warn("a peer can't be listened for", "peer", p.ID, "err", err)
			continue
		}
		l.peers = append(l.peers, listened{p, k})
	}
	if len(l.peers) == 0 {
		return
	}
	free := make(chan Board, len(at.Boards))
	for _, b := range at.Boards {
		free <- b
	}
	var all sync.WaitGroup
	for range min(atOnce, len(at.Boards)) {
		all.Go(func() { l.keep(free) })
	}
	all.Wait()
}

// keep listens at one board after the other, each for as long as it can.
func (l *listening) keep(free chan Board) {
	ctx := l.ctx
	pause := minPause
	for ctx.Err() == nil {
		b, since := <-free, time.Now()
		err := l.at(b)
		free <- b
		if ctx.Err() != nil {
			return
		}
		if time.Since(since) >= lasted {
			pause = minPause
		}
		l.log.Debug("not listening at a board any more", "board", b, "after", time.Since(since).Round(time.Second), "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(pause/2 + rand.N(pause)): //nolint:gosec // timing spread, not a secret
		}
		pause = min(2*pause, maxPause)
	}
}

func (l *listening) at(b Board) error {
	ctx, cancel := context.WithCancel(l.ctx)
	defer cancel()
	c, err := open(ctx, b)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.conns[c] = true
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.conns, c)
		l.mu.Unlock()
		_ = c.Close()
	}()
	go func() {
		var last []string
		for ctx.Err() == nil {
			if names := l.names(time.Now()); !slices.Equal(names, last) {
				if c.Listen(names) != nil {
					return // Read's error too
				}
				last = names
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute): // the wall clock may be set at any time
			}
		}
	}()
	l.log.Debug("listening at a board", "board", b)
	for {
		sealed, err := c.Read()
		if err != nil {
			return err
		}
		l.heard(sealed)
	}
}

// names are the peers' requests' for every clock within transport.MaxClockSkew of now,
// sorted: the peers' own order, the same each day, would tie one day's names to the next's.
func (l *listening) names(now time.Time) (names []string) {
	for _, at := range []time.Time{now.Add(-transport.MaxClockSkew), now.Add(transport.MaxClockSkew)} {
		for _, p := range l.peers {
			if n := p.keys.nameAt(at); !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	slices.Sort(names)
	return names
}

func (l *listening) heard(sealed []byte) {
	for _, p := range l.peers {
		n, ok := p.keys.openNote(sealed)
		if !ok || n.kind != request || !l.take(p.Key, n.at) {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(l.ctx, answerIn)
			defer cancel()
			a, err := l.answer(ctx, p.Peer, p2p.Request{Secret: n.secret, Addrs: n.addrs})
			if err != nil {
				l.log.Debug("no p2p link for a peer that asked at a board", "peer", p.ID, "err", err)
				return
			}
			l.post(p.keys.answerKeys(n.secret), a)
		}()
		return
	}
}

// take reports whether a request made at is new.
func (m *Meeting) take(from netmap.WireGuardKey, at time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, sent := time.Now(), uint32(at.Unix()) //nolint:gosec // as FreshUnix takes it
	if !transport.FreshUnix(sent, now) || m.start.Refuses(sent, now) || !at.After(m.latest[from]) {
		return false
	}
	m.latest[from] = at
	return true
}

// post leaves the answer everywhere: the board the request came from may lose it.
func (l *listening) post(k keys, a p2p.Answer) {
	sealed := k.sealNote(note{kind: answer, at: time.Now(), addrs: a.Addrs})
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.conns {
		go func() { _ = c.Post(k.answerName(), sealed) }()
	}
}
