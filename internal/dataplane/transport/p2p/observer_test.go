package p2p

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestAnObserverIsAskedOnlyWhereThoseBeforeItDontAnswer(t *testing.T) {
	for name, answers := range map[string]bool{"they answer": true, "they are gone": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, internet := newWorld(t)
				first, gone, last := newServer(t, internet), newServer(t, internet), newServer(t, internet)
				_ = gone.Close()
				if !answers {
					_ = first.Close()
				}
				a, b := newEnd(t, internet.behind("198.51.100.1"), "192.168.1.2", nil), newEnd(t, internet.behind("198.51.100.2"), "192.168.1.3", nil)
				for _, e := range []*end{a, b} {
					e.o.Observers = func() [][]Observer {
						// More than are asked at once: the one that lives comes last.
						return [][]Observer{{ask(first)}, {ask(gone), ask(gone), ask(gone), ask(last)}}
					}
				}
				l := pair(t, a, b)
				la, err := a.dial(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				lb := carries(t, la, l, a.id)
				_, _ = la.Close(), lb.Close()
				if asked := last.asked.Load() > 0; asked == answers {
					t.Errorf("the others were asked: %v", asked)
				}
			})
		})
	}
}

func TestTwoInOneHouseMeetWithoutAnyObserver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, internet := newWorld(t)
		gone := newServer(t, internet)
		_ = gone.Close()
		lan := internet.behind("198.51.100.1")
		a, b := newEnd(t, lan, "192.168.1.2", nil), newEnd(t, lan, "192.168.1.3", nil)
		for _, e := range []*end{a, b} {
			e.o.Observers = func() [][]Observer { return [][]Observer{{ask(gone)}, {ask(gone)}} }
		}
		l := pair(t, a, b)
		la, err := a.dial(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		lb := carries(t, la, l, a.id)
		_, _ = la.Close(), lb.Close()
	})
}

func TestAnAnswerFromThisSideOfTheRouterDoesntEndTheAsking(t *testing.T) {
	const once = 40 * time.Millisecond // there and back
	for name, c := range map[string]struct {
		own     []string // the space's servers: at "home", "provider", "outside" or "gone"
		noSTUN  bool
		lost    int // of the first packets
		offers  []string
		within  time.Duration
		strange bool // the STUN server is asked
	}{
		"the server at home":                          {own: []string{"home"}, offers: []string{"198.51.100.1", "192.168.1.2"}, within: 2 * once, strange: true},
		"the server at the provider":                  {own: []string{"provider"}, offers: []string{"198.51.100.1", "100.64.3.4", "192.168.1.2"}, within: 2 * once, strange: true},
		"a server outside":                            {own: []string{"outside"}, offers: []string{"198.51.100.1", "192.168.1.2"}, within: once},
		"one at home, one outside that answers later": {own: []string{"outside", "home"}, lost: 1, offers: []string{"198.51.100.1", "192.168.1.2"}, within: askEvery + once},
		"one at home, one gone":                       {own: []string{"gone", "home"}, offers: []string{"198.51.100.1", "192.168.1.2"}, within: askTimes*askEvery + once, strange: true},
		"more at home than are asked at once":         {own: []string{"home", "home", "home", "home"}, offers: []string{"198.51.100.1", "192.168.1.2"}, within: askEvery + 2*once, strange: true},
		"many, one of them outside":                   {own: []string{"home", "gone", "gone", "outside", "gone", "gone", "gone", "gone"}, offers: []string{"198.51.100.1", "192.168.1.2"}, within: askEvery + once},
		"no STUN server":                              {own: []string{"home"}, noSTUN: true, offers: []string{"192.168.1.2"}, within: once},
		"no STUN server, one outside":                 {own: []string{"home", "outside"}, noSTUN: true, offers: []string{"198.51.100.1", "192.168.1.2"}, within: once},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, internet := newWorld(t)
				provider := internet.behind("198.51.100.1")
				home := provider.behind("100.64.3.4")
				at := map[string]*segment{"home": home, "provider": provider, "outside": internet, "gone": internet}
				var own, public []Observer
				for _, where := range c.own {
					sv := newServer(t, at[where])
					if where == "gone" {
						_ = sv.Close()
					}
					own = append(own, ask(sv))
				}
				stun := newServer(t, internet)
				if !c.noSTUN {
					public = append(public, ask(stun))
				}
				e := newEnd(t, home, "192.168.1.2", nil)
				e.o.Observers = func() [][]Observer { return [][]Observer{own, public} }
				d, err := e.startDialing(t.Context(), make([]byte, 32), 0)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = d.s.Close() }()
				w.first = c.lost
				began := time.Now()
				var got []string
				for _, a := range e.gather(t.Context(), d.s, d.observing) {
					got = append(got, a.Addr().String())
				}
				if !slices.Equal(got, c.offers) {
					t.Errorf("offers %v, not %v", got, c.offers)
				}
				if took := time.Since(began); took > c.within {
					t.Errorf("took %v, longer than %v", took, c.within)
				}
				if asked := stun.asked.Load() > 0; asked != c.strange {
					t.Errorf("the STUN server was asked: %v", asked)
				}
			})
		})
	}
}
