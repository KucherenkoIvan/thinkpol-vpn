package path_test

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

const (
	resting   = 16 * time.Second     // path's keptResting
	restCheck = 5 * time.Second      // a quiet link is noticed at its next check message
	latency   = 5 * time.Millisecond // of the phone's links
)

// phone is P with a link that suspends to each of two entry nodes, which relay to X.
type phone struct {
	*fabric
	t      *testing.T
	p, x   *rawBind
	toX    conn.Endpoint
	slept  atomic.Int64 // what P's monotonic clock missed
	clocks atomic.Int64 // how often P read its wall clock
	frames atomic.Int64 // written by or to P
	ended  atomic.Int32 // sessions
	renew  atomic.Bool  // the latest
}

var servers = []string{"S1", "S2"}

func eachPhone(t *testing.T, test func(t *testing.T, p *phone)) {
	for _, sem := range []memory.Semantics{memory.Datagram, memory.Stream} {
		t.Run(sem.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { test(t, newPhone(t, sem)) })
		})
	}
}

func newPhone(t *testing.T, sem memory.Semantics) *phone {
	f := newFabric(t, sem, memory.Latency(latency))
	p := &phone{fabric: f, t: t}
	f.add("X")
	f.add(servers...)
	f.opts.WallClock = func() time.Time {
		p.clocks.Add(1)
		return time.Now().Add(time.Duration(p.slept.Load()))
	}
	f.add("P")
	p.count(nil)
	for _, s := range servers {
		f.dial(s, "X")
		f.route(s, "X", "X")
		f.route(s, "P", "P")
		f.dial("P", s)
	}
	n := f.node("P")
	for i := range n.table.Links {
		n.table.Links[i].Suspends = true
	}
	n.Update(n.table) // the links stay
	p.p, p.x = f.bind("P", peer("X", servers...)), f.bind("X", peer("P", servers...))
	p.p.OnSessionEnd(func(peer path.NodeID, renew bool) {
		if peer != id("X") {
			t.Errorf("the session with %s ended", peer)
		}
		p.ended.Add(1)
		p.renew.Store(renew)
	})
	p.toX = p.p.endpoint(t, "X")
	p.count(nil)
	return p
}

// count counts P's frames, and loses those that lose says.
func (p *phone) count(lose func(from, to string, frame []byte) bool) {
	p.setDrop(func(from, to string, frame []byte) bool {
		if from == "P" || to == "P" {
			p.frames.Add(1)
		}
		return lose != nil && lose(from, to, frame)
	})
}

// suspended: the far end says so while its answer to the goodbye is on its way, so the links
// have to be closed too.
func (p *phone) suspended() bool {
	for _, s := range servers {
		for _, ends := range [][2]string{{"P", s}, {s, "P"}} {
			if n, ok := p.neighbor(ends[0], ends[1]); !ok || n.State != path.Suspended || len(n.Links) != 0 {
				return false
			}
		}
	}
	return true
}

func (p *phone) untilSuspended() {
	p.t.Helper()
	pass(quietAfter)
	p.until("the links are suspended", p.suspended)
}

func (p *phone) dialed() int { return len(p.dials("P", "S1")) + len(p.dials("P", "S2")) }

// arrives sends msg and returns how long it took to X.
func (p *phone) arrives(msg string) time.Duration {
	p.t.Helper()
	start := time.Now()
	p.p.send(p.t, p.toX, msg)
	p.x.await(p.t, msg)
	return time.Since(start)
}

func isGoodbye(frame []byte) bool { return frame[0] == 2 && frame[1] == 1<<1|1<<2 }

func wgInitiation() []byte {
	m := make([]byte, 148)
	m[0] = 1
	return m
}

func TestALinkWithNothingToSayIsSuspended(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		for round := range 3 {
			p.arrives("hello")
			during(quietAfter-10*time.Second, func() {})
			if p.suspended() || p.dialed() != 2*(round+1) {
				t.Fatalf("round %d: suspended early, or %d links dialed", round, p.dialed())
			}
			p.untilSuspended()
			if ended := int(p.ended.Load()); ended != round+1 || p.renew.Load() {
				t.Fatalf("round %d: %d sessions ended (renewed: %v)", round, ended, p.renew.Load())
			}
			pass(time.Minute)
			frames, clocks := p.frames.Load(), p.clocks.Load()
			pass(24 * time.Hour)
			if p.frames.Load() != frames || p.clocks.Load() != clocks || !p.suspended() {
				t.Fatalf("a day with nothing to say: %d frames, awake %d times", p.frames.Load()-frames, p.clocks.Load()-clocks)
			}

			for i := range 20 { // at once
				p.p.send(t, p.toX, fmt.Sprint("burst ", i))
			}
			start := time.Now()
			for i := range 20 {
				p.x.expect(t, fmt.Sprint("burst ", i))
			}
			if took := time.Since(start); took > 10*latency {
				t.Fatalf("the first packets took %v", took)
			}
			p.until("both links are up", func() bool { return p.isUp("P", "S1") && p.isUp("P", "S2") })
			if n, _ := p.neighbor("S1", "P"); n.State == path.Suspended {
				t.Fatal("the far end calls a link that is up suspended")
			}
		}
	})
}

// Whenever a packet comes, before, during or after the goodbye, and whether or not the
// goodbye gets there, it arrives.
func TestNoPacketIsLostToASuspension(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		for i := range 160 {
			p.count(func(_, _ string, f []byte) bool { return i%2 == 0 && isGoodbye(f) })
			p.arrives("hello")
			pass(quietAfter + time.Duration(i)*50*time.Millisecond)
			if took := p.arrives("after a while"); took > 10*latency {
				t.Fatalf("%v after the pause it took %v", time.Duration(i)*50*time.Millisecond, took)
			}
		}
	})
}

// One entry node is dead, or has no way on: what a waking machine says goes by the other.
func TestAWakingMachineGetsThroughWhicheverEntryNodeWorks(t *testing.T) {
	for name, fail := range map[string]func(p *phone){
		"dead":      func(p *phone) { p.silence("P", "S1", true) },
		"no way on": func(p *phone) { p.silence("S1", "X", true) },
	} {
		t.Run(name, func(t *testing.T) {
			eachPhone(t, func(t *testing.T, p *phone) {
				p.arrives("hello")
				p.untilSuspended()
				fail(p)
				pass(time.Minute)
				start := time.Now()
				p.p.sendWG(t, p.toX, wgInitiation())
				if got := p.x.await(t, string(wgInitiation())); time.Since(start) > 10*latency {
					t.Fatalf("the handshake took %v by %v", time.Since(start), got.ep)
				}
				pass(time.Second)
				if took := p.arrives("hello"); took > 10*latency {
					t.Fatalf("a packet took %v", took)
				}
			})
		})
	}
}

// A dead server is no suspended link once something wants to reach it.
func TestAWakingMachineSeesThatAServerIsDead(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.untilSuspended()
		for _, s := range servers {
			p.silence("P", s, true)
		}
		p.p.send(t, p.toX, "hello")
		pass(2 * path.DefaultDialTimeout)
		for _, s := range servers {
			if n, _ := p.neighbor("P", s); n.State != path.Down {
				t.Errorf("%s: %+v, want it down", s, n)
			}
		}
		if n := p.dialed(); n < 6 {
			t.Errorf("%d dials, want it to try on", n)
		}
	})
}

// A link that was suspended had worked: the dial that fails next is the first again.
func TestTheRetriesStartOverAfterASuspension(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		silent := func(on bool) {
			for _, s := range servers {
				p.silence("P", s, on)
			}
		}
		p.untilSuspended()
		silent(true)
		p.p.send(t, p.toX, "hello")
		pass(time.Minute)
		silent(false)
		p.untilSuspended()
		silent(true)
		before := len(p.dials("P", "S1"))
		p.p.send(t, p.toX, "hello")
		pass(path.DefaultDialTimeout + time.Second)
		if n := len(p.dials("P", "S1")) - before; n != 2 {
			t.Errorf("%d dials, want the second soon after the first failed", n)
		}
	})
}

// A packet doesn't end the RedialInterval.
func TestAWakingMachineKeepsTheRedialInterval(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.node("P").SetLinks(p.opts.Links, 10*time.Minute)
		p.untilSuspended()
		pass(time.Hour)
		p.arrives("hello")
		dialed, at := p.dialed(), time.Now()
		p.untilSuspended()
		p.p.send(t, p.toX, "hello")
		pass(6 * time.Minute)
		if p.dialed() != dialed {
			t.Fatalf("dialed again within %v", time.Since(at))
		}
		pass(5 * time.Minute)
		if p.dialed() != dialed+2 {
			t.Fatalf("%d dials after %v, want one to each server", p.dialed()-dialed, time.Since(at))
		}
	})
}

func TestAMachineAtRestSuspendsSoonerButDoesNotFlap(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		at := time.Now()
		rested := p.node("P").Rest(true)
		if again := p.node("P").Rest(true); again != rested {
			t.Fatal("a second rest waits for something else")
		}
		pass(resting - time.Second)
		select {
		case <-rested:
			t.Fatal("rested with the links open")
		default:
		}
		<-rested
		synctest.Wait()
		if took := time.Since(at); took > resting+restCheck || !p.suspended() {
			t.Fatalf("at rest after %v; suspended: %v", took, p.suspended())
		}

		dialed := p.dialed()
		during(20*time.Minute, func() {
			if time.Now().Second()%20 == 0 && time.Now().Nanosecond() < int(step) {
				p.p.send(t, p.toX, "every 20 s")
			}
		})
		if n := p.dialed() - dialed; n > 2*3 {
			t.Fatalf("%d dials for a packet every 20 s", n)
		}
		p.untilSuspended()
		pass(time.Hour)
		p.arrives("much later")
		pass(resting + restCheck)
		if !p.suspended() {
			t.Fatal("kept longer although it had been quiet for long")
		}

		p.arrives("hello")
		rested = p.node("P").Rest(true)
		p.node("P").Rest(false)
		<-rested
		pass(quietAfter - 10*time.Second)
		if p.suspended() {
			t.Fatal("awake, a link was kept as at rest")
		}
		rested = p.node("P").Rest(true)
		_ = p.node("P").Close()
		<-rested
	})
}

// The machine slept with its links open: what they were connected to is gone, and the next
// packet doesn't wait to find that out.
func TestAMachineThatSleptDialsAnew(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		pass(5 * time.Second)
		before := map[string]int{}
		for _, s := range servers {
			before[s] = len(p.dials("P", s))
		}
		p.count(func(from, to string, _ []byte) bool { // the old links are dead
			s := to
			if from != "P" {
				s = from
			}
			return slices.Contains(servers, s) && (from == "P" || to == "P") && len(p.dials("P", s)) == before[s]
		})
		p.slept.Add(int64(10 * time.Minute))
		if took := p.arrives("awake"); took > 10*latency {
			t.Fatalf("the first packet took %v", took)
		}
		pass(time.Second)
		for _, s := range servers {
			if n := len(p.dials("P", s)) - before[s]; n != 1 {
				t.Errorf("%s: %d dials", s, n)
			}
		}
		if p.ended.Load() != 1 || !p.renew.Load() {
			t.Errorf("%d sessions ended (renewed: %v), want a new one at once", p.ended.Load(), p.renew.Load())
		}
	})
}

// A wall clock set back is no sleep: nothing about the links changes, nor once it is right
// again.
func TestAClockSetBackChangesNothing(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		pass(5 * time.Second)
		p.slept.Add(-int64(time.Hour))
		pass(quietAfter - 15*time.Second)
		if p.suspended() || p.dialed() != 2 || p.ended.Load() != 0 {
			t.Fatalf("suspended: %v, %d dials, %d sessions ended", p.suspended(), p.dialed(), p.ended.Load())
		}
		pass(20 * time.Second)
		if !p.suspended() {
			t.Fatal("not suspended on time")
		}
	})
}

// A clock set forward looks like a sleep. In the middle of a transfer that costs what a dial
// takes, and no more than was under way.
func TestAClockSetForwardStopsABusyLinkForADial(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		const every = time.Millisecond
		sent, got, last, gap := 0, 0, time.Now(), time.Duration(0)
		for i := range 2000 {
			if i == 1000 {
				p.slept.Add(int64(time.Hour))
			}
			p.p.send(t, p.toX, "data")
			sent++
			pass(every)
			for {
				if _, ok := p.x.one(); !ok {
					break
				}
				got++
				gap, last = max(gap, time.Since(last)), time.Now()
			}
		}
		if p.dialed() != 4 {
			t.Fatalf("%d dials, want one more to each server", p.dialed())
		}
		if inFlight := int(4 * latency / every); gap > 10*latency || sent-got > 2*inFlight {
			t.Fatalf("nothing arrived for %v, %d of %d packets were lost", gap, sent-got, sent)
		}
	})
}

// A link that stayed open and now may be suspended is kept while it was used of late.
func TestALinkInUseThatMaySuspendFromNowOnStays(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		n := f.node("A")
		suspends := func(on bool) {
			n.table.Links[1].Suspends = on
			n.Update(n.table)
		}
		suspends(false)
		f.until("the link is up", p.linked)
		pass(time.Hour)
		suspends(true)
		pass(quietAfter - 10*time.Second)
		if !p.linked() {
			t.Fatal("suspended at once")
		}
		pass(20 * time.Second)
		if p.linked() {
			t.Fatal("not suspended")
		}
	})
}

// A dial that goes through the tunnel waits for a server's link.
func TestADialThroughTheTunnelComesAfterTheServers(t *testing.T) {
	eachSemantics(t, func(t *testing.T, f *fabric) {
		p := newPairOnDemand(t, f)
		n := f.node("A")
		for i := range n.table.Links {
			n.table.Links[i].Suspends = true
		}
		n.Update(n.table)
		suspended := func() bool { s, _ := f.neighbor("A", "S"); return s.State == path.Suspended }
		p.a.send(t, p.toB, "hello")
		p.b.await(t, "hello")
		f.until("the link is up", p.linked)
		pass(quietAfter)
		f.until("all is suspended", func() bool { return suspended() && !p.linked() })
		servers, direct := len(f.dials("A", "S")), len(f.dials("A", "B"))
		p.a.sendWG(t, p.toB, wgInitiation())
		p.b.await(t, string(wgInitiation()))
		pass(time.Second)
		if s, d := len(f.dials("A", "S"))-servers, len(f.dials("A", "B"))-direct; s != 1 || d != 0 {
			t.Fatalf("a handshake dialed the server %d times and the peer %d times", s, d)
		}
		p.a.send(t, p.toB, "hello")
		p.b.await(t, "hello")
		f.until("the link is up", p.linked)
	})
}
