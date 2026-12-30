package blobs

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	"github.com/KucherenkoIvan/thinkpol-vpn/telemetry"
)

// waiting stands in for the engine's record of who waits.
type waiting struct {
	mu      sync.Mutex
	who     map[netmap.NodeID]SealedRequest
	changed chan struct{}
}

func (w *waiting) list() (map[netmap.NodeID]SealedRequest, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.who), w.changed
}

func (w *waiting) set(who map[netmap.NodeID]SealedRequest) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.who = who
	close(w.changed)
	w.changed = make(chan struct{})
}

func newWaiting() *waiting { return &waiting{changed: make(chan struct{})} }

// watcher is a device that watches server 1.
type watcher struct {
	node
	dials atomic.Int32
	news  []ServerNews
}

func watchServer(t *testing.T, tn *blobstest.Net, n byte) *watcher {
	return watchServerNow(t, tn, n, false)
}

func watchServerNow(t *testing.T, tn *blobstest.Net, n byte, looks bool) *watcher {
	t.Helper()
	w := &watcher{node: node{addr: overlay(n), log: &logBuffer{}}}
	w.Service = NewOnNet(Options{Limits: fast}, Net{Listen: tn.Listen,
		Dial: func(ctx context.Context, local netip.Addr, remote netip.AddrPort) (net.Conn, error) {
			w.dials.Add(1)
			return tn.Dial(ctx, local, remote)
		}})
	w.Update(Plan{Local: []netip.Addr{w.addr}, Peers: []Peer{{ID: netmap.NodeID{1}, Addrs: []netip.Addr{overlay(1)}}}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.WatchServer(ctx, netmap.NodeID{1}, looks, func(n ServerNews) { w.news = append(w.news, n) })
	}()
	t.Cleanup(func() { cancel(); <-done })
	return w
}

// hears checks what came since the last call, within d.
func (w *watcher) hears(t *testing.T, d time.Duration, want ...ServerNews) {
	t.Helper()
	bubble.Pass(d)
	if (len(w.news) != 0 || len(want) != 0) && !reflect.DeepEqual(w.news, want) {
		t.Fatalf("heard %v, want %v", w.news, want)
	}
	w.news = nil
}

func TestADeviceHearsWhoWaitsAtAServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn, s, room := blobstest.New(), newMapSpace(t), newWaiting()
		server := startNode(t, tn, 1, nil, fast)
		p := server.plan(nil)
		p.Map, p.Waiting = s.build(t, 7), room.list
		server.Update(p)
		bubble.Pass(time.Second)

		none := map[netmap.NodeID]SealedRequest{}
		one := map[netmap.NodeID]SealedRequest{{50}: {1, 2, 3}}
		two := map[netmap.NodeID]SealedRequest{{50}: {1, 2, 3}, {51}: {4}}
		w := watchServer(t, tn, 2)
		w.hears(t, 5*time.Second, ServerNews{MapVersion: 7, Waiting: none})
		room.set(one)
		w.hears(t, 5*time.Second, ServerNews{MapVersion: 7, Waiting: one})
		// An open question says nothing, however long it takes.
		asked := w.dials.Load()
		w.hears(t, 72*time.Hour)
		if n := w.dials.Load(); n != asked {
			t.Errorf("asked %d times more while nothing changed", n-asked)
		}
		room.set(two)
		w.hears(t, 5*time.Second, ServerNews{MapVersion: 7, Waiting: two})
		p.Map = s.build(t, 8)
		server.Update(p)
		w.hears(t, 5*time.Second, ServerNews{MapVersion: 8, Waiting: two})

		// A question that may be lost is asked anew, and tells nothing twice.
		asked = w.dials.Load()
		w.AskAgain()
		w.hears(t, time.Hour)
		if n := w.dials.Load(); n != asked+1 {
			t.Errorf("asked %d times, want once", n-asked)
		}
		room.set(one)
		w.hears(t, 5*time.Second, ServerNews{MapVersion: 8, Waiting: one})
	})
}

func TestAServerThatCameBackIsAskedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn, s := blobstest.New(), newMapSpace(t)
		w := watchServer(t, tn, 2)
		w.hears(t, 6*time.Hour)
		if n := w.dials.Load(); n < 20 || n > 100 {
			t.Errorf("a server that is away was asked %d times in 6 hours", n)
		}
		server := startNode(t, tn, 1, nil, fast)
		p := server.plan(nil)
		p.Map = s.build(t, 7)
		server.Update(p)
		bubble.Pass(100 * time.Millisecond)
		w.AskAgain()
		w.hears(t, time.Second, ServerNews{MapVersion: 7, Waiting: map[netmap.NodeID]SealedRequest{}})
	})
}

func ask(t *testing.T, tn *blobstest.Net, from byte, have newsHeld) net.Conn {
	t.Helper()
	c, err := tn.Dial(context.Background(), overlay(from), netip.AddrPortFrom(overlay(1), Port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	req := watchRequest{have: have}.encode()
	if _, err := c.Write(req[:]); err != nil {
		t.Fatal(err)
	}
	bubble.Pass(time.Second)
	return c
}

// ended is nil for a question still open.
func ended(c net.Conn) error {
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, err := c.Read(make([]byte, 1))
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil
	}
	return err
}

func TestOpenQuestionsAreBoundedAndTakeNoTransfersPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		data, ref := geoip(t, "dm", "192.0.2.0/24")
		limits := fast
		limits.MaxConns, limits.MaxConnsPerPeer = 1, 1
		tn := blobstest.New()
		server := startNode(t, tn, 1, newMemStore(data), limits)
		p := server.plan([]netmap.BlobRef{ref})
		server.Update(p)
		waitServing(t, tn, server, ref)

		have := ServerNews{}.held(newsHeld{})
		first, second := ask(t, tn, 9, have), ask(t, tn, 9, have)
		client := startNode(t, tn, 9, newMemStore(), fast)
		client.Update(Plan{Want: []netmap.BlobRef{ref}, Local: []netip.Addr{client.addr}, Peers: []Peer{{ID: netmap.NodeID{1}, Addrs: []netip.Addr{overlay(1)}}}})
		soon(t, "a transfer next to open questions", func() bool { _, ok := client.Get(ref.SHA256); return ok })
		if a, b := ended(first), ended(second); a != nil || b != nil {
			t.Fatalf("open questions ended: %v, %v", a, b)
		}

		third, others := ask(t, tn, 9, have), ask(t, tn, 8, have)
		if err := ended(first); !errors.Is(err, io.EOF) {
			t.Errorf("the oldest question of three: %v, want it closed", err)
		}
		for _, c := range []net.Conn{second, third, others} {
			if err := ended(c); err != nil {
				t.Errorf("another question ended: %v", err)
			}
		}

		// A peer that is gone from the map hears no more.
		p.Peers = slices.DeleteFunc(p.Peers, func(peer Peer) bool { return peer.ID == netmap.NodeID{9} })
		server.Update(p)
		if err := ended(third); !errors.Is(err, syscall.ECONNRESET) {
			t.Errorf("a removed peer's question: %v, want a reset", err)
		}
		if err := ended(others); err != nil {
			t.Errorf("another peer's question ended: %v", err)
		}
		_ = others.Close()
		_ = second.Close()
		bubble.Pass(time.Second)
		server.mu.Lock()
		defer server.mu.Unlock()
		if len(server.questions) != 0 || server.nconns != 0 {
			t.Errorf("%d peers' questions and %d transfers left", len(server.questions), server.nconns)
		}
	})
}

// A server that answers wrongly is asked ever more rarely.
func TestAServerThatAnswersWronglyIsNotAskedOften(t *testing.T) {
	news := ServerNews{MapVersion: 3, Waiting: map[netmap.NodeID]SealedRequest{{5}: {6}}}
	longRecord := append(append(news.encode(), 0, 1, 0, 1), make([]byte, telemetry.MaxSealedSize+1)...)
	noRecord, cutRecord := append(news.encode(), 0, 0, 0, 0), append(news.encode(), 0, 0, 0, 9, 1)
	answer := func(size uint64, body []byte) []byte {
		return append(binary.BigEndian.AppendUint64([]byte{byte(statusOK)}, size), body...)
	}
	for name, tc := range map[string]struct {
		answer []byte
		heard  int
	}{
		"the same news again and again": {answer(uint64(len(news.encode())), news.encode()), 1},
		"nothing":                       {nil, 0},
		"busy":                          {[]byte{byte(statusBusy)}, 0},
		"not here":                      {[]byte{byte(statusNotHere)}, 0},
		"no version":                    {answer(3, []byte{1, 2, 3}), 0},
		"half a request":                {answer(100, make([]byte, 100)), 0},
		"a record longer than one is":   {answer(uint64(len(longRecord)), longRecord), 0},
		"a record of nothing":           {answer(uint64(len(noRecord)), noRecord), 0},
		"a record cut short":            {answer(uint64(len(cutRecord)), cutRecord), 0},
		"cut short":                     {answer(uint64(len(news.encode())), news.encode()[:40]), 0},
		"more than a map has places":    {answer(uint64(maxNewsSize+waitingSize), make([]byte, maxNewsSize+waitingSize)), 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tn := blobstest.New()
				tn.Fake(t, netip.AddrPortFrom(overlay(1), Port), func(c net.Conn) {
					_, _ = io.ReadFull(c, make([]byte, requestSize))
					_, _ = c.Write(tc.answer)
				})
				w := watchServer(t, tn, 2)
				bubble.Pass(6 * time.Hour)
				if n := w.dials.Load(); n > 100 {
					t.Errorf("asked %d times in 6 hours", n)
				}
				if len(w.news) != tc.heard {
					t.Errorf("heard %v", w.news)
				}
			})
		})
	}
}

// A node with a place hears who waits there of itself, and tells its peers, unless it lets
// nobody in.
func TestANodesOwnNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn, who := blobstest.New(), newWaiting()
		m := newMapSpace(t).build(t, 5)
		s := NewOnNet(Options{Limits: fast, Answers: []Answer{AnswerNews(func() []byte { return nil })}}, Net{Listen: tn.Listen, Dial: tn.Dial})
		plan := Plan{Map: m, Local: []netip.Addr{overlay(1)}, Listen: []netip.Addr{overlay(1)}, Waiting: who.list,
			Peers: []Peer{{ID: netmap.NodeID{2}, Addrs: []netip.Addr{overlay(2)}}}}
		ctx, cancel := context.WithCancel(context.Background())
		var own []ServerNews
		done := make(chan struct{}, 2)
		go func() { s.WatchOwn(ctx, func(n ServerNews) { own = append(own, n) }); done <- struct{}{} }()
		go func() { s.Run(ctx); done <- struct{}{} }()
		defer func() { cancel(); <-done; <-done }()
		bubble.Pass(time.Minute)
		if len(own) > 0 {
			t.Errorf("without a map it tells %+v", own)
		}
		plan.KeepsNews = true
		s.Update(plan)
		peer := watchServer(t, tn, 2)
		bubble.Pass(time.Minute)
		if len(peer.news) > 0 {
			t.Errorf("a node that lets nobody in tells %+v", peer.news)
		}
		plan.KeepsNews = false
		s.Update(plan)
		bubble.Pass(watchWaitMax)
		who.set(map[netmap.NodeID]SealedRequest{{7}: {1}})
		bubble.Pass(watchWaitMax)
		if want := (ServerNews{MapVersion: 5, Waiting: map[netmap.NodeID]SealedRequest{{7}: {1}}}); len(own) != 2 || !reflect.DeepEqual(own[1], want) ||
			len(peer.news) == 0 || !reflect.DeepEqual(peer.news[len(peer.news)-1], want) {
			t.Errorf("it hears %+v and a peer %+v, want at last %+v", own, peer.news, want)
		}
	})
}
