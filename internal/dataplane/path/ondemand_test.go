package path_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

const quietAfter = 3 * time.Minute // path's

// pairOnDemand: A and B reach each other by a link A dials on demand and, after
// it, through S.
type pairOnDemand struct {
	*fabric
	a, b     *rawBind
	toA, toB conn.Endpoint
}

// asking is a dialer that asks the far end through the Bind first, as p2p does.
type asking struct {
	silenceable
	ask func() error
}

func (d *asking) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	if err := d.ask(); err != nil {
		return nil, err
	}
	return d.silenceable.Dial(ctx, endpoint, cfg)
}

func (d *asking) DialTimeout() time.Duration { return path.DefaultDialTimeout }

func newPairOnDemand(t *testing.T, f *fabric) *pairOnDemand {
	p := &pairOnDemand{fabric: f}
	f.add("A", "B", "S")
	f.dial("A", "S")
	f.dial("B", "S")
	f.route("S", "A", "A")
	f.route("S", "B", "B")
	secret := f.accept("B", "A", transport.SpaceID{})
	n := f.node("A")
	n.table.Links = append(n.table.Links, path.Link{Node: id("B"), Suspends: true, Endpoints: []path.Endpoint{{
		Transport: memory.Name, Dialer: &asking{silenceable{f: f, from: "A", to: "B"}, func() error { return p.a.Send([][]byte{wgMsg("asked")}, p.toB) }}, Address: "B",
		Config: transport.DialConfig{Credential: secret},
	}}})
	n.Update(n.table)
	p.a, p.b = f.bind("A", peer("B", "B", "S")), f.bind("B", peer("A", "A", "S"))
	p.toA, p.toB = p.b.endpoint(t, "A"), p.a.endpoint(t, "B")
	return p
}

func (p *pairOnDemand) linked() bool { return p.isUp("A", "B") && p.isUp("B", "A") }

// Two nodes with nothing to say have no link, whatever WireGuard says of its own;
// what either sends first goes through the relay at once and brings the link up,
// and the link ends when both are quiet.
func TestALinkOnDemandIsThereWhileThereIsTraffic(t *testing.T) {
	for _, first := range []string{"A", "B"} {
		t.Run(first+" speaks first", func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				p := newPairOnDemand(t, f)
				from, to, ep := p.a, p.b, p.toB
				if first == "B" {
					from, to, ep = p.b, p.a, p.toA
				}
				for round := range 2 {
					keepalive := make([]byte, 32)
					keepalive[0] = 4
					during(10*time.Minute, func() {
						if time.Now().Second() == 0 {
							from.sendWG(t, ep, keepalive)
							to.await(t, string(keepalive))
						}
					})
					if n := len(f.dials("A", "B")); n != round || p.linked() {
						t.Fatalf("nothing to say: %d links dialed (up: %v), want %d", n, p.linked(), round)
					}

					from.send(t, ep, "hello")
					sent := time.Now()
					to.await(t, "hello")
					if waited := time.Since(sent); waited > 0 {
						t.Fatalf("the first message waited %v for the link", waited)
					}
					f.until("the link is up", p.linked)

					during(2*quietAfter, func() {
						if time.Now().Second()%50 == 0 {
							from.send(t, ep, "more")
							to.send(t, to.await(t, "more").ep, "answer")
							ep = from.await(t, "answer").ep // as WireGuard does
						}
					})
					if n := len(f.dials("A", "B")); n != round+1 || !p.linked() {
						t.Fatalf("under traffic: %d links dialed (up: %v), want %d and up", n, p.linked(), round+1)
					}
					if a, b := p.a.current("B"), p.b.current("A"); a != "B" || b != "A" {
						t.Fatalf("the traffic goes through %s and %s, want the link", a, b)
					}
				}
			})
		})
	}
}

// Without a first hop WireGuard has no session for long: its handshake is all there is
// to see of the traffic.
func TestAHandshakeWithNoWayOutWakesALinkOnDemand(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		initiation := make([]byte, 148)
		initiation[0] = 1
		f.until("the relay's link is up", func() bool { return f.isUp("A", "S") })
		p.a.sendWG(t, p.toB, initiation)
		during(time.Minute, func() {})
		if n := len(f.dials("A", "B")); n != 0 {
			t.Fatalf("%d dials for a handshake by the relay", n)
		}
		f.silence("A", "S", true)
		f.silence("S", "A", true)
		f.until("the relay is gone", func() bool { return !f.isUp("A", "S") })
		during(time.Minute, func() {})
		if n := len(f.dials("A", "B")); n != 0 {
			t.Fatalf("%d dials with nothing to say", n)
		}
		during(20*time.Second, func() { // as WireGuard does, over and over
			if time.Now().Second()%5 == 0 {
				_ = p.a.Send([][]byte{initiation}, p.toB)
			}
		})
		if !p.linked() {
			t.Fatal("no link for a handshake with no way out")
		}
	})
}

// The dials go on only while there is traffic, whether no way opens or the link dies.
// What a dial itself has to say to the far end is none.
func TestALinkOnDemandThatFailsIsLeftAlone(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		left := func(when string) {
			t.Helper()
			f.silence("A", "B", true)
			f.silence("B", "A", true)
			dials := len(f.dials("A", "B"))
			during(quietAfter/2, func() { p.a.send(t, p.toB, "hello") })
			under := len(f.dials("A", "B"))
			if under < dials+2 {
				t.Fatalf("%s: %d dials under traffic, want more", when, under-dials)
			}
			during(10*time.Minute, func() {})
			if n := len(f.dials("A", "B")); n > under+1 { // one may have been waiting
				t.Fatalf("%s: %d dials more with nothing to say", when, n-under)
			}
		}
		left("no way")
		f.silence("A", "B", false)
		f.silence("B", "A", false)
		p.a.send(t, p.toB, "hello")
		f.until("the link is up", p.linked)
		f.silence("A", "B", true)
		f.silence("B", "A", true)
		dials := len(f.dials("A", "B"))
		during(10*time.Minute, func() {})
		if n := len(f.dials("A", "B")); n != dials {
			t.Fatalf("a link that died with nothing to say was dialed %d times", n-dials)
		}
	})
}

// shows is what the status tells of A's link to B.
func (p *pairOnDemand) shows() string {
	n, _ := p.neighbor("A", "B")
	switch {
	case n.Up && !n.Suspended && !n.Dialing && !n.NeverUsed:
		return "up"
	case n.NeverUsed && !n.Up && !n.Suspended && !n.Dialing:
		return "never used"
	case n.Dialing && !n.Up && !n.NeverUsed:
		return "dialing"
	case n.Suspended && !n.Up && !n.NeverUsed:
		return "suspended"
	case n.LastFailure != "" && !n.Up && !n.NeverUsed:
		return "failed"
	}
	return fmt.Sprintf("%+v", n)
}

func TestALinkSaysWhereItStands(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		f.waitUp("A", "S")
		want := func(when, state string) {
			t.Helper()
			synctest.Wait()
			if got := p.shows(); got != state {
				t.Fatalf("%s: %s, want %s", when, got, state)
			}
		}
		speak := func() { p.a.send(t, p.toB, "hello") }
		pass(time.Hour)
		want("after the start", "never used")
		f.node("A").Moved(false)
		f.node("A").Moved(true)
		f.waitUp("A", "S")
		want("on another network", "never used")

		f.silence("A", "B", true)
		speak()
		want("from the first packet on", "dialing")
		f.node("A").Moved(false)
		synctest.Wait()
		if n, _ := p.neighbor("A", "B"); n.Dialing || n.NeverUsed || n.Suspended {
			t.Fatalf("without a network: %+v", n)
		}
		f.node("A").Moved(true)
		want("with a network again", "dialing")
		f.silence("A", "B", false)
		f.until("the link is up", p.linked)
		want("answered", "up")

		pass(quietAfter)
		f.until("the link is closed", func() bool { return !p.linked() })
		want("with nothing to say", "suspended")
		pass(time.Hour)
		want("an hour later", "suspended")
		f.silence("A", "B", true)
		speak()
		want("woken", "dialing")
		pass(2 * path.DefaultDialTimeout)
		want("unanswered", "failed")
	})
}

func TestALinkThatFailedIsNotNew(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		f.waitUp("A", "S")
		f.silence("A", "B", true)
		for range 2 {
			p.a.send(t, p.toB, "hello")
			pass(path.DefaultDialTimeout + time.Second)
			during(time.Minute, func() {
				if got := p.shows(); got != "failed" {
					t.Fatalf("after its first dial failed: %s", got)
				}
			})
		}

		n := f.node("A")
		n.table.Links = slices.Clone(n.table.Links)
		b := &n.table.Links[len(n.table.Links)-1]
		b.Endpoints = slices.Clone(b.Endpoints)
		b.Endpoints[0].Address = "elsewhere"
		n.Update(n.table)
		synctest.Wait()
		if got := p.shows(); got != "never used" {
			t.Fatalf("at a new endpoint: %s", got)
		}
	})
}

// A link whose endpoints were just picked is being dialed, whatever became of it before.
func TestAPickedEndpointIsDialedAfresh(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		n := p.node("P")
		p.arrives("hello")
		p.silent(true)
		p.p.send(t, p.toX, "hello")
		during(time.Minute, func() {
			if s, _ := p.neighbor("P", "S1"); s.Dialing {
				t.Fatalf("a broken link: %+v", s)
			}
		})
		if s, _ := p.neighbor("P", "S1"); s.Up || s.LastFailure == "" {
			t.Fatalf("dead: %+v", s)
		}
		n.TryPreferred(id("S1"))
		n.Update(n.table)
		synctest.Wait()
		if s, _ := p.neighbor("P", "S1"); !s.Dialing {
			t.Fatalf("just picked: %+v", s)
		}
		pass(path.DefaultDialTimeout + step)
		if s, _ := p.neighbor("P", "S1"); s.Dialing || s.NeverUsed || s.Up {
			t.Fatalf("no answer to the pick: %+v", s)
		}
	})
}
