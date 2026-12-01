package path_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// preferFabric is a wall-clock fabric whose fallback links try their
// preferred endpoint every 20–100 ms (±25 %) and move to it after 100 ms
// up.
func preferFabric(f *fabric) *fabric {
	f.opts.PreferRetry = path.Range{Min: 20 * time.Millisecond, Max: 100 * time.Millisecond}
	f.opts.PreferProof = 100 * time.Millisecond
	return f
}

// dialEndpoints makes from keep a link to to over endpoints of the given
// transports, in that order. As with real transports, each endpoint has a
// listener and a credential of its own: a listener keeps one link per
// credential. Each endpoint's links are silenced apart: silence(from,
// to+"/"+i) for the i-th.
func (f *fabric) dialEndpoints(from, to string, transports ...string) {
	f.t.Helper()
	f.dialEndpointsWith(from, to, nil, transports...)
}

// dialEndpointsWith is dialEndpoints with dialers of its own for some
// endpoints, by index.
func (f *fabric) dialEndpointsWith(from, to string, dialers map[int]transport.Dialer, transports ...string) {
	f.t.Helper()
	a := f.node(from)
	link := path.Link{Node: id(to)}
	for i, name := range transports {
		addr := to + "/" + string(rune('0'+i))
		secret := f.listenFor(to, addr, from)
		var d transport.Dialer = silenceable{f: f, from: from, to: addr}
		if dialers[i] != nil {
			d = dialers[i]
		}
		link.Endpoints = append(link.Endpoints, path.Endpoint{
			Transport: name,
			Dialer:    d,
			Address:   addr,
			Config:    transport.DialConfig{Credential: secret},
		})
	}
	a.table.Links = append(a.table.Links, link)
	a.Update(a.table)
	f.waitUp(from, to)
}

// listenFor starts another listener of node at at addr, which accepts from
// alone, and returns from's secret for it.
func (f *fabric) listenFor(at, addr, from string) []byte {
	f.t.Helper()
	n := f.node(at)
	secret := []byte("secret " + from + ">" + addr)
	peers := transport.NewPeerTable(transport.PeerLink{Peer: transport.Identity{Node: id(from)}, Verifier: secret})
	l, err := f.tr.Listen(context.Background(), transport.ListenConfig{Address: addr}, transport.Admission{Peers: peers})
	if err != nil {
		f.t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = n.Serve(memory.Name, l)
	}()
	f.t.Cleanup(func() {
		_ = l.Close()
		<-served
	})
	return secret
}

// links are at's links to of: the endpoint index of the active one (-2
// if none is active), and how many there are. Accepted links all have
// endpoint -1.
func (f *fabric) links(at, of string) (active, count int) {
	s, _ := f.neighbor(at, of)
	active = -2
	for _, l := range s.Links {
		if l.Active {
			active = l.Endpoint
		}
	}
	return active, len(s.Links)
}

// flow sends a message from from to ep every 2 ms until stopped, and
// records when each arrives at to; longestGap is the longest gap between
// arrivals since mark was last called.
type flow struct {
	mu     sync.Mutex
	marked bool
	last   time.Time
	gap    time.Duration
	quit   chan struct{}
	wg     sync.WaitGroup
}

func startFlow(t *testing.T, from, to *rawBind, ep conn.Endpoint) *flow {
	fl := &flow{quit: make(chan struct{})}
	fl.wg.Add(2)
	go func() {
		defer fl.wg.Done()
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-fl.quit:
				return
			case <-tick.C:
				_ = from.Send([][]byte{wgMsg("flow")}, ep)
			}
		}
	}()
	go func() {
		defer fl.wg.Done()
		for {
			select {
			case <-fl.quit:
				return
			case r := <-to.got:
				if tagOf(r.msg) != "flow" {
					continue
				}
				now := time.Now()
				fl.mu.Lock()
				if fl.marked && !fl.last.IsZero() {
					fl.gap = max(fl.gap, now.Sub(fl.last))
				}
				fl.last = now
				fl.mu.Unlock()
			}
		}
	}()
	t.Cleanup(fl.stop)
	return fl
}

// mark starts measuring gaps from the next arrival on.
func (fl *flow) mark() {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	fl.marked, fl.last, fl.gap = true, time.Time{}, 0
}

// flowing reports whether a message arrived since mark.
func (fl *flow) flowing() bool {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return !fl.last.IsZero()
}

func (fl *flow) stop() {
	select {
	case <-fl.quit:
	default:
		close(fl.quit)
	}
	fl.wg.Wait()
}

func (fl *flow) longestGap() time.Duration {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return fl.gap
}

// fallBack makes dialer's link to other fall back from its first
// endpoint to its second.
func (f *fabric) fallBack(dialer, other string) {
	f.t.Helper()
	f.silence(dialer, other+"/0", true)
	eventually(f.t, "the link falls back to the second endpoint", func() bool {
		active, _ := f.links(dialer, other)
		return active == 1
	})
}

// activeIsNewest reports whether at's active link to of is its youngest,
// among two or more open ones.
func (f *fabric) activeIsNewest(at, of string) bool {
	s, _ := f.neighbor(at, of)
	if len(s.Links) < 2 {
		return false
	}
	var active *path.LinkStatus
	for i := range s.Links {
		if s.Links[i].Active {
			active = &s.Links[i]
		}
	}
	if active == nil || !active.Up {
		return false
	}
	for _, l := range s.Links {
		if l.Up && l.UpFor < active.UpFor {
			return false
		}
	}
	return true
}

// A link that fell back to its second endpoint returns to the first once
// that answers again: a link to it comes up while the fallback still
// carries traffic, both ends move their traffic to it while the fallback
// is still open (make before break), and the fallback closes at both ends.
// Traffic both ways goes on throughout, whichever end dials (the dialer
// leads, or follows), and the neighbor counts as up since the fallback
// came up.
func TestALinkReturnsToItsPreferredEndpoint(t *testing.T) {
	for _, dialer := range []string{"A", "B"} { // A has the lower id: A leads
		t.Run(dialer+" dials", func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				f = preferFabric(f)
				f.add("A", "B")
				other := map[string]string{"A": "B", "B": "A"}[dialer]
				f.dialEndpoints(dialer, other, "first", "second")
				a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
				toB := a.endpoint(t, "B")
				got := keepSending(t, a, b, toB, "hello")
				keepSending(t, b, a, got.ep, "back")

				f.fallBack(dialer, other)
				keepSending(t, a, b, toB, "on the fallback")
				keepSending(t, b, a, got.ep, "back on the fallback")

				ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
				ab.mark()
				ba.mark()
				eventually(t, "both flows arrive", func() bool { return ab.flowing() && ba.flowing() })
				before, _ := f.neighbor(dialer, other)
				t0 := time.Now()
				f.silence(dialer, other+"/0", false)
				start := time.Now()
				// Break before make, or a follower left sending on the
				// fallback, fails here: both ends must send on the new link
				// while the fallback is still open at both.
				eventually(t, "both ends send on the new link while the fallback is open at both", func() bool {
					active, here := f.links(dialer, other)
					return active == 0 && here == 2 && f.activeIsNewest(other, dialer)
				})
				returned := time.Since(start)
				// Whatever still went over the fallback is lost from here on.
				f.silence(dialer, other+"/1", true)
				elapsed := time.Since(t0)
				if s, _ := f.neighbor(dialer, other); s.UpFor < before.UpFor+elapsed {
					t.Errorf("%s counts %s up for %v after the move, want at least %v: the move restarted it", dialer, other, s.UpFor, before.UpFor+elapsed)
				}
				eventually(t, "the fallback link closes at both ends", func() bool {
					_, here := f.links(dialer, other)
					_, there := f.links(other, dialer)
					return here == 1 && there == 1
				})
				ab.stop()
				ba.stop()
				// Fast options: a link silent under traffic closes within
				// 220 ms, so a gap that long means traffic stayed on the
				// fallback after both ends had moved.
				if g, h := ab.longestGap(), ba.longestGap(); g > 150*time.Millisecond || h > 150*time.Millisecond {
					t.Fatalf("traffic stopped for %v (A to B) and %v (B to A) during the move, want under 150 ms", g, h)
				}
				t.Logf("both ends on the first endpoint %v after it answered again", returned)
			})
		})
	}
}

// If the new link dies while the fallback waits out its grace, the
// fallback, still open, takes the traffic back: it is never closed.
func TestALinkKeepsItsFallbackWhenTheNewLinkDiesDuringTheMove(t *testing.T) {
	for _, dialer := range []string{"A", "B"} {
		t.Run(dialer+" dials", func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				f = preferFabric(f)
				f.add("A", "B")
				other := map[string]string{"A": "B", "B": "A"}[dialer]
				f.dialEndpoints(dialer, other, "first", "second")
				a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
				toB := a.endpoint(t, "B")
				got := keepSending(t, a, b, toB, "hello")
				f.fallBack(dialer, other)
				keepSending(t, a, b, toB, "on the fallback")
				keepSending(t, b, a, got.ep, "back on the fallback")
				ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)

				fallbackSince := time.Now()
				f.silence(dialer, other+"/0", false)
				eventually(t, "the link moves to the first endpoint", func() bool {
					active, _ := f.links(dialer, other)
					return active == 0
				})
				f.silence(dialer, other+"/0", true)
				eventually(t, "the fallback carries the traffic again", func() bool {
					active, _ := f.links(dialer, other)
					return active == 1
				})
				ab.mark()
				ba.mark()
				// Past the grace, when a fallback that was let go would
				// have closed.
				time.Sleep(1200 * time.Millisecond)
				e := time.Since(fallbackSince)
				s, _ := f.neighbor(dialer, other)
				for _, l := range s.Links {
					if l.Endpoint == 1 && (!l.Active || l.UpFor < e) {
						t.Fatalf("%s's link on the fallback: active %v, up for %v; want the one that was up before the move (%v)", dialer, l.Active, l.UpFor, e)
					}
				}
				if active, _ := f.links(dialer, other); active != 1 {
					t.Fatalf("%s's active link is on endpoint %d, want the fallback", dialer, active)
				}
				ab.stop()
				ba.stop()
				if g, h := ab.longestGap(), ba.longestGap(); g > 150*time.Millisecond || h > 150*time.Millisecond {
					t.Fatalf("traffic stopped for %v (A to B) and %v (B to A) on the fallback, want under 150 ms", g, h)
				}
			})
		})
	}
}

// If the fallback dies while a link to the first endpoint is up but still
// on probation, that link takes over at once instead of being dropped.
func TestAPreferredLinkOnProbationTakesOverWhenTheFallbackDies(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f.opts.PreferRetry = path.Range{Min: 20 * time.Millisecond, Max: 20 * time.Millisecond}
		f.opts.PreferProof = time.Hour
		f.add("A", "B")
		f.dialEndpoints("A", "B", "first", "second")
		f.fallBack("A", "B")
		f.silence("A", "B/0", false)
		var upAt time.Time
		eventually(t, "a link to the first endpoint comes up beside the fallback", func() bool {
			s, _ := f.neighbor("A", "B")
			for _, l := range s.Links {
				if l.Endpoint == 0 && l.Up {
					upAt = time.Now()
					return true
				}
			}
			return false
		})
		f.silence("A", "B/1", true)
		eventually(t, "the link on the first endpoint is active, alone", func() bool {
			active, count := f.links("A", "B")
			return active == 0 && count == 1
		})
		e := time.Since(upAt)
		s, _ := f.neighbor("A", "B")
		if l := s.Links[0]; l.UpFor < e {
			t.Fatalf("the active link has been up for %v, want the one on probation, up for at least %v", l.UpFor, e)
		}
	})
}

// Endpoints of the link's own transport aren't dialed beside it: they may
// share a listener and the link's credential at the far end, which keeps
// one link per credential, so the two would fight over it.
func TestALinkDoesNotRaceAnEndpointOfItsOwnTransport(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f = preferFabric(f)
		f.add("A", "B")
		f.dialEndpoints("A", "B", "same", "same")
		f.fallBack("A", "B")
		f.silence("A", "B/0", false)
		// Eight rounds of PreferRetry at its top (jittered), plus
		// PreferProof.
		time.Sleep(time.Second + 100*time.Millisecond)
		if active, count := f.links("A", "B"); active != 1 || count != 1 {
			t.Fatalf("A's links to B: %d, the active one on endpoint %d; want one, on endpoint 1", count, active)
		}
	})
}

// A first endpoint that answers but dies before PreferProof takes no
// traffic: the fallback stays, and the next round tries again.
func TestAPreferredEndpointMustStayUpBeforeTrafficMoves(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f.opts.PreferRetry = path.Range{Min: 20 * time.Millisecond, Max: 20 * time.Millisecond}
		f.opts.PreferProof = time.Hour
		f.add("A", "B")
		f.dialEndpoints("A", "B", "first", "second")
		f.fallBack("A", "B")
		f.silence("A", "B/0", false)
		eventually(t, "a link to the first endpoint comes up beside the fallback", func() bool {
			s, _ := f.neighbor("A", "B")
			for _, l := range s.Links {
				if l.Endpoint == 0 && l.Up {
					return true
				}
			}
			return false
		})
		// Long enough for a link with no proof to have been moved to.
		time.Sleep(300 * time.Millisecond)
		if active, count := f.links("A", "B"); active != 1 || count != 2 {
			t.Fatalf("A's links to B: %d, the active one on endpoint %d; want two, the fallback active", count, active)
		}
	})
}

// A link that moved to the first endpoint and died soon after (as when a
// censor lets probes through but kills bulk traffic) is replaced through
// the fallback, and the next return waits out a penalty of
// PreferRetry.Max instead of PreferRetry.Min, so the link doesn't swing
// between the two.
func TestAMoveThatDiesYoungDelaysTheNextReturn(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f.opts.PreferRetry = path.Range{Min: 20 * time.Millisecond, Max: time.Second}
		f.opts.PreferProof = 200 * time.Millisecond // young: under 2 s
		f.add("A", "B")
		f.dialEndpoints("A", "B", "first", "second")
		f.fallBack("A", "B")
		f.silence("A", "B/0", false)
		eventually(t, "the link moves to the first endpoint, the fallback closed", func() bool {
			active, count := f.links("A", "B")
			return active == 0 && count == 1
		})
		f.silence("A", "B/0", true)
		eventually(t, "the moved link closes", func() bool {
			s, _ := f.neighbor("A", "B")
			for _, l := range s.Links {
				if l.Endpoint == 0 {
					return false
				}
			}
			return true
		})
		f.silence("A", "B/0", false)
		died := time.Now()
		eventually(t, "the link is back on the first endpoint", func() bool {
			active, _ := f.links("A", "B")
			return active == 0
		})
		// The penalty's 1 s, less its jitter, plus PreferProof.
		if back := time.Since(died); back < 900*time.Millisecond {
			t.Fatalf("back on the first endpoint %v after the moved link died young, want at least 900 ms", back)
		}
	})
}

// countingDialer records when it is asked to dial, and refuses.
type countingDialer struct {
	mu sync.Mutex
	at []time.Time
}

func (d *countingDialer) Dial(context.Context, string, transport.DialConfig) (transport.Link, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.at = append(d.at, time.Now())
	return nil, errors.New("refused")
}

func (d *countingDialer) times() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.at)
}

// Background dials of a preferred endpoint keep no fixed rhythm: each
// wait is spread by ±25 %, so a censor watching a blocked endpoint can't
// match a device by the period of its attempts.
func TestPreferredEndpointAttemptsAreJittered(t *testing.T) {
	f := newFabric(t, memory.Datagram)
	f.opts.PreferRetry = path.Range{Min: 40 * time.Millisecond, Max: 40 * time.Millisecond}
	f.add("A", "B")
	refuser := &countingDialer{}
	f.dialEndpointsWith("A", "B", map[int]transport.Dialer{0: refuser}, "first", "second")
	eventually(t, "16 background dials of the first endpoint", func() bool {
		return len(refuser.times()) >= 17
	})
	at := refuser.times()[1:17] // the first is the dial loop's own
	shortest, longest := time.Hour, time.Duration(0)
	for i := 1; i < len(at); i++ {
		d := at[i].Sub(at[i-1])
		shortest, longest = min(shortest, d), max(longest, d)
	}
	if shortest < 25*time.Millisecond {
		t.Errorf("attempts %v apart, want at least 30 ms (40 ms less a quarter)", shortest)
	}
	if longest-shortest < 8*time.Millisecond {
		t.Errorf("attempts %v to %v apart: no jitter", shortest, longest)
	}
}
