package path_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

var lossy = transport.Report{Health: transport.Degraded, Reason: "loss"}

// dialEndpoints makes from keep a link to to over endpoints of the named
// transports, each with a listener and a credential of its own. The i'th
// one's address, for silence, cut and dials, is to/i.
func (f *fabric) dialEndpoints(from, to string, transports ...string) {
	f.t.Helper()
	link := path.Link{Node: id(to)}
	for i, name := range transports {
		addr := fmt.Sprintf("%s/%d", to, i)
		secret := []byte("secret " + from + ">" + addr)
		tr := f.tr
		if name == slow {
			tr = f.slow
		}
		f.listenOn(tr, name, to, addr, transport.NewPeerTable(transport.PeerLink{Peer: transport.Identity{Node: id(from)}, Verifier: secret}))
		link.Endpoints = append(link.Endpoints, path.Endpoint{
			Transport: name, Dialer: silenceable{f: f, from: from, to: addr, tr: tr}, Address: addr,
			Config: transport.DialConfig{Credential: secret},
		})
	}
	n := f.node(from)
	n.table.Links = append(n.table.Links, link)
	n.Update(n.table)
	f.waitUp(from, to)
}

func (f *fabric) listenAt(node, addr string, peers transport.Peers) {
	f.t.Helper()
	f.listenOn(f.tr, memory.Name, node, addr, peers)
}

func (f *fabric) listenOn(tr *memory.Network, name, node, addr string, peers transport.Peers) {
	f.t.Helper()
	l, err := tr.Listen(context.Background(), transport.ListenConfig{Address: addr}, transport.Admission{Peers: peers})
	if err != nil {
		f.t.Fatal(err)
	}
	n := f.node(node)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = n.Serve(name, l)
	}()
	f.t.Cleanup(func() {
		_ = l.Close()
		<-served
	})
}

// on is the endpoint at's traffic to of goes to (-1 on an accepted link, -2
// with none), and how many links there are.
func (f *fabric) on(at, of string) (endpoint, links int) {
	s, _ := f.neighbor(at, of)
	for _, l := range s.Links {
		if l.Active && l.Up {
			return l.Endpoint, len(s.Links)
		}
	}
	return -2, len(s.Links)
}

// talk is traffic both ways between two adjacent nodes, a message each way a
// step.
type talk struct {
	f        *fabric
	ends     [2]*rawBind
	to       [2]conn.Endpoint
	n        int
	lost     int
	gap      time.Duration // the longest run of steps in which a message was lost
	losing   time.Duration
	eachStep func()
}

func (f *fabric) talk(x, y string) *talk {
	k := &talk{f: f, ends: [2]*rawBind{f.bind(x, peer(y, y)), f.bind(y, peer(x, x))}}
	k.to = [2]conn.Endpoint{k.ends[0].endpoint(f.t, y), k.ends[1].endpoint(f.t, x)}
	return k
}

func (k *talk) step() {
	k.n++
	tag := fmt.Sprint("message ", k.n)
	for i, e := range k.ends {
		_ = e.Send([][]byte{wgMsg(tag)}, k.to[i])
	}
	pass(step)
	lost := false
	for _, e := range k.ends {
		arrived := false
		for len(e.got) > 0 {
			arrived = tagOf((<-e.got).msg) == tag || arrived
		}
		if !arrived {
			k.lost++
			lost = true
		}
	}
	if lost {
		k.losing += step
		k.gap = max(k.gap, k.losing)
	} else {
		k.losing = 0
	}
	if k.eachStep != nil {
		k.eachStep()
	}
}

func (k *talk) during(d time.Duration) {
	for end := time.Now().Add(d); time.Now().Before(end); {
		k.step()
	}
}

// until talks until cond holds, and returns how long that took.
func (k *talk) until(what string, limit time.Duration, cond func() bool) time.Duration {
	k.f.t.Helper()
	start := time.Now()
	for !cond() {
		if time.Since(start) > limit {
			k.f.t.Fatalf("not within %v: %s", limit, what)
		}
		k.step()
	}
	return time.Since(start)
}

// eachDialer runs a test over a stream with latency and a datagram transport,
// with the leader (A, the lower id) dialing and with the follower.
func eachDialer(t *testing.T, test func(t *testing.T, f *fabric, from, to string)) {
	for _, sem := range []memory.Semantics{memory.Datagram, memory.Stream} {
		for _, d := range [][2]string{{"A", "B"}, {"B", "A"}} {
			t.Run(sem.String()+", "+d[0]+" dials", func(t *testing.T) {
				t.Parallel()
				inBubble(t, sem, func(t *testing.T, f *fabric) {
					f.tr = memory.NewNetwork(sem, memory.Latency(40*time.Millisecond))
					f.add("A", "B")
					test(t, f, d[0], d[1])
				})
			})
		}
	}
}

// A connection that dies under traffic is replaced by one to the next
// endpoint, of its own transport too, and with one endpoint to the same. The
// dead endpoint is of the carrier's transport then, so the traffic stays when
// it answers again.
func TestADeadConnectionMovesToTheNextEndpoint(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		f.dialEndpoints(from, to, "one", "one", "other")
		k := f.talk(from, to)
		k.during(time.Second)
		f.silence(from, to+"/0", true)
		took := k.until("on the next endpoint", wait, func() bool { i, _ := f.on(from, to); return i == 1 })
		if limit := deadBusy + time.Second; took > limit {
			t.Errorf("moved after %v, want within %v", took, limit)
		}
		f.silence(from, to+"/0", false)
		k.step()
		k.lost = 0
		k.during(10 * time.Minute)
		if i, n := f.on(from, to); i != 1 || n != 1 || k.lost != 0 {
			t.Errorf("on endpoint %d with %d links, %d messages lost; want to stay on 1", i, n, k.lost)
		}
	})
	t.Run("one endpoint", func(t *testing.T) {
		inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
			f.add("A", "B")
			f.dialEndpoints("A", "B", "one")
			f.cut("A", "B/0")
			synctest.Wait()
			if took := f.until("up again", func() bool { return f.isUp("A", "B") }); took > time.Second {
				t.Errorf("up again after %v, want within a second", took)
			}
		})
	})
}

// A death passes over an endpoint that just failed: the first one keeps failing
// the tries to return to it, so the third's death goes to the second.
func TestADeathSkipsAnEndpointThatJustFailed(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.add("A", "B")
		f.silence("A", "B/0", true)
		f.silence("A", "B/1", true)
		f.dialEndpoints("A", "B", "one", "other", "other")
		if i, _ := f.on("A", "B"); i != 2 {
			t.Fatalf("on endpoint %d, want 2", i)
		}
		// Until a try to return just failed.
		tries := len(f.dials("A", "B/0"))
		f.until("a try to return failed", func() bool {
			_, n := f.on("A", "B")
			return len(f.dials("A", "B/0")) >= tries+4 && n == 1
		})
		f.silence("A", "B/1", false)
		tries = len(f.dials("A", "B/0"))
		f.cut("A", "B/2")
		synctest.Wait()
		f.until("up again", func() bool { return f.isUp("A", "B") })
		if i, _ := f.on("A", "B"); i != 1 || len(f.dials("A", "B/0")) != tries {
			t.Errorf("on endpoint %d after %d dials of the one that just failed, want 1 at once", i, len(f.dials("A", "B/0"))-tries)
		}
	})
}

// With nothing carrying, no cooldown holds a dial back: after an hour without a
// network the link is up as soon as each endpoint had its turn.
func TestCooldownsHoldNothingBackWithTheNetworkGone(t *testing.T) {
	inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one", "other")
		all := func(on bool) { f.silence("A", "B/0", on); f.silence("A", "B/1", on) }
		all(true)
		pass(time.Hour)
		if f.isUp("A", "B") {
			t.Fatal("up on a dead network")
		}
		all(false)
		if took := f.until("up again", func() bool { return f.isUp("A", "B") }); took > 14*time.Second {
			t.Errorf("up %v after the network came back, want within a dial's timeout and two waits", took)
		}
		pass(30 * time.Second)
		if i, _ := f.on("A", "B"); i != 0 {
			t.Errorf("on endpoint %d, want back on 0", i)
		}
	})
}

// A lossy connection is replaced by a fresh one to the same endpoint, which
// carries the traffic at both ends before the old one closes: nothing is lost,
// and the neighbor stays up. A healthy one is left alone.
func TestALossyConnectionIsReplaced(t *testing.T) {
	for _, d := range [][2]string{{"A", "B"}, {"B", "A"}} {
		t.Run(d[0]+" dials", func(t *testing.T) {
			inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
				from, to := d[0], d[1]
				f.tr = memory.NewNetwork(memory.Stream, memory.Latency(40*time.Millisecond))
				f.verdict = func(_, _ string, n int) transport.Report {
					if n == 0 {
						return lossy
					}
					return transport.Report{}
				}
				f.add("A", "B")
				f.dialEndpoints(from, to, "one")
				up, _ := f.neighbor(from, to)
				k := f.talk(from, to)
				took := k.until("a second connection", wait, func() bool { _, n := f.on(from, to); return n == 2 })
				if took > 4*time.Second {
					t.Errorf("replaced after %v", took)
				}
				k.until("the old connection closed at both ends", wait, func() bool {
					_, here := f.on(from, to)
					_, there := f.on(to, from)
					return here == 1 && there == 1
				})
				k.during(10 * time.Minute)
				if k.lost != 0 {
					t.Errorf("%d messages lost", k.lost)
				}
				s, _ := f.neighbor(from, to)
				if n := len(f.dials(from, to+"/0")); n != 2 || s.Redials != 1 || !s.UpSince.Equal(up.UpSince) {
					t.Errorf("%d dials, %d redials, up since %v; want 2, 1 and since %v", n, s.Redials, s.UpSince, up.UpSince)
				}
			})
		})
	}
}

// Where every connection is lossy, at most MaxPerHour are opened in any hour,
// MinWait apart.
func TestReplacementsAreLimited(t *testing.T) {
	for _, c := range []struct {
		name    string
		o       path.LossRedial
		minWait time.Duration
		perHour int
	}{
		{"by default", path.LossRedial{}, 2 * time.Minute, 4},
		{"as set", path.LossRedial{MinWait: 10 * time.Second, MaxPerHour: 2}, 10 * time.Second, 2},
		{"off", path.LossRedial{Off: true}, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
				f.opts.Links = map[string]path.LinkOptions{"one": {LossRedial: c.o}, "other": {LossRedial: path.LossRedial{MinWait: time.Second, MaxPerHour: 60}}}
				f.verdict = func(string, string, int) transport.Report { return lossy }
				f.add("A", "B")
				f.dialEndpoints("A", "B", "one")
				pass(150 * time.Minute)
				redials := f.dials("A", "B/0")[1:]
				if len(redials) != 3*c.perHour {
					t.Errorf("%d replacements in 2.5 hours, want %d", len(redials), 3*c.perHour)
				}
				for i, d := range redials {
					if i > 0 && d.at.Sub(redials[i-1].at) < c.minWait {
						t.Errorf("replacement %d came %v after the one before", i, d.at.Sub(redials[i-1].at))
					}
					if i >= c.perHour && d.at.Sub(redials[i-c.perHour].at) < time.Hour {
						t.Errorf("replacement %d is one more than %d within an hour", i, c.perHour)
					}
				}
			})
		})
	}
}

// fallBack makes the link fall back from its first endpoint to its second.
func (k *talk) fallBack(from, to string) {
	k.f.t.Helper()
	k.f.silence(from, to+"/0", true)
	k.until("on the fallback", wait, func() bool { i, _ := k.f.on(from, to); return i == 1 })
	k.during(time.Second)
	k.lost, k.gap = 0, 0
}

// A link on a fallback returns to its preferred endpoint once that answers
// again, with nothing lost and the neighbor up throughout; the fallback closes.
func TestAFallbackReturnsToThePreferredEndpoint(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		f.dialEndpoints(from, to, "one", "other")
		k := f.talk(from, to)
		k.fallBack(from, to)
		before, _ := f.neighbor(from, to)
		f.silence(from, to+"/0", false)
		k.until("back on the preferred endpoint", wait, func() bool { i, _ := f.on(from, to); return i == 0 })
		if _, n := f.on(from, to); n != 2 {
			t.Errorf("%d links open at the move, want the fallback beside the new one", n)
		}
		k.until("the fallback closed at both ends", wait, func() bool {
			_, here := f.on(from, to)
			_, there := f.on(to, from)
			return here == 1 && there == 1
		})
		k.during(10 * time.Minute)
		s, _ := f.neighbor(from, to)
		if k.lost != 0 || !s.UpSince.Equal(before.UpSince) || s.Redials != 0 {
			t.Errorf("%d messages lost, up since %v (was %v), %d redials", k.lost, s.UpSince, before.UpSince, s.Redials)
		}
		if n := len(f.dials(from, to+"/1")); n != 1 {
			t.Errorf("%d dials of the fallback, want 1", n)
		}
	})
}

// A lossy fallback is replaced like any other connection, and that holds up
// neither the tries to return nor the return.
func TestALossyFallbackIsReplacedAndStillReturns(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.verdict = func(_, addr string, _ int) transport.Report {
			if addr == "B/1" {
				return lossy
			}
			return transport.Report{}
		}
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one", "other")
		k := f.talk("A", "B")
		k.fallBack("A", "B")
		tries := len(f.dials("A", "B/0"))
		k.during(time.Hour)
		if n, m := len(f.dials("A", "B/1")), len(f.dials("A", "B/0"))-tries; n != 5 || m < 10 {
			t.Errorf("%d connections to the fallback in an hour, want the first and 4 more; %d tries to return, want 10 or more", n, m)
		}
		f.silence("A", "B/0", false)
		k.until("back on the preferred endpoint", 7*time.Minute, func() bool { i, _ := f.on("A", "B"); return i == 0 })
		k.during(time.Minute)
		if k.lost != 0 {
			t.Errorf("%d messages lost", k.lost)
		}
	})
}

// A new connection that dies while the old one is still open costs a pause, not
// the link: both ends go back to the old one.
func TestAMoveThatDiesAtOnceGoesBack(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		f.dialEndpoints(from, to, "one", "other")
		k := f.talk(from, to)
		k.fallBack(from, to)
		before, _ := f.neighbor(from, to)
		f.silence(from, to+"/0", false)
		k.until("back on the preferred endpoint", wait, func() bool { i, _ := f.on(from, to); return i == 0 })
		k.during(time.Second)
		f.silence(from, to+"/0", true)
		k.until("on the fallback again", wait, func() bool { i, _ := f.on(from, to); return i == 1 })
		k.during(time.Minute)
		s, _ := f.neighbor(from, to)
		if k.gap > deadBusy+step || k.losing != 0 || !s.UpSince.Equal(before.UpSince) || len(f.dials(from, to+"/1")) != 1 {
			t.Errorf("stopped for %v (%v now), up since %v (was %v), %d dials of the fallback; want it to take the traffic back",
				k.gap, k.losing, s.UpSince, before.UpSince, len(f.dials(from, to+"/1")))
		}
	})
}

// A preferred endpoint that stays dead is tried ever less often, down to every
// five minutes or so, without touching the traffic, and is returned to within
// that once it answers.
func TestADeadPreferredEndpointIsTriedLessAndLess(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		var degraded atomic.Bool
		f.verdict = func(string, string, int) transport.Report {
			if degraded.Load() {
				return lossy
			}
			return transport.Report{}
		}
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one", "other")
		k := f.talk("A", "B")
		k.fallBack("A", "B")
		k.during(2 * time.Hour)
		tries := f.dials("A", "B/0")[1:]
		if len(tries) < 24 || len(tries) > 42 {
			t.Errorf("%d tries in 2 hours, want one every 5 min or so after the first few", len(tries))
		}
		gap := func(i int) time.Duration { return tries[i+1].at.Sub(tries[i].at) }
		if gap(0) > 20*time.Second || gap(len(tries)-2) < 225*time.Second {
			t.Errorf("the first tries %v apart, the last %v", gap(0), gap(len(tries)-2))
		}
		f.silence("A", "B/0", false)
		home := func() bool { i, _ := f.on("A", "B"); return i == 0 }
		k.until("back on the preferred endpoint", 7*time.Minute, home)
		if k.lost != 0 {
			t.Errorf("%d messages lost", k.lost)
		}
		// Having worked for a while, it is tried at once again, though the
		// connection that worked was replaced.
		k.during(10 * time.Minute)
		degraded.Store(true)
		k.until("replaced", wait, func() bool { s, _ := f.neighbor("A", "B"); return s.Redials == 1 })
		degraded.Store(false)
		k.during(20 * time.Second)
		k.fallBack("A", "B")
		f.silence("A", "B/0", false)
		k.until("back on the preferred endpoint once more", wait, home)
	})
}

// A preferred endpoint that answers but soon dies under every connection, as a
// censor may do it, doesn't make the link flap: the pauses get as rare as the
// tries. Dying within the overlap or after it.
func TestAnEndpointThatKeepsDyingDoesntFlap(t *testing.T) {
	for _, age := range []time.Duration{5 * time.Second, 20 * time.Second} {
		t.Run(age.String(), func(t *testing.T) {
			inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
				f.add("A", "B")
				f.dialEndpoints("A", "B", "one", "other")
				k := f.talk("A", "B")
				deaths := 0
				k.eachStep = func() {
					s, _ := f.neighbor("A", "B")
					for _, l := range s.Links {
						if l.Endpoint == 0 && l.Up && l.UpFor >= age {
							f.cut("A", "B/0")
							deaths++
						}
					}
				}
				k.during(time.Hour)
				if deaths < 8 || deaths > 24 {
					t.Errorf("%d deaths in an hour, want the first few and then one every 5 min or so", deaths)
				}
				if k.gap > 2*time.Second {
					t.Errorf("the traffic stopped for %v, want each death to go to the fallback at once", k.gap)
				}
			})
		})
	}
}

// The old connection dying while its replacement is still being dialed ends that
// dial: with the endpoint black-holed it would hold up the next one by seconds.
// Dying once the traffic moved, it costs nothing.
func TestTheOldConnectionDyingDuringAMove(t *testing.T) {
	t.Run("before the new one is up", func(t *testing.T) {
		inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
			f.add("A", "B")
			f.dialEndpoints("A", "B", "one", "other")
			f.talk("A", "B").fallBack("A", "B")
			f.until("a try under way", func() bool { _, n := f.on("A", "B"); return n == 1 })
			n := len(f.dials("A", "B/0"))
			for len(f.dials("A", "B/0")) == n {
				pass(step)
			}
			f.cut("A", "B/1")
			synctest.Wait()
			if took := f.until("up again", func() bool { return f.isUp("A", "B") }); took > time.Second {
				t.Errorf("up again after %v, want the try given up at once", took)
			}
		})
	})
	t.Run("after the traffic moved", func(t *testing.T) {
		inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
			f.add("A", "B")
			f.dialEndpoints("A", "B", "one", "other")
			k := f.talk("A", "B")
			k.fallBack("A", "B")
			f.silence("A", "B/0", false)
			k.until("back on the preferred endpoint", wait, func() bool { i, _ := f.on("A", "B"); return i == 0 })
			k.during(time.Second)
			f.cut("A", "B/1")
			k.during(time.Minute)
			if i, n := f.on("A", "B"); i != 0 || n != 1 || k.lost != 0 {
				t.Errorf("on endpoint %d with %d links, %d messages lost", i, n, k.lost)
			}
		})
	})
}

// Whatever a link is doing when the map drops it, gives it other endpoints or
// the node closes, every connection it had closes. (A goroutine left behind
// fails the bubble.)
func TestNothingIsLeftOfALinkStoppedMidMove(t *testing.T) {
	moving := func(f *fabric, k *talk) {
		k.fallBack("A", "B")
		f.silence("A", "B/0", false)
		k.until("both connections open", wait, func() bool { i, _ := f.on("A", "B"); return i == 0 })
	}
	for _, phase := range []struct {
		name  string
		links int
		reach func(f *fabric, k *talk)
	}{
		{"with nothing carrying", 1, func(f *fabric, k *talk) {
			f.silence("A", "B/0", true)
			f.silence("A", "B/1", true)
			k.until("both endpoints dialed", wait, func() bool {
				_, n := f.on("A", "B")
				return !f.isUp("A", "B") && len(f.dials("A", "B/1")) > 1 && n == 1
			})
		}},
		{"with a new connection not yet answered", 2, func(f *fabric, k *talk) {
			k.fallBack("A", "B")
			k.until("a try under way", wait, func() bool { _, n := f.on("A", "B"); return n == 2 })
		}},
		{"with both connections open", 2, moving},
		{"as the old connection closes", 1, func(f *fabric, k *talk) {
			moving(f, k)
			// To the instant: the overlap ends 10 s after the move.
			for _, n := f.on("A", "B"); n == 2; _, n = f.on("A", "B") {
				pass(time.Millisecond)
			}
		}},
	} {
		for _, stop := range []struct {
			name string
			do   func(f *fabric)
			up   bool
		}{
			{"dropped from the map", func(f *fabric) { f.node("A").Update(path.Table{}) }, false},
			{"other endpoints", func(f *fabric) {
				l := f.node("A").table.Links[0]
				f.node("A").Update(path.Table{Links: []path.Link{{Node: l.Node, Endpoints: l.Endpoints[1:]}}})
			}, true},
			{"another way out", func(f *fabric) {
				l := f.node("A").table.Links[0]
				all := slices.Clone(l.Endpoints)
				for i := range all {
					all[i].ByEgressInterface = true
				}
				f.node("A").Update(path.Table{Links: []path.Link{{Node: l.Node, Endpoints: all}}})
			}, true},
			{"node closed", func(f *fabric) { _ = f.node("A").Close() }, false},
			{"picks, then dropped from the map", func(f *fabric) {
				f.pick("A", 1)
				f.pick("A", 0)
				f.node("A").Update(path.Table{})
			}, false},
			{"a pick, with another way out", func(f *fabric) {
				l := &f.node("A").table.Links[0]
				l.Endpoints = slices.Clone(l.Endpoints)
				for i := range l.Endpoints {
					l.Endpoints[i].ByEgressInterface = true
				}
				f.pick("A", 0)
			}, true},
			{"a pick, then node closed", func(f *fabric) {
				f.pick("A", 0)
				_ = f.node("A").Close()
			}, false},
		} {
			t.Run(phase.name+", "+stop.name, func(t *testing.T) {
				t.Parallel()
				inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
					f.add("A", "B")
					f.dialEndpoints("A", "B", "one", "other")
					phase.reach(f, f.talk("A", "B"))
					if _, n := f.on("A", "B"); n != phase.links {
						t.Fatalf("%d links before the stop, want %d", n, phase.links)
					}
					old := slices.Concat(f.dials("A", "B/0"), f.dials("A", "B/1"))
					f.silence("A", "B/0", false)
					f.silence("A", "B/1", false)
					stop.do(f)
					pass(100 * time.Millisecond)
					for _, l := range old {
						if err := l.WritePacket([]byte{0xff}); !errors.Is(err, net.ErrClosed) {
							t.Errorf("a connection to %s is still open", l.RemoteAddr())
						}
					}
					pass(time.Minute)
					want := 0
					if stop.up {
						want = 1
					}
					s, _ := f.neighbor("A", "B")
					if s.Up != stop.up || len(s.Links) != want {
						t.Errorf("a minute later up %v with %d links, want %v, %d", s.Up, len(s.Links), stop.up, want)
					}
				})
			})
		}
	}
}

// A connection its transport reports down is closed and the next endpoint
// dialed; a transport that reports every one down isn't dialed in a tight loop.
func TestAConnectionReportedDownIsClosed(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.verdict = func(string, string, int) transport.Report { return transport.Report{Health: transport.Down} }
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one", "other")
		pass(time.Minute)
		first, second := f.dials("A", "B/0"), f.dials("A", "B/1")
		if n := len(first) + len(second); len(first) == 0 || len(second) == 0 || n < 10 || n > 40 {
			t.Errorf("%d and %d dials in a minute, want both dialed, every 2 s or so", len(first), len(second))
		}
	})
}

// Only the dialing end asks its transport for a verdict; both show what the
// transport has to show.
func TestHealthIsTheDialingEnds(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.opts.Links = map[string]path.LinkOptions{"one": {LossRedial: path.LossRedial{Off: true}}}
		f.verdict = func(string, string, int) transport.Report { return lossy }
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one")
		pass(3 * time.Second)
		a, _ := f.neighbor("A", "B")
		b, _ := f.neighbor("B", "A")
		if l := a.Links[0]; !l.HealthPulled || l.Health != lossy {
			t.Errorf("the dialing end's link: %+v, want its transport's verdict", l)
		}
		if l := b.Links[0]; l.HealthPulled || l.Health != (transport.Report{}) {
			t.Errorf("the accepting end's link: %+v, want no verdict", l)
		}
	})
}

// A device's dials keep no rhythm an observer could match.
func TestDialsAreSpread(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.add("A", "B")
		f.silence("A", "B/0", true)
		f.dialEndpoints("A", "B", "one", "other")
		pass(3 * time.Hour)
		tries := f.dials("A", "B/0")[10:]
		var gaps []string
		for i := range tries[1:] {
			gaps = append(gaps, tries[i+1].at.Sub(tries[i].at).Round(time.Second).String())
		}
		slices.Sort(gaps)
		if n := len(slices.Compact(slices.Clone(gaps))); n < len(gaps)/2 {
			t.Errorf("waits between tries: %s", strings.Join(gaps, " "))
		}
	})
	t.Run("replacements", func(t *testing.T) {
		inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
			f.opts.Links = map[string]path.LinkOptions{"one": {LossRedial: path.LossRedial{MinWait: 10 * time.Minute, MaxPerHour: 60}}}
			f.verdict = func(string, string, int) transport.Report { return lossy }
			f.add("A", "B")
			f.dialEndpoints("A", "B", "one")
			pass(5 * time.Hour)
			waits := map[time.Duration]bool{}
			tries := f.dials("A", "B/0")[1:]
			for i := range tries[1:] {
				waits[tries[i+1].at.Sub(tries[i].at).Round(10*time.Second)] = true
			}
			if len(waits) < 5 {
				t.Errorf("only %d different waits between %d replacements", len(waits), len(tries))
			}
		})
	})
}

// With a RedialInterval an endpoint is dialed no more often than that, spread,
// and soon after it is over, whatever became of its last dial. Each endpoint has
// its own, so the other one takes over at once.
func TestRedialsKeepTheInterval(t *testing.T) {
	const interval = 10 * time.Minute
	run := func(t *testing.T, silent, dies func(addr string) bool) (first, second []dialedLink) {
		inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
			f.opts.RedialInterval = interval
			f.verdict = func(_, addr string, _ int) transport.Report {
				if dies(addr) {
					return transport.Report{Health: transport.Down}
				}
				return transport.Report{}
			}
			f.add("A", "B")
			f.dialEndpoints("A", "B", "one", "other")
			for _, addr := range []string{"B/0", "B/1"} {
				f.silence("A", addr, silent(addr))
			}
			pass(5 * time.Hour)
			first, second = f.dials("A", "B/0"), f.dials("A", "B/1")
		})
		return first, second
	}
	keeps := func(t *testing.T, dials []dialedLink) {
		t.Helper()
		waits := map[time.Duration]bool{}
		for i := range dials[1:] {
			wait := dials[i+1].at.Sub(dials[i].at)
			waits[wait.Round(time.Second)] = true
			if wait < interval || wait > interval*5/4+20*time.Second {
				t.Errorf("dial %d came %v after the one before", i+1, wait)
			}
		}
		if len(dials) < 20 || len(waits) < 10 {
			t.Errorf("%d dials in 5 hours, %d different waits", len(dials), len(waits))
		}
	}
	none, all := func(string) bool { return false }, func(string) bool { return true }
	preferred := func(addr string) bool { return addr == "B/0" }

	t.Run("links that die", func(t *testing.T) {
		first, second := run(t, none, all)
		keeps(t, first)
		keeps(t, second)
		if took := second[0].at.Sub(first[0].at); took > 5*time.Second {
			t.Errorf("the other endpoint dialed %v after the first", took)
		}
	})
	t.Run("a silent machine", func(t *testing.T) {
		first, second := run(t, all, none)
		keeps(t, first)
		keeps(t, second)
		if took := second[0].at.Sub(first[0].at); took > 10*time.Second {
			t.Errorf("the other endpoint dialed %v after the first", took)
		}
	})
	t.Run("a preferred endpoint that dies", func(t *testing.T) {
		first, second := run(t, none, preferred)
		keeps(t, first)
		keeps(t, second)
		for i, d := range second {
			if took := d.at.Sub(first[i].at); took < 0 || took > 20*time.Second {
				t.Errorf("the fallback dialed %v after the preferred endpoint, want as soon as that died", took)
			}
		}
	})
	t.Run("a silent preferred endpoint", func(t *testing.T) {
		first, second := run(t, preferred, none)
		keeps(t, first)
		if len(second) != 1 {
			t.Errorf("%d dials of the fallback, want 1", len(second))
		}
	})
}

// The RedialInterval counts from the dial, so a link that outlived it is redialed
// at once, and it doesn't hold back the replacement of a degraded one.
func TestTheRedialIntervalHoldsNothingElseBack(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		var degraded atomic.Bool
		f.verdict = func(string, string, int) transport.Report {
			if degraded.Load() {
				return lossy
			}
			return transport.Report{}
		}
		f.opts.RedialInterval = time.Hour
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one")
		pass(2 * time.Hour)
		f.cut("A", "B/0")
		synctest.Wait()
		if took := f.until("up again", func() bool { return f.isUp("A", "B") }); took > time.Second {
			t.Errorf("up again after %v, want within a second", took)
		}
		degraded.Store(true)
		f.until("replaced", func() bool { s, _ := f.neighbor("A", "B"); return s.Redials == 1 && s.Up })
	})
}

// pick is a member putting an endpoint first; the one that already is, too.
func (f *fabric) pick(from string, endpoint int) {
	n := f.node(from)
	eps := slices.Clone(n.table.Links[0].Endpoints)
	picked := eps[endpoint]
	n.table.Links[0].Endpoints = slices.Insert(slices.Delete(eps, endpoint, endpoint+1), 0, picked)
	n.TryPreferred(n.table.Links[0].Node)
	n.Update(n.table)
}

// coolDown keeps the dead preferred endpoint failing until it is left alone for
// minutes, and returns just after a try of it failed.
func (k *talk) coolDown(from, to string) {
	k.f.t.Helper()
	k.during(20 * time.Minute)
	tries := len(k.f.dials(from, to+"/0"))
	k.until("one more try failed", 10*time.Minute, func() bool {
		_, n := k.f.on(from, to)
		return len(k.f.dials(from, to+"/0")) > tries && n == 1
	})
	k.lost, k.gap = 0, 0
}

// A picked endpoint that was left alone for minutes carries the link within a
// second, though it was first already, and nothing is lost on the way. A new map
// with the same endpoints doesn't try it.
func TestAPickIsTriedAtOnce(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		f.dialEndpoints(from, to, "one", "other")
		k := f.talk(from, to)
		k.fallBack(from, to)
		before, _ := f.neighbor(from, to)
		k.coolDown(from, to)
		f.silence(from, to+"/0", false)
		f.node(from).Update(f.node(from).table)
		k.during(10 * time.Second)
		if i, n := f.on(from, to); i != 1 || n != 1 {
			t.Fatalf("on endpoint %d with %d links after the same map, want 1 on the fallback", i, n)
		}
		f.pick(from, 0)
		if took := k.until("on the picked endpoint", wait, func() bool { i, _ := f.on(from, to); return i == 0 }); took > time.Second {
			t.Errorf("moved %v after the pick, want within a second", took)
		}
		k.during(time.Minute)
		s, _ := f.neighbor(from, to)
		if i, n := f.on(from, to); i != 0 || n != 1 || k.lost != 0 || !s.UpSince.Equal(before.UpSince) {
			t.Errorf("on endpoint %d with %d links, %d messages lost, up since %v (was %v)", i, n, k.lost, s.UpSince, before.UpSince)
		}
	})
}

// While the picked endpoint doesn't answer, the link in use stays, and the picked
// one is tried again as any preferred one.
func TestAPickThatDoesntAnswerKeepsTheLink(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		f.dialEndpoints(from, to, "one", "other")
		k := f.talk(from, to)
		k.fallBack(from, to)
		before, _ := f.neighbor(from, to)
		k.coolDown(from, to)
		tries := len(f.dials(from, to+"/0"))
		f.pick(from, 0)
		k.during(time.Minute)
		s, _ := f.neighbor(from, to)
		if i, _ := f.on(from, to); i != 1 || k.lost != 0 || !s.UpSince.Equal(before.UpSince) || len(f.dials(from, to+"/1")) != 1 {
			t.Errorf("on endpoint %d, %d messages lost, up since %v (was %v), %d dials of the fallback; want it to carry on",
				i, k.lost, s.UpSince, before.UpSince, len(f.dials(from, to+"/1")))
		}
		if n := len(f.dials(from, to+"/0")) - tries; n < 2 || n > 6 {
			t.Errorf("%d tries of the picked endpoint in the minute after, want a few", n)
		}
	})
}

// A pick that changes the order moves the link the same way, or leaves it where it
// was while the picked endpoint is dead; the link's place in the list follows.
func TestAPickOfAnotherEndpointMovesTheLink(t *testing.T) {
	eachDialer(t, func(t *testing.T, f *fabric, from, to string) {
		f.dialEndpoints(from, to, "one", "other")
		k := f.talk(from, to)
		k.during(time.Second)
		f.silence(from, to+"/1", true)
		f.pick(from, 1)
		k.during(time.Minute)
		if i, _ := f.on(from, to); i != 1 || k.lost != 0 || len(f.dials(from, to+"/0")) != 1 {
			t.Errorf("on endpoint %d, %d messages lost, %d dials of the link in use; want it to carry on, second now", i, k.lost, len(f.dials(from, to+"/0")))
		}
		f.silence(from, to+"/1", false)
		f.pick(from, 0)
		k.until("on the picked endpoint", time.Second, func() bool { i, _ := f.on(from, to); return i == 0 })
		k.during(time.Minute)
		if _, n := f.on(from, to); n != 1 || k.lost != 0 {
			t.Errorf("%d links, %d messages lost", n, k.lost)
		}
	})
}

// A pick for one machine leaves the link to another alone, a move under way too, and
// its waits.
func TestAPickLeavesTheOtherLinksAlone(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.add("A", "B", "C")
		f.dialEndpoints("A", "B", "one", "other")
		f.dialEndpoints("A", "C", "one", "other")
		k := f.talk("A", "C")
		k.fallBack("A", "C")
		k.coolDown("A", "C")
		f.silence("A", "C/0", false)
		tries := len(f.dials("A", "C/0"))
		f.pick("A", 0)
		k.during(10 * time.Second)
		if i, _ := f.on("A", "C"); i != 1 || len(f.dials("A", "C/0")) != tries {
			t.Errorf("on endpoint %d after %d tries, want the pick to try none", i, len(f.dials("A", "C/0"))-tries)
		}
		k.until("back on the preferred endpoint", 7*time.Minute, func() bool { i, _ := f.on("A", "C"); return i == 0 })
		f.pick("A", 0)
		k.during(time.Second)
		if _, n := f.on("A", "C"); n != 2 || k.lost != 0 {
			t.Errorf("%d links, %d messages lost, want both open until the overlap ends", n, k.lost)
		}
	})
}

// A pick doesn't wait for the RedialInterval.
func TestAPickDoesntWaitForTheRedialInterval(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.opts.RedialInterval = time.Hour
		f.add("A", "B")
		f.dialEndpoints("A", "B", "one", "other")
		k := f.talk("A", "B")
		k.fallBack("A", "B")
		f.silence("A", "B/0", false)
		k.during(time.Minute)
		f.pick("A", 0)
		k.until("on the picked endpoint", time.Second, func() bool { i, _ := f.on("A", "B"); return i == 0 })
	})
}
