package path_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// refresh returns how long a refresh at a node took.
func (f *fabric) refresh(at string) time.Duration {
	start := time.Now()
	<-f.node(at).Refresh()
	return time.Since(start)
}

func (p *phone) up() bool { return p.isUp("P", "S1") && p.isUp("P", "S2") }

func TestARefreshWakesALinkAtRest(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.untilSuspended()
		pass(time.Second) // the goodbyes are answered
		frames, dialed := p.frames.Load(), p.dialed()
		if took := p.refresh("S1"); took > atOnce || p.frames.Load() != frames || !p.suspended() {
			t.Fatalf("at the end that can't dial it took %v and sent %d frames", took, p.frames.Load()-frames)
		}
		if took := p.refresh("P"); took > atOnce || !p.up() || p.dialed() != dialed+2 {
			t.Fatalf("after %v: up %v, %d dials", took, p.up(), p.dialed()-dialed)
		}
		during(quietAfter-10*time.Second, func() {})
		if !p.up() {
			t.Fatal("it rests sooner than after a packet")
		}
		p.until("the links rest again", p.suspended)
		if n := p.dialed() - dialed; n != 2 {
			t.Fatalf("%d dials", n)
		}
	})
}

// A link that rests until a packet comes doesn't look at rest once a refresh finds its far
// end dead.
func TestARefreshShowsThatAServerAtRestIsDead(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.untilSuspended()
		p.silent(true)
		if took := p.refresh("P"); took > path.DefaultDialTimeout+time.Second {
			t.Errorf("it took %v", took)
		}
		for _, s := range servers {
			if n, _ := p.neighbor("P", s); n.State != path.Down || n.LastFailure != path.FailureNoAnswer {
				t.Errorf("%s: %+v, want it down", s, n)
			}
		}
	})
}

func TestARefreshDialsALinkThatFailedWithoutItsWait(t *testing.T) {
	for name, interval := range map[string]time.Duration{"backing off": 0, "with a RedialInterval": time.Hour} {
		t.Run(name, func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				f.opts.RedialInterval = interval
				f.add("A", "B")
				f.dial("A", "B")
				f.silence("A", "B", true)
				f.node("A").Moved(true)
				dials := func() int { return len(f.dials("A", "B")) }
				waiting := func() { // for the next try, as long as it ever does
					t.Helper()
					if interval == 0 {
						pass(2 * time.Minute)
						n := dials()
						f.until("the next dial has failed", func() bool { return dials() > n })
					} else {
						pass(path.DefaultDialTimeout)
					}
					pass(step)
				}
				waiting()

				before, start := dials(), time.Now()
				var known []<-chan struct{}
				for range 20 {
					known = append(known, f.node("A").Refresh())
					pass(step / 2)
				}
				for _, k := range known {
					<-k
				}
				if took := time.Since(start); dials() != before+1 || took > path.DefaultDialTimeout+time.Second {
					t.Fatalf("%d dials in %v", dials()-before, took)
				}
				pass(3 * time.Second) // under the longest wait, over the first ones
				if n := dials() - before; n != 1 {
					t.Fatalf("the short waits start over: %d dials", n)
				}

				waiting()
				f.silence("A", "B", false)
				if took := f.refresh("A"); took > atOnce || !f.isUp("A", "B") {
					t.Fatalf("up %v after %v", f.isUp("A", "B"), took)
				}
			})
		})
	}
}

// A dial that is under way when the refresh comes is the refresh's.
func TestARefreshDoesntDialBesideADial(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f.add("A", "B")
		f.dial("A", "B")
		f.silence("A", "B", true)
		dials := len(f.dials("A", "B"))
		f.node("A").Moved(true)
		pass(time.Second)
		if took := f.refresh("A"); took != path.DefaultDialTimeout-time.Second {
			t.Errorf("it took %v", took)
		}
		pass(step) // less than the first wait
		if n := len(f.dials("A", "B")) - dials; n != 1 {
			t.Errorf("%d dials", n)
		}
	})
}

// The first endpoint goes first; if it is the dead one, whoever keeps refreshing gets to the
// others all the same.
func TestRefreshingOverAndOverGoesAroundTheEndpoints(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFabric(t, memory.Datagram, memory.Latency(latency))
		f.opts.RedialInterval = time.Hour
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one", "other", "third")
		ends := []string{"B/0", "B/1", "B/2"}
		for _, e := range ends {
			f.silence("A", e, true)
		}
		f.node("A").Moved(true)
		pass(time.Minute)
		count := func() (n [3]int) {
			for i, e := range ends {
				n[i] = len(f.dials("A", e))
			}
			return n
		}
		want := count()
		for i := range want {
			f.refresh("A")
			if want[i]++; count() != want {
				t.Fatalf("refresh %d: dials %v, want %v", i, count(), want)
			}
			pass(3 * time.Second)
		}
	})
}

// A link on demand is woken too, though the way to ask its far end is itself at rest.
func TestARefreshWakesALinkOnDemand(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		f.opts.RedialInterval = time.Hour // so that a dial that failed is followed by a wait
		p := newPairOnDemand(t, f)
		n := f.node("A")
		n.table.Links[0].Suspends = true
		dialer := n.table.Links[1].Endpoints[0].Dialer.(*asking)
		ask := dialer.ask
		dialer.ask = func() error { // as p2p does
			if !f.isUp("A", "S") {
				return errors.New("no server to ask through")
			}
			return ask()
		}
		n.Update(n.table)
		pass(quietAfter)
		f.until("the server's link rests", func() bool { return !f.isUp("A", "S") })
		if len(f.dials("A", "B")) != 0 {
			t.Fatal("dialed with nothing to say")
		}
		if took := f.refresh("A"); took > atOnce || !f.isUp("A", "B") || len(f.dials("A", "B")) != 1 {
			t.Fatalf("after %v: up %v, %d dials", took, f.isUp("A", "B"), len(f.dials("A", "B")))
		}
		p.b.await(t, "asked")
		pass(quietAfter)
		f.until("it rests again", func() bool { return !p.linked() })
		f.silence("A", "B", true)
		f.refresh("A")
		pass(time.Minute)
		if n := len(f.dials("A", "B")); n != 2 {
			t.Fatalf("%d dials", n)
		}
		f.silence("A", "B", false)
		if f.refresh("A"); !f.isUp("A", "B") {
			t.Fatal("a refresh doesn't dial it again after a failure")
		}
	})
}

func TestARefreshEnds(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		n := p.node("P")
		p.setDrop(func(_, _ string, f []byte) bool { return f[0] == 3 })
		// The packets' acks keep the links up.
		known, start := n.Refresh(), time.Now()
		for over := false; !over; {
			select {
			case <-known:
				over = true
			case <-time.After(step):
				p.p.send(t, p.toX, "there")
				p.x.send(t, p.x.await(t, "there").ep, "back")
				p.p.await(t, "back")
			}
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("without a reply it took %v", took)
		}
		p.count(nil)
		pass(3 * time.Second)

		n.Moved(false)
		if took := p.refresh("P"); took != 0 {
			t.Errorf("without a network it took %v", took)
		}
		pass(3 * time.Second)
		p.silent(true)
		n.Moved(true)
		pass(step)
		known = n.Refresh()
		_ = n.Close()
		<-known
		<-n.Refresh()
	})
}
