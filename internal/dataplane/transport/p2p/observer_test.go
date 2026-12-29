package p2p

import (
	"context"
	"testing"
	"testing/synctest"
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
