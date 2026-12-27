package dns

import (
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
)

var (
	first  = netip.MustParseAddrPort("192.0.2.1:53")
	second = netip.MustParseAddrPort("192.0.2.2:53")
	third  = netip.MustParseAddrPort("192.0.2.3:53")
)

// upstreams stand in for the network: each answers at once with its own
// address, or as rcodes says, or stays silent.
type upstreams struct {
	mu     sync.Mutex
	silent []netip.AddrPort
	rcodes map[netip.AddrPort]int
	asked  []netip.AddrPort
}

func (u *upstreams) exchange(m *dns.Msg, srv netip.AddrPort, _ func(string, string, syscall.RawConn) error, timeout time.Duration) (*dns.Msg, error) {
	u.mu.Lock()
	u.asked = append(u.asked, srv)
	silent, rcode := slices.Contains(u.silent, srv), u.rcodes[srv]
	u.mu.Unlock()
	if silent {
		bubble.Sleep(timeout)
		return nil, os.ErrDeadlineExceeded
	}
	r := reply(m, rcode)
	if rcode == dns.RcodeSuccess {
		r.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: m.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300}, A: srv.Addr().AsSlice()}}
	}
	return r, nil
}

func (u *upstreams) silence(srv ...netip.AddrPort) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.silent = srv
}

func (u *upstreams) say(srv netip.AddrPort, rcode int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.rcodes == nil {
		u.rcodes = map[netip.AddrPort]int{}
	}
	u.rcodes[srv] = rcode
}

// wasAsked empties the record.
func (u *upstreams) wasAsked() []netip.AddrPort {
	u.mu.Lock()
	defer u.mu.Unlock()
	defer func() { u.asked = nil }()
	return u.asked
}

// newSilentServer caches nothing: every question is asked.
func newSilentServer(u *upstreams, servers ...netip.AddrPort) *Server {
	s := New(Options{Upstreams: servers, CacheSize: -1})
	s.exchange = u.exchange
	return s
}

var exitAddr = netip.MustParseAddr("100.64.0.1")

// question is the answer's address ("" for none) and how long it took.
func question(s *Server, c *Config) (string, time.Duration) {
	start := time.Now()
	m := new(dns.Msg)
	m.SetQuestion("www.example.", dns.TypeA)
	r := s.answer(c, laptop4, m)
	if a := answers(r); len(a) > 0 {
		return a[0], time.Since(start)
	}
	return "", time.Since(start)
}

var (
	direct   = &Config{Clients: overlayNet}
	toAnExit = &Config{Clients: overlayNet, Route: func(string) Route { return Route{Kind: RouteTunnel, Via: exitAddr} }}
)

func wantAnswer(t *testing.T, s *Server, what string, from netip.AddrPort, after time.Duration) {
	t.Helper()
	if got, took := question(s, direct); got != from.Addr().String() || took != after {
		t.Errorf("%s: %q after %v, want %s after %v", what, got, took, from.Addr(), after)
	}
}

func TestTheUpstreamThatAnsweredLastIsAskedFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstreams{silent: []netip.AddrPort{first}}
		s := newSilentServer(u, first, second, third)
		wantAnswer(t, s, "the first name", second, upstreamTimeout)
		wantAnswer(t, s, "the next name", second, 0)
		u.silence()
		bubble.Pass(time.Hour)
		wantAnswer(t, s, "the silent one is back", second, 0)
		u.silence(second, third)
		wantAnswer(t, s, "the others are silent", first, 2*upstreamTimeout)
		wantAnswer(t, s, "the next name", first, 0)
	})
}

// What an upstream says of one name changes nothing for the others.
func TestAnUpstreamThatRefusesOneNameStaysFirst(t *testing.T) {
	for _, rcode := range []int{dns.RcodeServerFailure, dns.RcodeRefused} {
		synctest.Test(t, func(t *testing.T) {
			u := &upstreams{}
			s := newSilentServer(u, first, second)
			u.say(first, rcode)
			wantAnswer(t, s, "refused by the first", second, 0)
			u.say(first, dns.RcodeSuccess)
			wantAnswer(t, s, "the next name", first, 0)

			// Nobody could answer it, one of them by staying silent.
			u.say(second, rcode)
			u.silence(first)
			if got, _ := question(s, direct); got != "" {
				t.Errorf("answered %s", got)
			}
			u.say(second, dns.RcodeSuccess)
			u.silence()
			wantAnswer(t, s, "after a name nobody answers", first, 0)
		})
	}
}

// An upstream that refuses everything doesn't have each name wait for the silent
// one behind it.
func TestASilentUpstreamGoesBehindOneThatRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstreams{silent: []netip.AddrPort{first}}
		u.say(second, dns.RcodeRefused)
		s := newSilentServer(u, first, second, third)
		wantAnswer(t, s, "the first name", third, upstreamTimeout)
		wantAnswer(t, s, "the next name", third, 0)
	})
}

func TestQuestionsAtTheSameTimeAgreeOnTheOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstreams{silent: []netip.AddrPort{first}}
		s := newSilentServer(u, first, second, third)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { wantAnswer(t, s, "at the same time", second, upstreamTimeout) })
		}
		wg.Wait()
		if got, want := *s.upstreams.Load(), []netip.AddrPort{second, third, first}; !slices.Equal(got, want) {
			t.Errorf("order %v, want %v", got, want)
		}
	})
}

// A question asked before SetUpstreams says nothing about the new upstreams.
func TestNewUpstreamsOutliveAnOlderQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstreams{silent: []netip.AddrPort{first}}
		s := newSilentServer(u, first, second)
		var wg sync.WaitGroup
		wg.Go(func() { wantAnswer(t, s, "asked before", second, upstreamTimeout) })
		bubble.Pass(upstreamTimeout / 2)
		s.SetUpstreams([]netip.AddrPort{third, first})
		wg.Wait()
		u.wasAsked()
		wantAnswer(t, s, "asked after", third, 0)
		if got := u.wasAsked(); !slices.Equal(got, []netip.AddrPort{third}) {
			t.Errorf("asked %v", got)
		}
	})
}

// A device's first name waits until its exit node has found two upstreams silent.
func TestADeviceWaitsForItsExitsThirdUpstream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstreams{silent: []netip.AddrPort{first, second}}
		exit := newSilentServer(u, first, second, third)
		device := newSilentServer(nil)
		var exitsWork sync.WaitGroup // goes on after the device gave up
		defer exitsWork.Wait()
		device.exchange = func(m *dns.Msg, srv netip.AddrPort, _ func(string, string, syscall.RawConn) error, timeout time.Duration) (*dns.Msg, error) {
			if srv != netip.AddrPortFrom(exitAddr, Port) {
				return nil, fmt.Errorf("asked %v", srv)
			}
			got := make(chan *dns.Msg, 1)
			exitsWork.Go(func() { got <- exit.answer(direct, laptop4, m) })
			select {
			case r := <-got:
				return r, nil
			case <-time.After(timeout):
				return nil, os.ErrDeadlineExceeded
			}
		}
		if got, took := question(device, toAnExit); got != third.Addr().String() || took != 2*upstreamTimeout {
			t.Errorf("the first name: %q after %v", got, took)
		}
		if got, took := question(device, toAnExit); got != third.Addr().String() || took != 0 {
			t.Errorf("the next name: %q after %v", got, took)
		}

		// The device hears of its exit node's silent upstreams.
		u.silence(first, second, third)
		var wg sync.WaitGroup
		for range 2 * fewestQueries {
			wg.Go(func() { question(device, toAnExit) })
		}
		wg.Wait()
		if !device.Unanswered() {
			t.Error("the device says nothing of its unanswered names")
		}
	})
}

func TestMostNamesUnanswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstreams{}
		s := newSilentServer(u, first)
		ask := func(n int) {
			var wg sync.WaitGroup
			for range n {
				wg.Go(func() { question(s, direct) })
			}
			wg.Wait()
		}
		want := func(what string, unanswered bool) {
			t.Helper()
			if s.Unanswered() != unanswered {
				t.Errorf("%s: unanswered %v", what, !unanswered)
			}
		}
		want("nothing asked", false)
		ask(fewestQueries)
		want("all answered", false)
		u.silence(first)
		ask(fewestQueries)
		want("half answered", false)
		ask(1)
		want("most unanswered", true)
		u.silence()
		ask(2)
		want("most answered again", false)

		bubble.Pass(time.Minute)
		u.silence(first)
		ask(fewestQueries - 1)
		want("too few to say", false)
		ask(1)
		want("the minute before forgotten", true)
		bubble.Pass(time.Minute)
		want("nothing asked for a minute", false)

		u.silence()
		u.say(first, dns.RcodeServerFailure)
		ask(fewestQueries)
		want("an upstream's failures", false)

		bubble.Pass(time.Minute)
		u.say(netip.AddrPortFrom(exitAddr, Port), dns.RcodeServerFailure)
		for range fewestQueries {
			question(s, toAnExit)
		}
		want("an exit node's failures", true)
		bubble.Pass(time.Minute)

		s.SetUpstreams(nil)
		ask(fewestQueries)
		want("no upstream to ask", false)
	})
}
