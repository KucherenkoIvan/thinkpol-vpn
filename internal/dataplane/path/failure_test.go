package path_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
)

// down waits until at sees the link to of closed, and checks what at says of it.
func (f *fabric) down(at, of string, want ...path.Failure) {
	f.t.Helper()
	f.until(at+" sees "+of+" down", func() bool { return !f.isUp(at, of) })
	n, ok := f.neighbor(at, of)
	if !ok || n.State == path.Suspended || n.DownSince.IsZero() || n.DownSince.After(time.Now()) {
		f.t.Errorf("%s says of %s: %+v", at, of, n)
	}
	for _, w := range want {
		if n.LastFailure == w {
			return
		}
	}
	f.t.Errorf("%s says that the link to %s failed for %q, want one of %q", at, of, n.LastFailure, want)
}

func TestANeighborSaysWhyItsLinkFailed(t *testing.T) {
	for _, tc := range []struct {
		sem  memory.Semantics
		want []path.Failure
	}{
		{memory.Datagram, []path.Failure{path.FailureNoAnswer}},
		{memory.Stream, []path.Failure{path.FailureNoAnswer, path.FailureClosed}}, // the far end may give up first
	} {
		inBubble(t, tc.sem, func(t *testing.T, f *fabric) {
			f.add("A", "B")
			f.dial("A", "B")
			if n, _ := f.neighbor("A", "B"); n.LastFailure != "" || !n.DownSince.IsZero() {
				t.Errorf("a link that never failed: %+v", n)
			}
			f.silence("A", "B", true)
			f.down("A", "B", tc.want...)
		})
	}
}

func TestADialThatFailsSaysWhy(t *testing.T) {
	inBubble(t, memory.Stream, func(t *testing.T, f *fabric) {
		f.add("A", "B")
		f.dial("A", "B")
		f.node("B").peers.Set(nil)
		f.cut("A", "B")
		f.down("A", "B", path.FailureClosed, path.FailureUnreachable, path.FailureRefused)
		pass(time.Minute)
		if n, _ := f.neighbor("A", "B"); n.State == path.Up || n.LastFailure == "" || n.LastFailure == path.FailureClosed {
			t.Errorf("a minute of dials that failed: %+v", n)
		}
	})
}

func TestALinkThatItsTransportGivesUp(t *testing.T) {
	inBubble(t, memory.Datagram, func(t *testing.T, f *fabric) {
		var bad atomic.Bool
		f.verdict = func(string, string, int) transport.Report {
			if bad.Load() {
				return transport.Report{Health: transport.Down}
			}
			return transport.Report{}
		}
		f.add("A", "B")
		f.dial("A", "B")
		bad.Store(true)
		f.down("A", "B", path.FailureGivenUp)
	})
}

// Neither a link that was suspended nor one that the traffic left failed, at either end.
func TestWhatIsNoFailure(t *testing.T) {
	t.Run("suspended", func(t *testing.T) {
		eachPhone(t, func(t *testing.T, p *phone) {
			p.untilSuspended()
			for _, ends := range [][2]string{{"P", "S1"}, {"S1", "P"}, {"P", "S2"}, {"S2", "P"}} {
				if n, _ := p.neighbor(ends[0], ends[1]); n.LastFailure != "" || !n.DownSince.IsZero() {
					t.Errorf("%s says of %s: %+v", ends[0], ends[1], n)
				}
			}
		})
	})
	t.Run("moved", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newFabric(t, memory.Datagram)
			f.verdict = func(_, _ string, n int) transport.Report {
				if n == 0 {
					return transport.Report{Health: transport.Degraded}
				}
				return transport.Report{}
			}
			f.add("A", "B")
			f.dial("A", "B")
			f.until("the traffic moved", func() bool { n, _ := f.neighbor("A", "B"); return n.Redials > 0 })
			pass(time.Minute)
			for _, ends := range [][2]string{{"A", "B"}, {"B", "A"}} {
				if n, _ := f.neighbor(ends[0], ends[1]); n.State != path.Up || len(n.Links) != 1 || n.LastFailure != "" || !n.DownSince.IsZero() {
					t.Errorf("%s says of %s: %+v", ends[0], ends[1], n)
				}
			}
		})
	})
}

// It wasn't down while it was suspended: only the dial that wakes it finds that out.
func TestASuspendedLinkIsDownOnlyOnceADialFails(t *testing.T) {
	eachPhone(t, func(t *testing.T, p *phone) {
		p.untilSuspended()
		pass(time.Hour)
		woken := time.Now()
		p.silent(true)
		p.p.send(t, p.toX, "wake")
		p.until("a dial fails", func() bool { return !p.suspended() && !p.isUp("P", "S1") && !p.isUp("P", "S2") })
		p.until("the link reads down", func() bool { n, _ := p.neighbor("P", "S1"); return n.State == path.Down })
		if n, _ := p.neighbor("P", "S1"); n.LastFailure == "" || n.DownSince.Before(woken) {
			t.Errorf("woken at %v: %+v", woken, n)
		}
	})
}
