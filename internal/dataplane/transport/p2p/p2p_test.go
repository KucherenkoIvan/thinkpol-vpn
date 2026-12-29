package p2p

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/transporttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/udp"
	"github.com/KucherenkoIvan/thinkpol-vpn/linksettings"
)

var peerSettings = linksettings.P2PSettings(netip.MustParseAddr("10.0.0.2"))

func (e *end) dial(ctx context.Context) (transport.Link, error) {
	ctx, cancel := context.WithTimeout(ctx, e.DialTimeout()) // the path layer's
	defer cancel()
	return e.Dial(ctx, "", transport.DialConfig{Credential: make([]byte, 32), Settings: peerSettings})
}

// pair is a device and the node it dials, which has a link for it.
func pair(t *testing.T, a, b *end) transport.Listener {
	a.far = b
	b.peers.Set([]transport.PeerLink{{Peer: a.id, Verifier: make([]byte, 32)}})
	l, err := b.Listen(context.Background(), transport.ListenConfig{}, transport.Admission{Peers: b.peers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// carries sends packets both ways until each end has one.
func carries(t *testing.T, a transport.Link, l transport.Listener, from transport.Identity) transport.Link {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stop := repeat(a, "to the far end")
	defer stop()
	b, id, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if id != from {
		t.Errorf("a link from %v, want %v", id, from)
	}
	defer repeat(b, "and back")()
	expect(t, b, "to the far end")
	expect(t, a, "and back")
	return b
}

func repeat(l transport.Link, p string) (stop func()) {
	done := make(chan struct{})
	go func() {
		for {
			_ = l.WritePacket([]byte(p))
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	return func() { close(done) }
}

func expect(t *testing.T, l transport.Link, want string) {
	t.Helper()
	buf := make([]byte, transport.MaxPacketSize)
	n, err := l.ReadPacket(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf[:n], []byte(want)) {
		t.Fatalf("got %q, want %q", buf[:n], want)
	}
}

func TestAWayOpens(t *testing.T) {
	tests := map[string]func(t *testing.T, w *world, internet *segment) (a, b *end, servers int){
		"both let in only whom they sent to": func(t *testing.T, _ *world, internet *segment) (*end, *end, int) {
			sv := newServer(t, internet)
			return newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", sv), newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", sv), 1
		},
		"with loss": func(t *testing.T, w *world, internet *segment) (*end, *end, int) {
			w.loss = 0.3
			sv := newServer(t, internet)
			return newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", sv), newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", sv), 1
		},
		"the first questions lost": func(t *testing.T, w *world, internet *segment) (*end, *end, int) {
			w.first = askTimes - 1
			sv := newServer(t, internet)
			return newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", sv), newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", sv), 1
		},
		"an answer takes over a second": func(t *testing.T, w *world, internet *segment) (*end, *end, int) {
			w.delay = 550 * time.Millisecond
			sv := newServer(t, internet)
			return newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", sv), newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", sv), 1
		},
		"the dialing end's router lets strangers in, the other's address isn't known": func(t *testing.T, _ *world, internet *segment) (*end, *end, int) {
			sv := newServer(t, internet)
			lan := internet.behind("198.51.100.1")
			lan.up.letsAllIn = true
			return newEnd(t, lan, "192.168.1.2", sv), newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", nil), 1
		},
		"the other end's router lets strangers in, the dialing one's address isn't known": func(t *testing.T, _ *world, internet *segment) (*end, *end, int) {
			sv := newServer(t, internet)
			lan := internet.behind("198.51.100.2")
			lan.up.letsAllIn = true
			return newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", nil), newEnd(t, lan, "192.168.1.3", sv), 1
		},
		"one gives every destination another port, the other's lets strangers in": func(t *testing.T, _ *world, internet *segment) (*end, *end, int) {
			sv := newServer(t, internet)
			mobile, home := internet.behind("198.51.100.1"), internet.behind("198.51.100.2")
			mobile.up.perDestination, home.up.letsAllIn = true, true
			return newEnd(t, mobile, "10.1.0.2", sv), newEnd(t, home, "192.168.1.3", sv), 1
		},
		"two customers of one operator, a port opened by the router": func(t *testing.T, _ *world, internet *segment) (*end, *end, int) {
			sv := newServer(t, internet)
			operator := internet.behind("198.51.100.9")
			lan := operator.behind("100.64.0.1")
			lan.up.letsAllIn = true
			a := newEnd(t, lan, "192.168.1.2", sv)
			a.opensAPort(lan, sv)
			return a, newEnd(t, operator.behind("100.64.0.2"), "192.168.1.3", sv), 1
		},
		"in one house": func(t *testing.T, _ *world, internet *segment) (*end, *end, int) {
			lan := internet.behind("198.51.100.1")
			return newEnd(t, lan, "192.168.1.2", nil), newEnd(t, lan, "192.168.1.3", nil), 0
		},
	}
	for name, build := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, internet := newWorld(t)
				a, b, servers := build(t, w, internet)
				l := pair(t, a, b)
				la, err := a.dial(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				lb := carries(t, la, l, a.id)
				_ = la.Close()
				_ = lb.Close()
				w.nothingLeft(servers, a, b)
			})
		})
	}
}

// The dialing end hears of the other's outside address first, where its packets come in
// for a while.
func TestTheWayIsOneThatBothKeepOpen(t *testing.T) {
	operator := func(t *testing.T) (w *world, a, b *end, l transport.Listener) {
		w, internet := newWorld(t)
		sv := newServer(t, internet)
		operator := internet.behind("198.51.100.9")
		operator.up.turnsAround = true
		lan := operator.behind("100.64.0.1")
		lan.up.letsAllIn = true
		a, b = newEnd(t, lan, "192.168.1.2", sv), newEnd(t, operator.behind("100.64.0.2"), "192.168.1.3", sv)
		a.opensAPort(lan, sv)
		a.slow = 50 * time.Millisecond // a Mac lays a route for each address
		return w, a, b, pair(t, a, b)
	}
	t.Run("the far end's own address", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w, a, b, l := operator(t)
			la, err := a.dial(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			lb := carries(t, la, l, a.id)
			asks, answers := repeat(la, "a check"), repeat(lb, "its answer")
			bubble.Pass(time.Minute)
			asks()
			answers()
			defer time.AfterFunc(5*time.Second, func() { _ = lb.Close() }).Stop()
			defer repeat(la, "a minute later")()
			for buf := make([]byte, transport.MaxPacketSize); ; {
				n, err := lb.ReadPacket(buf)
				if err != nil {
					t.Fatal("nothing comes in any more")
				}
				if string(buf[:n]) == "a minute later" {
					break
				}
			}
			_ = la.Close()
			_ = lb.Close()
			w.nothingLeft(1, a, b)
		})
	})
	t.Run("the other one where that can't be reached", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w, a, b, l := operator(t)
			_ = l.Close()
			a.restart(&disk{})
			b.restart(&disk{})
			l = pair(t, a, b)
			a.refused = netip.MustParseAddr("100.64.0.2")
			for range 2 { // the second time by the last way
				la, err := a.dial(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				_ = carries(t, la, l, a.id).Close()
				_ = la.Close()
				synctest.Wait()
				a.far = nil
			}
			_ = l.Close()
			w.nothingLeft(1, a, b)
		})
	})
}

func TestNoWayOpens(t *testing.T) {
	tests := map[string]func(t *testing.T, a, b *end){
		"both give every destination another port": nil,
		"the dialing end may not send there":       func(_ *testing.T, a, b *end) { a.refuse = true },
		"the far end may not":                      func(_ *testing.T, a, b *end) { b.refuse = true },
		"the far end has no link for it":           func(_ *testing.T, a, b *end) { b.peers.Set(nil) },
		"no tunnel":                                func(_ *testing.T, a, b *end) { a.far = nil },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, internet := newWorld(t)
				sv := newServer(t, internet)
				one, other := internet.behind("198.51.100.1"), internet.behind("198.51.100.2")
				// Else only the change is in the way.
				one.up.perDestination, other.up.perDestination = change == nil, change == nil
				a, b := newEnd(t, one, "10.1.0.2", sv), newEnd(t, other, "10.2.0.2", sv)
				pair(t, a, b)
				if change != nil {
					change(t, a, b)
				}
				synctest.Wait()
				start := time.Now()
				if _, err := a.dial(context.Background()); err == nil {
					t.Fatal("a way opened")
				}
				if took := time.Since(start); took > tunnelFor {
					t.Errorf("it took %v", took)
				}
				w.nothingLeft(1+len(openOf(b)), a)
				bubble.Pass(punchFor + time.Second)
				w.nothingLeft(1, a, b)
			})
		})
	}
}

func openOf(e *end) (open []*simConn) {
	for _, c := range e.conns {
		select {
		case <-c.closed:
		default:
			open = append(open, c)
		}
	}
	return open
}

// home is two nodes behind strict NATs, and a server.
func home(t *testing.T) (w *world, a, b *end, l transport.Listener) {
	w, internet := newWorld(t)
	sv := newServer(t, internet)
	a = newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", sv)
	b = newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", sv)
	return w, a, b, pair(t, a, b)
}

func TestFailuresSpaceTheAttemptsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, internet := newWorld(t)
		sv := newServer(t, internet)
		one, other := internet.behind("198.51.100.1"), internet.behind("198.51.100.2")
		one.up.perDestination, other.up.perDestination = true, true // the far end answers, and no way opens
		a, b := newEnd(t, one, "10.1.0.2", sv), newEnd(t, other, "10.2.0.2", sv)
		pair(t, a, b)
		fails := func() (attempted bool) {
			before := a.asked
			if _, err := a.dial(context.Background()); err == nil {
				t.Fatal("a way opened")
			}
			return a.asked > before
		}
		wait := firstWait
		for range 7 {
			if !fails() {
				t.Fatalf("not tried again after %v", wait)
			}
			if fails() {
				t.Fatal("tried again at once")
			}
			wait = min(wait, maxWait)
			bubble.Pass(wait - 10*time.Second)
			if fails() {
				t.Fatalf("tried again before %v", wait)
			}
			bubble.Pass(10 * time.Second)
			wait *= 2
		}
		if !fails() {
			t.Fatal("not tried again after the longest wait")
		}
		a.mu.Lock()
		a.network.Local = netip.MustParseAddr("192.168.7.2")
		a.mu.Unlock()
		if !fails() {
			t.Error("not tried at once on another network")
		}
	})
}

// A far end that is off, asleep or on an older map says no for an hour, and
// then is ready.
func TestAFarEndThatCouldNotBeAskedIsAskedAgainSoon(t *testing.T) {
	tests := map[string]func(ctx context.Context) error{
		"it refuses":      func(context.Context) error { return errNoLink },
		"it says nothing": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	}
	for name, unready := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, a, b, l := home(t)
				// Doubled waits would have it asked after 61 minutes, and then after 91.
				ready, asked := time.Now().Add(65*time.Minute), 0
				a.o.Tunnel = courierFunc(func(ctx context.Context, r Request) (Answer, error) {
					asked++
					if time.Now().Before(ready) {
						return Answer{}, unready(ctx)
					}
					return b.Answer(ctx, a.id, r)
				})
				const every = 5 * time.Second // the path layer's
				for {
					la, err := a.dial(context.Background())
					if err == nil {
						lb := carries(t, la, l, a.id)
						_, _ = la.Close(), lb.Close()
						break
					}
					if late := time.Since(ready); late > 2*time.Minute+tunnelFor+every {
						t.Fatalf("no link %v after the far end was ready", late)
					}
					bubble.Pass(every)
				}
				if asked > 40 {
					t.Errorf("asked %d times", asked)
				}
				w.nothingLeft(1, a, b)
			})
		})
	}
}

func TestWithoutATunnelNothingIsCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, b, l := home(t)
		a.far = nil
		if _, err := a.dial(context.Background()); !errors.Is(err, ErrNoTunnel) {
			t.Fatal(err)
		}
		a.far = b
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		_, _ = la.Close(), lb.Close()
	})
}

func TestASecondRequestReplacesTheFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, b, l := home(t)
		first, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		old := carries(t, first, l, a.id)
		second, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, second, l, a.id)
		buf := make([]byte, transport.MaxPacketSize)
		for {
			if _, err := old.ReadPacket(buf); errors.Is(err, net.ErrClosed) {
				break
			}
		}
		_ = old.Close() // must not touch the second
		defer repeat(second, "still here")()
		for {
			n, err := lb.ReadPacket(buf)
			if err != nil {
				t.Fatal(err)
			}
			if string(buf[:n]) == "still here" {
				break
			}
		}
		_, _, _ = first.Close(), second.Close(), lb.Close()
		w.nothingLeft(1, a, b)
	})
}

func TestRequestsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, b, _ := home(t)
		victims := make([]netip.AddrPort, 100)
		for i := range victims {
			victims[i] = netip.AddrPortFrom(netip.AddrFrom4([4]byte{203, 0, 113, byte(i + 1)}), 5000)
		}
		refused := 0
		for range 100 {
			if _, err := b.Answer(context.Background(), a.id, Request{Addrs: victims}); err != nil {
				refused++
			}
		}
		if refused != 100-maxRequests {
			t.Errorf("%d requests taken", 100-refused)
		}
		if n := len(openOf(b)); n != 1 {
			t.Errorf("%d sockets open for one peer", n)
		}
		b.mu.Lock()
		reached := 0
		for _, n := range b.allowed {
			if n > 0 {
				reached++
			}
		}
		b.mu.Unlock()
		if reached != maxOffered {
			t.Errorf("sending to %d addresses", reached)
		}
		bubble.Pass(punchFor + time.Second)
		w.nothingLeft(1, a, b)
		bubble.Pass(requestsPer)
		if _, err := b.Answer(context.Background(), a.id, Request{}); err != nil {
			t.Error("still refused later:", err)
		}
		bubble.Pass(punchFor + time.Second)
	})
}

func TestTheLinkFollowsTheMap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, b, l := home(t)
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		b.peers.Set(nil)
		buf := make([]byte, transport.MaxPacketSize)
		for err = nil; err == nil || errors.Is(err, io.ErrShortBuffer); {
			_, err = lb.ReadPacket(buf)
		}
		if !errors.Is(err, transport.ErrRevoked) {
			t.Errorf("got %v, want revoked", err)
		}
		_, _ = la.Close(), lb.Close()
		w.nothingLeft(1, a, b)
	})
}

func TestClosingTheListenerEndsEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, b, l := home(t)
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		// And an attempt under way.
		other := transporttest.RandomIdentity()
		b.peers.Set([]transport.PeerLink{{Peer: a.id, Verifier: make([]byte, 32)}, {Peer: other, Verifier: make([]byte, 32)}})
		synctest.Wait()
		if _, err := b.Answer(context.Background(), other, Request{}); err != nil {
			t.Fatal(err)
		}
		_ = l.Close()
		if err := lb.WritePacket([]byte("x")); !errors.Is(err, net.ErrClosed) {
			t.Errorf("the link still writes: %v", err)
		}
		if _, err := b.Answer(context.Background(), a.id, Request{}); err == nil {
			t.Error("a closed listener answers")
		}
		_ = la.Close()
		w.nothingLeft(1, a, b)
	})
}

// A stranger that knows both ends' addresses and sends what it can make up.
func TestStrangersChangeNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, internet := newWorld(t)
		sv := newServer(t, internet)
		lanA, lanB := internet.behind("198.51.100.1"), internet.behind("198.51.100.2")
		lanA.up.letsAllIn, lanB.up.letsAllIn = true, true
		a, b := newEnd(t, lanA, "192.168.1.2", sv), newEnd(t, lanB, "192.168.1.3", sv)
		l := pair(t, a, b)
		stranger := internet.listen("203.0.113.66", nil)
		defer func() { _ = stranger.Close() }()
		junk := udp.New(udp.Options{})
		secret := bytes.Repeat([]byte{7}, 32)
		stop := make(chan struct{})
		go func() {
			for {
				w.mu.Lock()
				ports := w.port
				w.mu.Unlock()
				for p := uint16(40001); p <= ports; p++ {
					for _, at := range []netip.Addr{lanA.up.addr, lanB.up.addr} {
						to := netip.AddrPortFrom(at, p)
						_ = stranger.WriteBatch([][]byte{junk.NewAsker(secret).Question(to), junk.Unasked(secret), make([]byte, 100), {1}}, net.UDPAddrFromAddrPort(to))
					}
				}
				select {
				case <-stop:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		}()
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		close(stop)
		synctest.Wait()
		if n := len(stranger.queue); n != 0 {
			t.Errorf("the stranger got %d packets", n)
		}
		if got := addrPort(la.RemoteAddr()).Addr(); got != lanB.up.addr {
			t.Errorf("the link goes to %v", got)
		}
		_, _ = la.Close(), lb.Close()
		w.nothingLeft(2, a, b)
	})
}

// The secret proven again and again from an address, by a copy: it is asked there no
// more often than the far end's own addresses are.
func TestACopyOfAPacketIsNoWayToFloodAnybody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, internet := newWorld(t)
		a := newEnd(t, internet, "192.0.2.10", nil)
		victim := internet.listen("203.0.113.66", nil)
		defer func() { _ = victim.Close() }()
		var packet []byte
		a.o.Tunnel = courierFunc(func(_ context.Context, r Request) (Answer, error) {
			packet = a.udp.Unasked(r.Secret[:])
			go func() {
				for range 5000 {
					a.conns[0].receive(victim.addr, packet)
					bubble.Sleep(time.Millisecond)
				}
			}()
			return Answer{}, nil
		})
		if _, err := a.dial(context.Background()); err == nil {
			t.Fatal("a way opened")
		}
		if n := len(victim.queue); n == 0 || n > 45 { // 6 s, at least 150 ms apart
			t.Errorf("%d packets went there", n)
		}
	})
}

func TestACancelledDialLeavesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, a, b, l := home(t)
		b.slow = 5 * time.Second
		for _, after := range []time.Duration{0, 10 * time.Millisecond, 50 * time.Millisecond, 200 * time.Millisecond} {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(after, cancel)
			if _, err := a.dial(ctx); err == nil {
				t.Fatal("a way opened")
			}
		}
		w.nothingLeft(1+len(openOf(b)), a)
		b.slow = 0
		bubble.Pass(4*5*time.Second + punchFor)
		w.nothingLeft(1, a, b)
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal("counted as failed: ", err)
		}
		lb := carries(t, la, l, a.id)
		_, _ = la.Close(), lb.Close()
	})
}

func TestAnAttemptEndsWithItsReason(t *testing.T) {
	tests := map[string]func(b *end, l transport.Listener){
		"the listener closes":     func(_ *end, l transport.Listener) { _ = l.Close() },
		"the peer leaves the map": func(b *end, _ transport.Listener) { b.peers.Set(nil) },
	}
	for name, finish := range tests {
		for _, during := range []time.Duration{10 * time.Millisecond, 50 * time.Millisecond, time.Second, 4 * time.Second} { // the socket, the questions, Allow, the packets
			t.Run(name+" after "+during.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					w, a, b, l := home(t)
					b.slow = 2 * time.Second
					open := b.o.Listen
					b.o.Listen = func(ctx context.Context, port uint16) (transport.BatchConn, error) {
						bubble.Sleep(20 * time.Millisecond)
						return open(ctx, port)
					}
					go func() {
						_, _ = b.Answer(context.Background(), a.id, Request{Addrs: []netip.AddrPort{netip.MustParseAddrPort("203.0.113.1:5000")}})
					}()
					bubble.Pass(during)
					finish(b, l)
					bubble.Pass(askTimes*askEvery + b.slow)
					w.nothingLeft(1, a, b)
				})
			})
		}
	}
}

func TestOffered(t *testing.T) {
	var in []netip.AddrPort
	for _, s := range []string{"127.0.0.1:5000", "0.0.0.0:5000", "224.0.0.1:5000", "255.255.255.255:5000", "[2001:db8::1]:5000", "192.0.2.1:0", "[::ffff:192.0.2.1]:5000", "192.0.2.1:5000", "10.0.0.1:5000"} {
		in = append(in, netip.MustParseAddrPort(s))
	}
	got := offered(append(in, netip.AddrPort{}))
	if len(got) != 2 || got[0] != netip.MustParseAddrPort("192.0.2.1:5000") || got[1] != netip.MustParseAddrPort("10.0.0.1:5000") {
		t.Errorf("got %v", got)
	}
}
