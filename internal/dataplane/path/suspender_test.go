package path_test

import (
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// suspender is the transport of every link of a phone's, at both ends.
type suspender struct {
	mu     sync.Mutex
	may    func() bool    // P's answer
	asked  int            // of P's links
	ends   map[string]int // how many "P suspended", "S1 closed", … there were
	others int            // asked at the accepting end
}

type suspenderLink struct {
	transport.Link
	s    *suspender
	at   string
	once sync.Once
}

func (l *suspenderLink) MaySuspend() bool {
	l.s.mu.Lock()
	may := l.s.may
	if l.at == "P" {
		l.s.asked++
	} else {
		l.s.others++
	}
	l.s.mu.Unlock()
	return may()
}

func (l *suspenderLink) end(how string) error {
	l.once.Do(func() {
		l.s.mu.Lock()
		defer l.s.mu.Unlock()
		l.s.ends[l.at+" "+how]++
	})
	return l.Link.Close()
}

func (l *suspenderLink) Close() error { return l.end("closed") }
func (l *suspenderLink) Suspend()     { _ = l.end("suspended") }

func (s *suspender) answer(may func() bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.may = may
}

func (s *suspender) says(may bool) { s.answer(func() bool { return may }) }

// take returns what was asked and said since the last time.
func (s *suspender) take() (asked int, ends map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked, ends = s.asked, s.ends
	s.asked, s.ends = 0, map[string]int{}
	return asked, ends
}

// overSuspender gives p's nodes new links that s has a say in.
func (p *phone) overSuspender() *suspender {
	p.t.Helper()
	s := &suspender{ends: map[string]int{}}
	s.says(true)
	p.mu.Lock()
	p.wrap = func(at string, l transport.Link) transport.Link { return &suspenderLink{Link: l, s: s, at: at} }
	p.mu.Unlock()
	p.node("P").Moved(true)
	p.until("the new links are up", p.up)
	pass(deadIdle) // for the servers' ends of the old ones
	s.take()
	return s
}

func TestALinkWhoseTransportRefusesStaysUntilItAgrees(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		s := p.overSuspender()
		s.says(false)
		p.arrives("hello")
		pass(quietAfter - 10*time.Second)
		if asked, _ := s.take(); asked != 0 {
			t.Fatalf("asked %d times of a link in use", asked)
		}
		pass(10*time.Second + restCheck)
		dialed, frames := p.dialed(), p.frames.Load()
		during(time.Hour, func() {
			if !p.up() || !p.isUp("S1", "P") {
				t.Fatal("the link isn't up")
			}
		})
		asked, ends := s.take()
		if asked < 2*1000 || asked > 2*3000 || len(ends) != 0 || p.dialed() != dialed || p.ended.Load() != 0 {
			t.Fatalf("in an hour of refusing: asked %d times, ended %v, %d dials", asked, ends, p.dialed()-dialed)
		}
		if n := p.frames.Load() - frames; n < 1000 {
			t.Fatalf("%d frames in an hour: the link isn't checked", n)
		}
		if took := p.arrives("over the link that stayed"); took > 3*latency {
			t.Fatalf("a packet took %v", took)
		}
		pass(quietAfter + restCheck)
		p.node("P").Moved(true)
		pass(restCheck)
		if p.dialed() != dialed+2 || !p.up() {
			t.Fatalf("on another network: %d dials, up: %v", p.dialed()-dialed, p.up())
		}
		pass(quietAfter + restCheck)
		s.take()

		s.says(true)
		pass(restCheck)
		if !p.suspended() || p.ended.Load() != 1 {
			t.Fatalf("it agrees; suspended: %v, %d sessions ended", p.suspended(), p.ended.Load())
		}
		asked, ends = s.take()
		if asked != 2 || len(ends) != 3 || ends["P suspended"] != 2 || ends["S1 suspended"] != 1 || ends["S2 suspended"] != 1 {
			t.Errorf("asked %d times, ended %v, want each end told", asked, ends)
		}
		if s.others != 0 {
			t.Errorf("the accepting end was asked")
		}
		if took := p.arrives("after it"); took > 10*latency {
			t.Fatalf("a packet took %v", took)
		}
	})
}

// A packet sent just as the transport says yes, or no, arrives as any other, and the link
// stays.
func TestAPacketDuringTheQuestionIsNotLost(t *testing.T) {
	for name, may := range map[string]bool{"agrees": true, "refuses": false} {
		t.Run(name, func(t *testing.T) {
			eachPhone(t, func(t *testing.T, p *phone) {
				s := p.overSuspender()
				p.arrives("hello")
				dialed, sent := p.dialed(), 0
				var mu sync.Mutex
				s.answer(func() bool {
					mu.Lock()
					defer mu.Unlock()
					sent++
					p.p.send(t, p.toX, "meanwhile")
					return may
				})
				for range 20 {
					before := len(p.x.got)
					pass(quietAfter + restCheck)
					if len(p.x.got) == before {
						t.Fatal("not asked")
					}
				}
				mu.Lock()
				defer mu.Unlock()
				if got := len(p.x.got); got != sent || !p.up() || p.dialed() != dialed {
					t.Errorf("%d of %d packets arrived; up: %v, %d dials", got, sent, p.up(), p.dialed()-dialed)
				}
			})
		})
	}
}

// The machine waits for a link that can't be suspended as for any that is still open: until
// whoever asked has had enough. What it slept with is closed, not suspended.
func TestAMachineSleepsWithALinkThatRefuses(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		s := p.overSuspender()
		s.says(false)
		p.arrives("hello")
		rested := p.node("P").Rest(true)
		pass(time.Minute)
		select {
		case <-rested:
			t.Fatal("rested with the links open")
		default:
		}
		if asked, ends := s.take(); asked == 0 || len(ends) != 0 || !p.up() {
			t.Fatalf("asked %d times, ended %v", asked, ends)
		}

		dialed := p.dialed()
		p.slept.Add(int64(time.Hour))
		p.node("P").Rest(false)
		if took := p.arrives("awake"); took > 10*latency || p.dialed() != dialed+2 {
			t.Fatalf("the first packet took %v, after %d dials", took, p.dialed()-dialed)
		}
		if _, ends := s.take(); ends["P closed"] != 2 || ends["P suspended"] != 0 {
			t.Errorf("the links slept with: %v", ends)
		}

		rested = p.node("P").Rest(true)
		pass(time.Minute)
		s.says(true)
		pass(restCheck)
		select {
		case <-rested:
		default:
			t.Error("the links agree, and it doesn't rest")
		}
	})
}

// Whichever of the goodbye and its answer is lost, both ends say that the link is suspended,
// and nothing goes once it is.
func TestALostGoodbyeIsSaidAgain(t *testing.T) {
	for name, lost := range map[string]struct {
		answer  bool // or the goodbye
		times   int
		longest time.Duration // from the first goodbye to the end of the link
	}{
		"nothing":               {false, 0, 3 * latency},
		"the goodbye":           {false, 1, time.Second},
		"the goodbye, twice":    {false, 2, 1500 * time.Millisecond},
		"the answer":            {true, 1, 2*time.Second + latency},
		"every answer there is": {true, 1000, 2*time.Second + latency},
	} {
		t.Run(name, func(t *testing.T) {
			eachPhone(t, func(t *testing.T, p *phone) {
				p.arrives("hello")
				var mu sync.Mutex
				said, goodbyes := map[string]time.Time{}, map[string]int{}
				drops, last := map[string]int{}, time.Time{}
				p.count(func(from, to string, f []byte) bool {
					if from != "P" && to != "P" {
						return false
					}
					mu.Lock()
					defer mu.Unlock()
					last = time.Now()
					if isGoodbye(f) && from == "P" {
						if goodbyes[to]++; goodbyes[to] == 1 {
							said[to] = last
						}
					}
					if !isGoodbye(f) || lost.answer != (to == "P") || drops[from+to] == lost.times {
						return false
					}
					drops[from+to]++
					return true
				})
				pass(quietAfter - 5*time.Second)
				open := func() bool {
					a, _ := p.neighbor("P", "S1")
					b, _ := p.neighbor("P", "S2")
					return len(a.Links)+len(b.Links) > 0
				}
				for done := false; !done; done = !open() && p.suspended() {
					for _, s := range servers {
						if n, _ := p.neighbor(s, "P"); n.State != path.Up && n.State != path.Suspended {
							t.Fatalf("%s: %+v", s, n)
						}
					}
					pass(latency)
				}
				mu.Lock()
				ended := time.Now()
				for _, s := range servers {
					if took := ended.Sub(said[s]); took > lost.longest+checkApart {
						t.Errorf("%s: the link was closed after %v", s, took)
					}
					if n := goodbyes[s]; n > 4 || lost.times == 0 && n != 1 {
						t.Errorf("%s: %d goodbyes", s, n)
					}
				}
				mu.Unlock()
				closed := 0
				for _, l := range p.log.lines("link closed") {
					if strings.Contains(l, "dialed=true") {
						closed++
						if !strings.Contains(l, `reason="suspended: there was no traffic"`) {
							t.Errorf("no word of the suspension: %s", l)
						}
					}
				}
				if closed != len(servers) {
					t.Errorf("%d links closed", closed)
				}
				pass(time.Hour)
				if last.After(ended.Add(latency)) || !p.suspended() {
					t.Errorf("suspended: %v; the last frame went %v after the end", p.suspended(), last.Sub(ended))
				}
			})
		})
	}
}

// The far end's link that a repeated goodbye opens probes too, and is no news: whoever hears
// of new links may have something to say, and would wake the link again.
func TestALinkBeingSuspendedTellsOfNoNewNeighbor(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		ups := p.ups.Load()
		if ups == 0 {
			t.Fatal("told of no link")
		}
		var probes atomic.Int32
		var tmu sync.Mutex
		var trace []string
		note := func(what string) {
			tmu.Lock()
			defer tmu.Unlock()
			trace = append(trace, time.Now().Format("04:05.000000")+" "+what)
		}
		p.count(func(from, to string, f []byte) bool {
			if isGoodbye(f) {
				note("goodbye " + from + " to " + to)
			}
			if to == "P" && isGoodbye(f) { // lost, but for a probe of the new link's
				f[1] = 0
				binary.BigEndian.PutUint32(f[10:], binary.BigEndian.Uint32(f[10:])+1<<30)
				probes.Add(1)
			}
			return false
		})
		p.untilSuspended()
		if n := p.ups.Load(); probes.Load() == 0 || n != ups {
			note("the test looks")
			t.Errorf("%d probes; told of %d links, then of %d", probes.Load(), ups, n)
			pass(5 * time.Second)
			note("5 s later")
			t.Logf("%s; told of %d\n%s", strings.Join(trace, "\n"), p.ups.Load(), strings.Join(p.log.lines("link closed"), "\n"))
		}
	})
}

// Over udp the next link may take over the last one's at the far end, and the answer to a
// goodbye with it.
func TestALinkIgnoresTheAnswerToTheLastOnesGoodbye(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		var mu sync.Mutex
		atS1 := map[transport.Link]bool{}
		p.mu.Lock()
		p.wrap = func(at string, l transport.Link) transport.Link {
			mu.Lock()
			defer mu.Unlock()
			if at == "S1" {
				atS1[l] = true
			}
			return l
		}
		p.mu.Unlock()
		p.node("P").Moved(true)
		p.until("the new links are up", p.up)
		p.arrives("hello")
		dialed := p.dialed()
		mu.Lock()
		for l := range atS1 {
			if err := l.WritePacket(append([]byte{2, 1<<1 | 1<<2, 0, 0, 0, 0, 0, 0, 0, 0}, unreadProbe...)); err != nil {
				t.Fatal(err)
			}
		}
		mu.Unlock()
		during(time.Minute, func() {
			if n, _ := p.neighbor("P", "S1"); n.State != path.Up || n.LastFailure != "" {
				t.Fatalf("%+v", n)
			}
		})
		if len(atS1) == 0 || p.dialed() != dialed {
			t.Errorf("%d links written to, %d dials", len(atS1), p.dialed()-dialed)
		}
	})
}

// checkApart is how far apart two loops' checks of their links may be.
const checkApart = 3 * time.Second

// Over udp a goodbye that comes after its link was closed opens another there.
func TestAGoodbyeThatOpensALinkChangesNothing(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.arrives("hello")
		p.untilSuspended()
		pass(time.Second)
		cfg := p.node("P").table.Links[0].Endpoints[0].Config
		l, err := p.tr.Dial(context.Background(), "S1", cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		if err := l.WritePacket(append([]byte{2, 1<<1 | 1<<2, 0, 0, 0, 0, 0, 0, 0, 0}, unreadProbe...)); err != nil {
			t.Fatal(err)
		}
		during(time.Second, func() {
			if n, _ := p.neighbor("S1", "P"); n.State != path.Suspended || n.LastFailure != "" {
				t.Fatalf("%+v", n)
			}
		})
		if n, _ := p.neighbor("S1", "P"); len(n.Links) != 0 {
			t.Fatalf("a link stays: %+v", n)
		}
	})
}

// slowDialer takes its time, and says how much that may be.
type slowDialer struct {
	transport.Dialer
	takes, limit time.Duration
}

func (d *slowDialer) Dial(ctx context.Context, endpoint string, cfg transport.DialConfig) (transport.Link, error) {
	select {
	case <-time.After(d.takes):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return d.Dialer.Dial(ctx, endpoint, cfg)
}

type verySlowDialer struct{ slowDialer }

func (d *verySlowDialer) DialTimeout() time.Duration { return d.limit }

// Packets wait for a link as long as its dial may take: by the wakeup limit, or by what the
// dialer says. The next one doesn't push them out before.
func TestPacketsWaitForASlowDial(t *testing.T) {
	for name, tc := range map[string]struct {
		wakeup time.Duration
		dialer func(transport.Dialer) transport.Dialer
	}{
		"a wakeup limit": {8 * time.Second, func(d transport.Dialer) transport.Dialer { return &slowDialer{d, 13 * time.Second, 0} }},
		"a slow dialer": {0, func(d transport.Dialer) transport.Dialer {
			return &verySlowDialer{slowDialer{d, 25 * time.Second, 30 * time.Second}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			eachSemantics(t, func(t *testing.T, f *fabric) {
				f.opts.Links = map[string]path.LinkOptions{memory.Name: {WakeupLimit: &tc.wakeup}}
				f.add("A", "B")
				f.dial("A", "B")
				n := f.node("A")
				l := &n.table.Links[0]
				l.Suspends, l.Endpoints[0].Dialer = true, tc.dialer(l.Endpoints[0].Dialer)
				n.Update(n.table)
				a, b := f.bind("A", peer("B", "B")), f.bind("B", peer("A", "A"))
				synctest.Wait()
				to := a.endpoint(t, "B")
				sent := 0
				for ; !f.isUp("A", "B") && sent < 40; sent++ {
					a.send(t, to, "early")
					pass(time.Second)
				}
				pass(time.Second)
				if got := len(b.got); got != sent || sent < 13 {
					t.Fatalf("%d of %d packets arrived", got, sent)
				}
			})
		})
	}
}
