package p2p

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

type disk struct {
	mu sync.Mutex
	b  []byte
}

func (d *disk) Load() []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.b
}

func (d *disk) Save(b []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.b = b
}

// restart is e's next process, with what the last one kept on d.
func (e *end) restart(d *disk) {
	o := e.o
	o.Memory = d
	e.Transport = New(o)
}

// apart is home's two nodes after a way between them was open and the servers and
// so the tunnel went away: only what they remember is left.
func apart(t *testing.T) (w *world, a, b *end, l transport.Listener, da, db *disk) {
	w, a, b, l = home(t)
	_ = l.Close()
	da, db = &disk{}, &disk{}
	a.restart(da)
	b.restart(db)
	l = pair(t, a, b)
	if da.b != nil || db.b != nil {
		t.Errorf("kept with nothing to remember: %s, %s", da.b, db.b)
	}
	la, err := a.dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lb := carries(t, la, l, a.id)
	a.far = nil
	_, _ = la.Close(), lb.Close()
	synctest.Wait()
	return w, a, b, l, da, db
}

// Whoever has a join link shares its place's id with the machine that comes in there.
func TestAPlaceIsNotRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l := home(t)
		_ = l.Close()
		db := &disk{}
		b.restart(db)
		a.id.Place = true
		l = pair(t, a, b)
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		_, _ = la.Close(), lb.Close()
		synctest.Wait()
		if bytes.Contains(db.Load(), []byte(a.id.Node.String())) {
			t.Errorf("remembered: %s", db.Load())
		}
		if err := l.Close(); err != nil {
			t.Error(err)
		}
		synctest.Wait()
	})
}

// The machine that came in at a place goes on by the way it asked on, as a node and by a
// secret of its own. Whoever else has the link can't open that way.
func TestAPlacesWayGoesOnAsItsNodes(t *testing.T) {
	own := bytes.Repeat([]byte{5}, 32)
	for name, tc := range map[string]struct{ again, approved, mapFirst, tells, opens bool }{
		"the map comes first":      {false, false, true, true, true},
		"the link closes first":    {false, false, false, true, true},
		"the place's second way":   {true, false, true, true, true},
		"asks again once approved": {true, true, true, true, true},
		"only the link's secret":   {false, false, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, a, b, l := home(t)
				_ = l.Close()
				a.restart(&disk{})
				a.id.Place = true
				l = pair(t, a, b)
				la, err := a.dial(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				lb, place := carries(t, la, l, a.id), a.id
				node := transport.PeerLink{Peer: transport.Identity{Space: a.id.Space, Node: a.id.Node}, Verifier: own}
				comesIn := func() {
					b.peers.Set([]transport.PeerLink{{Peer: place, Verifier: make([]byte, 32)}, node})
					synctest.Wait()
				}
				if tc.again {
					if tc.approved {
						comesIn()
					}
					_, _ = la.Close(), lb.Close()
					synctest.Wait()
					a.restart(&disk{})
					if la, err = a.dial(context.Background()); err != nil {
						t.Fatal(err)
					}
					lb = carries(t, la, l, a.id)
				}
				a.id.Place, a.far = false, nil
				if tc.mapFirst {
					comesIn()
				}
				_, _ = la.Close(), lb.Close()
				synctest.Wait()
				if !tc.mapFirst {
					comesIn()
				}
				if tc.tells {
					a.HandOver(netip.MustParseAddr(string(peerSettings)), own)
				}
				ctx, cancel := context.WithTimeout(context.Background(), a.DialTimeout())
				defer cancel()
				la, err = a.Dial(ctx, "", transport.DialConfig{Credential: own, Settings: peerSettings})
				if (err == nil) != tc.opens {
					t.Fatalf("the last way: %v", err)
				}
				if err == nil {
					_, _ = carries(t, la, l, a.id).Close(), la.Close()
				}
				_ = l.Close()
				synctest.Wait()
			})
		})
	}
}

func (e *end) listen(t *testing.T) transport.Listener {
	t.Helper()
	l, err := e.Listen(context.Background(), transport.ListenConfig{}, transport.Admission{Peers: e.peers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestTheLastWayOpensAgainWithoutATunnel(t *testing.T) {
	tests := map[string]func(t *testing.T, a, b *end, l transport.Listener, da, db *disk) transport.Listener{
		"at once": func(_ *testing.T, _, _ *end, l transport.Listener, _, _ *disk) transport.Listener { return l },
		"hours later": func(_ *testing.T, _, _ *end, l transport.Listener, _, _ *disk) transport.Listener {
			bubble.Pass(23 * time.Hour)
			return l
		},
		"both restarted": func(t *testing.T, a, b *end, l transport.Listener, da, db *disk) transport.Listener {
			_ = l.Close()
			a.restart(da)
			b.restart(db)
			l = b.listen(t)
			bubble.Pass(time.Hour)
			return l
		},
	}
	for name, before := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, a, b, l, da, db := apart(t)
				l = before(t, a, b, l, da, db)
				for range 2 { // and again after that
					la, err := a.dial(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					lb := carries(t, la, l, a.id)
					_, _ = la.Close(), lb.Close()
					bubble.Pass(time.Hour)
				}
				_ = l.Close()
			})
		})
	}
}

// The far end takes the way for open still: the device came back before anything was
// missed.
func TestTheLastWayOpensWhileTheFarEndHoldsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, _, l, _, _ := apart(t)
		first, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, first, l, a.id)
		_ = first.Close()
		second, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer repeat(second, "again")()
		for buf, got := make([]byte, transport.MaxPacketSize), ""; got != "again"; {
			n, err := lb.ReadPacket(buf)
			if err != nil {
				t.Fatal(err)
			}
			got = string(buf[:n])
		}
		_, _, _ = second.Close(), lb.Close(), l.Close()
	})
}

// A phone at rest sends nothing for its links, and still takes the last way where it is open.
func TestAQuietEndKeepsTheLastWayWithoutAWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l, _, db := apart(t)
		_ = l.Close()
		b.o.Quiet = func() bool { return true }
		b.restart(db)
		l = b.listen(t)
		for round := range 3 { // the last ones after a link of this process
			synctest.Wait()
			nat := b.conns[len(b.conns)-1].s.up
			nat.letsAllIn = true
			before := time.Now()
			bubble.Pass(time.Hour)
			b.w.mu.Lock()
			for to, at := range nat.sent {
				if at.After(before) {
					t.Errorf("round %d: sent to %v at rest", round, to.to)
				}
			}
			b.w.mu.Unlock()
			la, err := a.dial(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			lb := carries(t, la, l, a.id)
			_, _ = la.Close(), lb.Close()
		}
		_ = l.Close()
	})
}

func TestTheLastWayIsForgotten(t *testing.T) {
	tests := map[string]func(b *end){
		"after a day":           func(*end) { bubble.Pass(rememberFor + time.Minute) },
		"the peer left the map": func(b *end) { b.peers.Set(nil); synctest.Wait() },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, _, b, l, _, db := apart(t)
				if !bytes.Contains(db.Load(), []byte("secret")) {
					t.Fatalf("remembered: %s", db.Load())
				}
				change(b)
				w.nothingLeft(1, b)
				_ = l.Close()
				if len(b.memory.Taken) != 0 || bytes.Contains(db.Load(), []byte("secret")) {
					t.Errorf("still remembered: %v, on disk %s", b.memory.Taken, db.Load())
				}
			})
		})
	}
}

// The day of a way whose link closed without a word begins with the next dial, whatever
// that tries.
func TestTheLastWaysDayBeginsWithTheNextDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l, da, _ := apart(t)
		_ = l.Close()
		a.far = b
		if _, err := a.dial(context.Background()); err == nil {
			t.Fatal("a way opened")
		}
		bubble.Pass(rememberFor)
		a.far = nil
		before := len(a.conns)
		if _, err := a.dial(context.Background()); !errors.Is(err, ErrNoTunnel) {
			t.Error("tried after a day:", err)
		}
		if n := len(a.conns) - before; n != 0 || bytes.Contains(da.Load(), []byte("secret")) {
			t.Errorf("%d attempts after a day; on disk %s", n, da.Load())
		}
	})
}

// The listener closes with the link on it, as when a device disconnects, and the
// process goes on.
func TestTheLastWayOutlivesTheListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l, _, _ := apart(t)
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = carries(t, la, l, a.id)
		_, _ = la.Close(), l.Close()
		l = b.listen(t)
		bubble.Pass(time.Hour)
		if la, err = a.dial(context.Background()); err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		_, _, _ = la.Close(), lb.Close(), l.Close()
	})
}

func TestTheDialingEndGivesTheLastWayUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, _, l, da, _ := apart(t)
		_ = l.Close()
		sent := func() (tries int) {
			for range int((3 * time.Hour) / (5 * time.Second)) { // the path layer goes on
				before := len(a.conns)
				if _, err := a.dial(context.Background()); err == nil {
					t.Fatal("a way opened")
				}
				tries += len(a.conns) - before
				bubble.Pass(5 * time.Second)
			}
			return tries
		}
		if n := sent(); n == 0 || n > 15 {
			t.Errorf("%d attempts in three hours", n)
		}
		a.restart(da)
		bubble.Pass(rememberFor)
		if n := sent(); n != 0 {
			t.Errorf("%d attempts after a day", n)
		}
		w.nothingLeft(1, a)
	})
}

func TestAnotherCourierIsAskedOnceTheTunnelIsLongGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l := home(t)
		a.far = nil
		asked := 0
		a.o.Others = []Courier{courierFunc(func(ctx context.Context, r Request) (Answer, error) {
			asked++
			bubble.Sleep(4 * time.Second)
			return b.Answer(ctx, a.id, r)
		})}
		dial := func() (transport.Link, error) {
			ctx, cancel := context.WithTimeout(context.Background(), a.DialTimeout())
			defer cancel()
			return a.Dial(ctx, "", transport.DialConfig{Credential: make([]byte, 32), Settings: peerSettings})
		}
		start := time.Now()
		var la transport.Link
		for {
			var err error
			if la, err = dial(); err == nil {
				break
			}
			if !errors.Is(err, ErrNoTunnel) || time.Since(start) > noTunnelFor {
				t.Fatalf("after %v: %v", time.Since(start), err)
			}
			bubble.Pass(7 * time.Second) // the second just before the time is over
		}
		if d := time.Since(start); d < noTunnelFor || d > noTunnelFor+5*time.Second || asked != 1 {
			t.Errorf("open after %v, asked %d times", d, asked)
		}
		lb := carries(t, la, l, a.id)
		_, _ = la.Close(), lb.Close()
		// The count starts anew, and so it does when the tunnel was there in between.
		bubble.Pass(time.Hour)
		if _, err := dial(); !errors.Is(err, ErrNoTunnel) {
			t.Error("asked at once the next time:", err)
		}
		// A machine that was offline gives the tunnel its time on the new network.
		bubble.Pass(noTunnelFor)
		a.network.Local = netip.MustParseAddr("192.168.7.2")
		if _, err := dial(); !errors.Is(err, ErrNoTunnel) || asked != 1 {
			t.Errorf("asked at once on another network: %v, %d times", err, asked)
		}
		bubble.Pass(14 * time.Second)
		a.far, b.refuse = b, true
		_, _ = dial()
		a.far, b.refuse = nil, false
		if _, err := dial(); !errors.Is(err, ErrNoTunnel) {
			t.Error("asked just after there was a tunnel:", err)
		}
		// A dial that waits for the time to be over leaves the rest to the tunnel once it is back.
		bubble.Pass(noTunnelFor - nearly)
		back := time.AfterFunc(time.Second, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.far = b
		})
		defer back.Stop()
		if _, err := dial(); !errors.Is(err, ErrNoTunnel) || asked != 1 {
			t.Errorf("with the tunnel back: %v, asked %d times", err, asked)
		}
	})
}

// Where no other node leads to the far end no tunnel comes: nobody waits for one.
func TestWithNoTunnelToComeTheOthersAreAskedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l := home(t)
		a.far = nil
		a.o.TunnelMayCome = func(netip.Addr) bool { return false }
		a.o.Others = []Courier{courierFunc(func(ctx context.Context, r Request) (Answer, error) { return b.Answer(ctx, a.id, r) })}
		start := time.Now()
		la, err := a.dial(context.Background())
		if took := time.Since(start); err != nil || took > 3*time.Second {
			t.Fatalf("after %v: %v", took, err)
		}
		_, _ = carries(t, la, l, a.id).Close(), la.Close()
		_ = l.Close()
		synctest.Wait()
	})
}

// The link to a relay is up, and the relay has lost the far end: two home relays would
// each ask through the other for good. A far end that refuses is there, so nobody else is
// asked.
func TestAnotherCourierIsAskedWhereTheTunnelBringsNoAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		tunnel func(ctx context.Context) error
		asked  int
	}{
		"no answer": {func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 1},
		"refused":   {func(context.Context) error { return errNoLink }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, a, b, l := home(t)
				a.o.Tunnel = courierFunc(func(ctx context.Context, _ Request) (Answer, error) { return Answer{}, tc.tunnel(ctx) })
				asked := 0
				a.o.Others = []Courier{courierFunc(func(ctx context.Context, r Request) (Answer, error) {
					asked++
					return b.Answer(ctx, a.id, r)
				})}
				var la transport.Link
				var took time.Duration
				for start := time.Now(); la == nil && time.Since(start) < time.Minute; bubble.Pass(5 * time.Second) {
					ctx, cancel := context.WithTimeout(context.Background(), a.DialTimeout())
					la, _ = a.Dial(ctx, "", transport.DialConfig{Credential: make([]byte, 32), Settings: peerSettings})
					cancel()
					took = time.Since(start)
				}
				if asked != tc.asked || (la != nil) != (tc.asked > 0) {
					t.Fatalf("asked %d times, want %d; link %v", asked, tc.asked, la)
				}
				if la != nil {
					if took > tunnelFor+noTunnelFor+5*time.Second {
						t.Errorf("open after %v: the time counts from the question without an answer", took)
					}
					lb := carries(t, la, l, a.id)
					_, _ = la.Close(), lb.Close()
				}
				_ = l.Close()
				w.nothingLeft(1, a, b)
			})
		})
	}
}

// What the tunnel couldn't do another courier may, and one that fails for hours costs
// little.
func TestEachCouriersFailuresAreItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, _ := home(t)
		b.refuse = true
		if _, err := a.dial(context.Background()); err == nil {
			t.Fatal("a way opened")
		}
		a.far = nil
		asked := 0
		a.o.Others = []Courier{courierFunc(func(context.Context, Request) (Answer, error) {
			asked++
			return Answer{}, errors.New("nobody answered")
		})}
		_, _ = a.dial(context.Background())
		bubble.Pass(noTunnelFor)
		_, _ = a.dial(context.Background())
		if asked != 1 {
			t.Fatalf("asked %d times", asked)
		}
		sockets := len(a.conns)
		for range int(12 * time.Hour / (5 * time.Second)) {
			_, _ = a.dial(context.Background())
			bubble.Pass(5 * time.Second)
		}
		if asked > 35 || len(a.conns)-sockets > 35 {
			t.Errorf("asked %d times in half a day, %d sockets", asked, len(a.conns)-sockets)
		}
	})
}

// Just after a restart the peer may ask before the last way is back.
func TestResumingLeavesWhatIsNewerAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, b, l, _, _ := apart(t)
		r := b.memory.Taken[a.id.Node.String()]
		if _, err := b.Answer(context.Background(), a.id, Request{Addrs: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.7:5000")}}); err != nil {
			t.Fatal(err)
		}
		before := openOf(b)
		go l.(*listener).resume(a.id, r)
		synctest.Wait()
		if now := openOf(b); len(before) != 2 || !slices.Equal(now, before) {
			t.Errorf("the attempt's and the link's sockets: %d, then %d, or others", len(before), len(now))
		}
		_ = l.Close()
		w.nothingLeft(1, a, b)
	})
}

// A server that loses many packets carries no request, and the last way needs none.
func TestTheLastWayIsTriedAfterTheTunnel(t *testing.T) {
	tests := map[string]func(a, b *end){
		"the question is lost": func(a, _ *end) {
			a.o.Tunnel = courierFunc(func(ctx context.Context, _ Request) (Answer, error) {
				<-ctx.Done()
				return Answer{}, ctx.Err()
			})
		},
		"the answer is lost": func(a, b *end) {
			a.o.Tunnel = courierFunc(func(ctx context.Context, r Request) (Answer, error) {
				_, _ = b.Answer(ctx, a.id, r)
				<-ctx.Done()
				return Answer{}, ctx.Err()
			})
		},
	}
	for name, lose := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, a, b, l, _, _ := apart(t)
				lose(a, b)
				la, err := a.dial(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				lb := carries(t, la, l, a.id)
				bubble.Pass(punchFor) // the attempt that went nowhere ends, and not this one
				defer repeat(la, "still here")()
				for buf, got := make([]byte, transport.MaxPacketSize), ""; got != "still here"; {
					n, err := lb.ReadPacket(buf)
					if err != nil {
						t.Fatal(err)
					}
					got = string(buf[:n])
				}
				_, _, _ = la.Close(), lb.Close(), l.Close()
				w.nothingLeft(1, a, b)
			})
		})
	}
}
