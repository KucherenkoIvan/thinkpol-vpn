package meeting

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// board passes notes on, unless the test has it do something else with them.
type board struct {
	name  string
	delay time.Duration

	mu     sync.Mutex
	down   bool // opens fail
	pass   func(note []byte) [][]byte
	conns  map[*boardConn]bool
	opened int
	posted []posted
}

type posted struct {
	name string
	note []byte
}

func newBoard(name string) *board {
	return &board{name: name, delay: 100 * time.Millisecond, conns: map[*boardConn]bool{}, pass: func(n []byte) [][]byte { return [][]byte{n} }}
}

func (b *board) String() string { return b.name }

func (b *board) Open(ctx context.Context) (Conn, error) {
	select {
	case <-time.After(b.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opened++
	if b.down {
		return nil, errors.New("no board here")
	}
	c := &boardConn{b: b, notes: make(chan []byte, 1000), closed: make(chan struct{})}
	b.conns[c] = true
	return c, nil
}

func (b *board) opens() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.opened
}

func (b *board) notes() []posted {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.posted)
}

// put gives the note to who listens for the name.
func (b *board) put(name string, note []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for c := range b.conns {
		if slices.Contains(c.names, name) {
			c.notes <- note
		}
	}
}

func (b *board) die() {
	b.mu.Lock()
	b.down = true
	conns := b.conns
	b.conns = map[*boardConn]bool{}
	b.mu.Unlock()
	for c := range conns {
		_ = c.Close()
	}
}

type boardConn struct {
	b      *board
	names  []string // b.mu
	notes  chan []byte
	once   sync.Once
	closed chan struct{}
}

func (c *boardConn) Listen(names []string) error {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	c.names = names
	return nil
}

func (c *boardConn) Post(name string, note []byte) error {
	c.b.mu.Lock()
	c.b.posted = append(c.b.posted, posted{name, note})
	pass := c.b.pass
	c.b.mu.Unlock()
	go func() {
		bubble.Sleep(c.b.delay)
		for _, n := range pass(note) {
			c.b.put(name, n)
		}
	}()
	return nil
}

func (c *boardConn) Read() ([]byte, error) {
	select {
	case n := <-c.notes:
		return n, nil
	case <-c.closed:
		return nil, io.EOF
	}
}

func (c *boardConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	c.b.mu.Lock()
	delete(c.b.conns, c)
	c.b.mu.Unlock()
	return nil
}

// node answers with its addresses, and records what it was asked.
type node struct {
	*Meeting
	Peer
	own   netmap.WireGuardPrivateKey
	plan  Plan
	addrs []netip.AddrPort

	mu    sync.Mutex
	asked []p2p.Request
}

func newNode(n byte, boards ...*board) *node {
	own := netmap.GenerateWireGuardKey()
	m := &node{own: own, addrs: []netip.AddrPort{netip.AddrPortFrom(netip.AddrFrom4([4]byte{198, 51, 100, n}), 40000)}}
	m.Peer = Peer{ID: netmap.NodeID{n}, Key: own.Public(), Addresses: []netip.Addr{netip.AddrFrom4([4]byte{100, 64, 0, n})}}
	for _, b := range boards {
		m.plan.Boards = append(m.plan.Boards, b)
	}
	m.start()
	return m
}

// start is the process's.
func (m *node) start() {
	m.Meeting = New(m.own, func() Plan { return m.plan }, func(_ context.Context, from netmap.NodeID, r p2p.Request) (p2p.Answer, error) {
		if from != m.plan.Peers[0].ID {
			return p2p.Answer{}, fmt.Errorf("asked by %v", from)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.asked = append(m.asked, r)
		return p2p.Answer{Addrs: m.addrs}, nil
	}, slog.New(slog.DiscardHandler))
}

func (m *node) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.asked)
}

// ask returns an error too if the answer isn't to's.
func (m *node) ask(ctx context.Context, to *node) error {
	r := p2p.Request{Addrs: m.addrs}
	_, _ = rand.Read(r.Secret[:])
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	a, err := m.Ask(ctx, to.Addresses[0], r)
	if err != nil {
		return err
	}
	if !slices.Equal(a.Addrs, to.addrs) {
		return fmt.Errorf("answered %v", a.Addrs)
	}
	to.mu.Lock()
	defer to.mu.Unlock()
	if !slices.ContainsFunc(to.asked, func(x p2p.Request) bool { return x.Secret == r.Secret && slices.Equal(x.Addrs, r.Addrs) }) {
		return fmt.Errorf("the far end was asked %v", to.asked)
	}
	return nil
}

func boards(n int) (bs []*board) {
	for i := range n {
		bs = append(bs, newBoard(fmt.Sprint("board ", i)))
	}
	return bs
}

// meet runs f with b listening at the boards and a about to ask.
func meet(t *testing.T, bs []*board, f func(t *testing.T, a, b *node)) {
	synctest.Test(t, func(t *testing.T) {
		a, b := newNode(1, bs...), newNode(2, bs...)
		a.plan.Peers, b.plan.Peers = []Peer{b.Peer}, []Peer{a.Peer}
		ctx, cancel := context.WithCancel(context.Background())
		var done sync.WaitGroup
		done.Go(func() { b.Listen(ctx, b.plan) })
		bubble.Pass(time.Second)
		f(t, a, b)
		cancel()
		done.Wait()
		synctest.Wait()
		for _, x := range bs {
			x.mu.Lock()
			if len(x.conns) > 0 {
				t.Errorf("%v has %d connections left", x, len(x.conns))
			}
			x.mu.Unlock()
		}
	})
}

func TestTwoNodesMeet(t *testing.T) {
	meet(t, boards(5), func(t *testing.T, a, b *node) {
		began := time.Now()
		if err := a.ask(context.Background(), b); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > time.Second {
			t.Errorf("took %v", took)
		}
		if n := b.requests(); n != 1 {
			t.Errorf("one request from three boards was taken %d times", n)
		}
	})
}

func TestOnlyPeersAreAsked(t *testing.T) {
	bs := boards(1)
	meet(t, bs, func(t *testing.T, a, b *node) {
		stranger := netip.MustParseAddr("100.64.0.9")
		if a.Ready(stranger) || !a.Ready(b.Addresses[0]) {
			t.Error("ready for a stranger, or not for the peer")
		}
		if _, err := a.Ask(context.Background(), stranger, p2p.Request{}); err == nil {
			t.Error("a stranger answered")
		}
		a.plan.Boards = nil
		if a.Ready(b.Addresses[0]) {
			t.Error("ready without boards")
		}
		if n := len(bs[0].notes()); n > 0 {
			t.Errorf("%d notes left", n)
		}
	})
}

func TestBoardsFail(t *testing.T) {
	for name, of := range map[string]struct {
		fail   func(b *board)
		within time.Duration
	}{
		"gone":   {(*board).die, 10 * time.Second},
		"silent": {func(b *board) { b.pass = func([]byte) [][]byte { return nil } }, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bs := boards(5)
				a, b := newNode(1, bs...), newNode(2, bs...)
				a.plan.Peers, b.plan.Peers = []Peer{b.Peer}, []Peer{a.Peer}
				for _, x := range bs[:2] {
					of.fail(x)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go b.Listen(ctx, b.plan)
				bubble.Pass(time.Minute)
				began := time.Now()
				if err := a.ask(ctx, b); err != nil {
					t.Fatal(err)
				}
				if took := time.Since(began); took > of.within {
					t.Errorf("took %v", took)
				}
			})
		})
	}
}

// The listening node is at boards 1, 3 and 4, and the asking one reaches 0, 2, 4 and 5.
func TestTheOnlyBoardBothReachIsFound(t *testing.T) {
	for name, within := range map[string]time.Duration{"refused": 2 * time.Second, "hanging": 7 * time.Second} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bs := boards(6)
				a, b := newNode(1, bs...), newNode(2, bs...)
				a.plan.Peers, b.plan.Peers = []Peer{b.Peer}, []Peer{a.Peer}
				gone := goneBoard{name == "hanging"}
				b.plan.Boards[0], b.plan.Boards[2] = gone, gone
				a.plan.Boards[1], a.plan.Boards[3] = gone, gone
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go b.Listen(ctx, b.plan)
				bubble.Pass(time.Minute)
				began := time.Now()
				if err := a.ask(ctx, b); err != nil {
					t.Fatal(err)
				}
				if took := time.Since(began); took > within {
					t.Errorf("took %v", took)
				}
			})
		})
	}
}

type goneBoard struct{ hangs bool }

func (goneBoard) String() string { return "gone" }

func (g goneBoard) Open(ctx context.Context) (Conn, error) {
	if g.hangs {
		<-ctx.Done()
	}
	return nil, errors.New("filtered")
}

func TestARequestThatComesLateIsRefused(t *testing.T) {
	bs := boards(1)
	bs[0].pass = func([]byte) [][]byte { return nil }
	meet(t, bs, func(t *testing.T, a, b *node) {
		if a.ask(context.Background(), b) == nil {
			t.Fatal("the board passes notes on")
		}
		bubble.Pass(6 * time.Minute)
		request := bs[0].notes()[0]
		bs[0].put(request.name, request.note)
		synctest.Wait()
		if b.requests() > 0 {
			t.Error("taken")
		}
	})
}

func TestARelaysTricksChangeOnlyTheTime(t *testing.T) {
	var old [][]byte
	for name, pass := range map[string]func(n []byte) [][]byte{
		"repeats": func(n []byte) [][]byte { return slices.Repeat([][]byte{n}, 50) },
		"delays": func(n []byte) [][]byte {
			bubble.Sleep(3 * time.Second)
			return [][]byte{n}
		},
		"invents": func(n []byte) [][]byte {
			changed := slices.Clone(n)
			changed[len(changed)/2] ^= 1
			random := make([]byte, noteSize)
			_, _ = rand.Read(random)
			return [][]byte{nil, changed, random, n[1:], append(slices.Clone(n), 0), n}
		},
		"gives earlier ones first": func(n []byte) [][]byte {
			old = append(old, n)
			return old
		},
	} {
		t.Run(name, func(t *testing.T) {
			bs := boards(1)
			old = nil
			bs[0].pass = pass
			meet(t, bs, func(t *testing.T, a, b *node) {
				for i := range 3 {
					if err := a.ask(context.Background(), b); err != nil {
						t.Fatal(err)
					}
					bubble.Pass(10 * time.Second)
					if n := b.requests(); n != i+1 {
						t.Fatalf("%d requests were taken as %d", i+1, n)
					}
				}
			})
		})
	}
}

func TestARecordedRequestIsNeverTakenAgain(t *testing.T) {
	bs := boards(1)
	meet(t, bs, func(t *testing.T, a, b *node) {
		if err := a.ask(context.Background(), b); err != nil {
			t.Fatal(err)
		}
		request := bs[0].notes()[0]
		again := func(when string) {
			t.Helper()
			before := b.requests()
			bs[0].put(request.name, request.note)
			synctest.Wait()
			if b.requests() != before {
				t.Error("taken again ", when)
			}
		}
		again("at once")
		bubble.Pass(2 * time.Second)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b.start() // the process
		go b.Listen(ctx, b.plan)
		bubble.Pass(time.Second)
		again("after a restart")
		if err := a.ask(ctx, b); err != nil {
			t.Error("a new one after the restart: ", err)
		}
		bubble.Pass(20 * time.Minute)
		again("later")
	})
}

func TestNamesChangeWithTheDay(t *testing.T) {
	bs := boards(1)
	names := map[string]bool{}
	meet(t, bs, func(t *testing.T, a, b *node) { // a bubble begins at midnight
		for _, wait := range []time.Duration{0, 6 * time.Hour, 17*time.Hour + 58*time.Minute, 90 * time.Second, time.Minute, time.Hour} {
			bubble.Pass(wait)
			if err := a.ask(context.Background(), b); err != nil {
				t.Errorf("at %v: %v", time.Now().UTC().Format(time.TimeOnly), err)
			}
		}
	})
	for i, p := range bs[0].notes() {
		if i%2 == 0 { // the requests
			names[p.name] = true
		} else if names[p.name] {
			t.Error("an answer has a request's name")
		}
		if len(p.note) != noteSize {
			t.Errorf("a note of %d bytes", len(p.note))
		}
	}
	if len(names) != 2 {
		t.Errorf("%d names in two days", len(names))
	}
}

// The two clocks are on either side of midnight.
func TestNamesOfTheDayBeforeAndAfterAreHeard(t *testing.T) {
	a, b := newNode(1), newNode(2)
	asking, err := requestKeys(a.own, b.Key, a.Key, b.Key)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := requestKeys(b.own, a.Key, a.Key, b.Key)
	if err != nil {
		t.Fatal(err)
	}
	l := &listening{peers: []listened{{a.Peer, asked}}}
	midnight := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, skew := range []time.Duration{-4 * time.Minute, 4 * time.Minute} {
		for _, now := range []time.Time{midnight.Add(-time.Minute), midnight, midnight.Add(time.Minute), midnight.Add(12 * time.Hour)} {
			if !slices.Contains(l.names(now), asking.nameAt(now.Add(skew))) {
				t.Errorf("at %v a peer's clock %v off isn't heard", now, skew)
			}
		}
	}
	if n := len(l.names(midnight.Add(12 * time.Hour))); n != 1 {
		t.Errorf("%d names at noon", n)
	}
}

// Who reads along can't tell which of one day's names is which of the next's by their
// places in the list.
func TestThePlaceOfANameSaysNothing(t *testing.T) {
	l := &listening{}
	b := newNode(100)
	for i := range 9 {
		p := newNode(byte(i))
		k, err := requestKeys(b.own, p.Key, p.Key, b.Key)
		if err != nil {
			t.Fatal(err)
		}
		l.peers = append(l.peers, listened{p.Peer, k})
	}
	noon := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
	names := l.names(noon)
	slices.Reverse(l.peers)
	if !slices.Equal(names, l.names(noon)) {
		t.Error("the names are in the peers' order")
	}
}

// A node without the internet for a day costs little.
func TestListeningWithoutAnyBoardSlowsDown(t *testing.T) {
	bs := boards(6)
	for _, b := range bs {
		b.die()
	}
	meet(t, bs, func(t *testing.T, a, b *node) {
		bubble.Pass(24 * time.Hour)
		n := 0
		for _, x := range bs {
			n += x.opens()
		}
		if n > 1200 {
			t.Errorf("%d tries in a day", n)
		}
		for _, x := range bs {
			x.mu.Lock()
			x.down = false
			x.mu.Unlock()
		}
		bubble.Pass(8 * time.Minute)
		if err := a.ask(context.Background(), b); err != nil {
			t.Error("the boards are back, but ", err)
		}
	})
}

func TestNoOtherNodeReadsANote(t *testing.T) {
	a, b, c := newNode(1), newNode(2), newNode(3)
	ab, err := requestKeys(a.own, b.Key, a.Key, b.Key)
	if err != nil {
		t.Fatal(err)
	}
	sealed := ab.sealNote(note{kind: request, at: time.Now(), addrs: slices.Repeat(a.addrs, 20)})
	if n, ok := ab.openNote(sealed); !ok || len(n.addrs) != maxAddrs {
		t.Fatalf("got %v, %v", n, ok)
	}
	for name, k := range map[string]func() (keys, error){
		"a third node":         func() (keys, error) { return requestKeys(c.own, a.Key, a.Key, c.Key) },
		"the other direction":  func() (keys, error) { return requestKeys(b.own, a.Key, b.Key, a.Key) },
		"the answer's":         func() (keys, error) { return ab.answerKeys([32]byte{}), nil },
		"another answer's too": func() (keys, error) { return ab.answerKeys([32]byte{1}), nil },
	} {
		k, err := k()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := k.openNote(sealed); ok {
			t.Errorf("%s opened it", name)
		}
	}
	if _, err := requestKeys(a.own, netmap.WireGuardKey{}, a.Key, netmap.WireGuardKey{}); err == nil {
		t.Error("a key everybody knows the shared secret of was used")
	}
}
