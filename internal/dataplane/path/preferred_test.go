package path_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// preferFabric is a wall-clock fabric whose fallback links try their
// preferred endpoint every 20–100 ms and move to it after 100 ms up.
func preferFabric(t *testing.T, f *fabric) *fabric {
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
	a := f.node(from)
	link := path.Link{Node: id(to)}
	for i, name := range transports {
		addr := to + "/" + string(rune('0'+i))
		secret := f.listenFor(to, addr, from)
		link.Endpoints = append(link.Endpoints, path.Endpoint{
			Transport: name,
			Dialer:    silenceable{f: f, from: from, to: addr},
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
// if none is active), and how many there are.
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
// records when each arrives at to. stop returns the longest gap between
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

// A link that fell back to its second endpoint returns to the first once
// that answers again: a link to it comes up while the fallback still
// carries traffic, traffic moves over, and the fallback closes at both
// ends. Traffic both ways goes on throughout, whichever end dials (the
// dialer leads, or follows).
func TestALinkReturnsToItsPreferredEndpoint(t *testing.T) {
	for _, dialer := range []string{"A", "B"} { // A has the lower id: A leads
		t.Run(dialer+" dials", func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				f = preferFabric(t, f)
				f.add("A", "B")
				other := map[string]string{"A": "B", "B": "A"}[dialer]
				f.dialEndpoints(dialer, other, "first", "second")
				a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
				toB := a.endpoint(t, "B")
				got := keepSending(t, a, b, toB, "hello")
				keepSending(t, b, a, got.ep, "back")

				f.silence(dialer, other+"/0", true)
				eventually(t, "the link falls back to the second endpoint", func() bool {
					active, _ := f.links(dialer, other)
					return active == 1
				})
				keepSending(t, a, b, toB, "on the fallback")
				keepSending(t, b, a, got.ep, "back on the fallback")

				ab, ba := startFlow(t, a, b, toB), startFlow(t, b, a, got.ep)
				time.Sleep(50 * time.Millisecond)
				ab.mark()
				ba.mark()
				f.silence(dialer, other+"/0", false)
				start := time.Now()
				eventually(t, "the link returns to the first endpoint", func() bool {
					active, _ := f.links(dialer, other)
					return active == 0
				})
				returned := time.Since(start)
				eventually(t, "the fallback link closes at both ends", func() bool {
					_, here := f.links(dialer, other)
					_, there := f.links(other, dialer)
					return here == 1 && there == 1
				})
				time.Sleep(50 * time.Millisecond)
				ab.stop()
				ba.stop()
				// Fast options: a link silent under traffic closes within
				// 220 ms, so a gap that long means a break before the make.
				if g, h := ab.longestGap(), ba.longestGap(); g > 150*time.Millisecond || h > 150*time.Millisecond {
					t.Fatalf("traffic stopped for %v (A to B) and %v (B to A) during the move, want under 150 ms", g, h)
				}
				if _, there := f.links(other, dialer); there != 1 {
					t.Fatalf("%s keeps %d links to %s", other, there, dialer)
				}
				t.Logf("back on the first endpoint %v after it answered again", returned)
			})
		})
	}
}

// Endpoints of the link's own transport aren't dialed beside it: they may
// share a listener and the link's credential at the far end, which keeps
// one link per credential, so the two would fight over it.
func TestALinkDoesNotRaceAnEndpointOfItsOwnTransport(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f = preferFabric(t, f)
		f.add("A", "B")
		f.dialEndpoints("A", "B", "same", "same")
		f.silence("A", "B/0", true)
		eventually(t, "the link falls back to the second endpoint", func() bool {
			active, _ := f.links("A", "B")
			return active == 1
		})
		f.silence("A", "B/0", false)
		// Ten rounds of PreferRetry at its top, plus PreferProof.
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
		f.silence("A", "B/0", true)
		eventually(t, "the link falls back to the second endpoint", func() bool {
			active, _ := f.links("A", "B")
			return active == 1
		})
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
		time.Sleep(300 * time.Millisecond)
		if active, count := f.links("A", "B"); active != 1 || count != 2 {
			t.Fatalf("A's links to B: %d, the active one on endpoint %d; want two, the fallback active", count, active)
		}
	})
}
